package containers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

var (
	ErrRuntimeUnavailable = errors.New("Docker Engine daemon tidak aktif; pastikan Docker Desktop berjalan")
	ErrDeployFailed       = errors.New("gagal men-deploy container di Docker Engine")

	nonSlugChars = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
)

// DeploySpec contains bounded parameters passed to ContainerRuntime.Deploy.
type DeploySpec struct {
	RecordID   string
	UserID     string
	Name       string
	Template   Template
	PublicHost string
}

// DeployedInstance describes the runtime details returned after container creation and start.
type DeployedInstance struct {
	DockerID string
	HostPort int
	Status   string
}

// ContainerRuntime abstracts Docker SDK lifecycle calls for testability.
type ContainerRuntime interface {
	Available() bool
	Deploy(ctx context.Context, spec DeploySpec) (*DeployedInstance, error)
	Start(ctx context.Context, dockerID string) (status string, hostPort int, err error)
	Stop(ctx context.Context, dockerID string) (status string, err error)
	Remove(ctx context.Context, dockerID string) error
	Inspect(ctx context.Context, dockerID string) (status string, hostPort int, err error)
	Logs(ctx context.Context, dockerID string, tail int) (string, error)
}

// DockerRuntime executes real Docker Engine operations via Moby client SDK.
type DockerRuntime struct {
	cli *client.Client
}

// NewDockerRuntime constructs a DockerRuntime wrapping an initialized Moby client (may be nil).
func NewDockerRuntime(cli *client.Client) *DockerRuntime {
	return &DockerRuntime{cli: cli}
}

// Available returns true when Docker client was initialized and responds to Ping.
func (d *DockerRuntime) Available() bool {
	if d == nil || d.cli == nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := d.cli.Ping(probeCtx, client.PingOptions{})
	return err == nil
}

// Deploy pulls the approved image if absent locally, creates an isolated resource-capped container, starts it, and inspects its bound host port.
func (d *DockerRuntime) Deploy(ctx context.Context, spec DeploySpec) (*DeployedInstance, error) {
	if d == nil || d.cli == nil {
		return nil, ErrRuntimeUnavailable
	}

	// Skip network pull when the image already exists in local Docker Engine cache.
	if _, err := d.cli.ImageInspect(ctx, spec.Template.Image); err != nil {
		if !errdefs.IsNotFound(err) {
			return nil, fmt.Errorf("%w: inspeksi image %s: %v", ErrDeployFailed, spec.Template.Image, err)
		}
		pullCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		defer cancel()
		pullResp, perr := d.cli.ImagePull(pullCtx, spec.Template.Image, client.ImagePullOptions{})
		if perr != nil {
			return nil, fmt.Errorf("%w: gagal mengunduh image %s: %v", ErrDeployFailed, spec.Template.Image, perr)
		}
		if werr := pullResp.Wait(pullCtx); werr != nil {
			_ = pullResp.Close()
			return nil, fmt.Errorf("%w: proses pull image %s gagal: %v", ErrDeployFailed, spec.Template.Image, werr)
		}
		_ = pullResp.Close()
	}

	cPort, err := network.ParsePort(spec.Template.ContainerPort)
	if err != nil {
		return nil, fmt.Errorf("%w: port template tidak valid: %v", ErrDeployFailed, err)
	}

	safeSlug := strings.Trim(nonSlugChars.ReplaceAllString(strings.ToLower(spec.Name), "-"), "-")
	if safeSlug == "" {
		safeSlug = "pod"
	}
	shortRec := spec.RecordID
	if len(shortRec) > 8 {
		shortRec = shortRec[:8]
	}
	dockerName := fmt.Sprintf("kosmikpod-%s-%s", safeSlug, shortRec)

	pids := spec.Template.PidsLimit
	createRes, err := d.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:  dockerName,
		Image: spec.Template.Image,
		Config: &container.Config{
			Env: spec.Template.Env,
			ExposedPorts: network.PortSet{
				cPort: struct{}{},
			},
			Labels: map[string]string{
				"kosmikpod.managed":   "true",
				"kosmikpod.record_id": spec.RecordID,
				"kosmikpod.user_id":   spec.UserID,
				"kosmikpod.template":  spec.Template.ID,
			},
		},
		HostConfig: &container.HostConfig{
			PortBindings: network.PortMap{
				cPort: []network.PortBinding{
					{
						HostIP:   netip.MustParseAddr("127.0.0.1"),
						HostPort: "0",
					},
				},
			},
			RestartPolicy: container.RestartPolicy{Name: "unless-stopped"},
			SecurityOpt:   []string{"no-new-privileges:true"},
			Resources: container.Resources{
				Memory:     spec.Template.MemoryMB * 1024 * 1024,
				MemorySwap: spec.Template.MemoryMB * 1024 * 1024,
				NanoCPUs:   int64(spec.Template.CPUCores * 1e9),
				PidsLimit:  &pids,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("%w: gagal membuat container: %v", ErrDeployFailed, err)
	}

	if _, err := d.cli.ContainerStart(ctx, createRes.ID, client.ContainerStartOptions{}); err != nil {
		_, _ = d.cli.ContainerRemove(ctx, createRes.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		return nil, fmt.Errorf("%w: gagal menyalakan container: %v", ErrDeployFailed, err)
	}

	status, hostPort, err := d.Inspect(ctx, createRes.ID)
	if err != nil {
		_, _ = d.cli.ContainerRemove(ctx, createRes.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		return nil, fmt.Errorf("%w: gagal memeriksa status & port container: %v", ErrDeployFailed, err)
	}

	return &DeployedInstance{
		DockerID: createRes.ID,
		HostPort: hostPort,
		Status:   status,
	}, nil
}

// Start boots a stopped container and returns its live status and assigned host port.
func (d *DockerRuntime) Start(ctx context.Context, dockerID string) (string, int, error) {
	if d == nil || d.cli == nil {
		return "", 0, ErrRuntimeUnavailable
	}
	if _, err := d.cli.ContainerStart(ctx, dockerID, client.ContainerStartOptions{}); err != nil {
		return "", 0, fmt.Errorf("%w: start gagal: %v", ErrDeployFailed, err)
	}
	return d.Inspect(ctx, dockerID)
}

// Stop gracefully stops a running container and returns its updated state.
func (d *DockerRuntime) Stop(ctx context.Context, dockerID string) (string, error) {
	if d == nil || d.cli == nil {
		return "", ErrRuntimeUnavailable
	}
	timeoutSec := 10
	if _, err := d.cli.ContainerStop(ctx, dockerID, client.ContainerStopOptions{Timeout: &timeoutSec}); err != nil {
		return "", fmt.Errorf("%w: stop gagal: %v", ErrDeployFailed, err)
	}
	status, _, err := d.Inspect(ctx, dockerID)
	if err != nil {
		return "exited", nil
	}
	return status, nil
}

// Remove forcefully destroys a container and its anonymous volumes; missing containers succeed idempotently.
func (d *DockerRuntime) Remove(ctx context.Context, dockerID string) error {
	if d == nil || d.cli == nil {
		return ErrRuntimeUnavailable
	}
	_, err := d.cli.ContainerRemove(ctx, dockerID, client.ContainerRemoveOptions{
		Force:         true,
		RemoveVolumes: true,
	})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("%w: hapus gagal: %v", ErrDeployFailed, err)
	}
	return nil
}

// Inspect reads container runtime state and its first mapped TCP host port.
func (d *DockerRuntime) Inspect(ctx context.Context, dockerID string) (string, int, error) {
	if d == nil || d.cli == nil {
		return "", 0, ErrRuntimeUnavailable
	}
	res, err := d.cli.ContainerInspect(ctx, dockerID, client.ContainerInspectOptions{})
	if err != nil {
		return "", 0, err
	}

	status := "unknown"
	if res.Container.State != nil {
		status = string(res.Container.State.Status)
	}

	var hostPort int
	if res.Container.NetworkSettings != nil {
		for _, bindings := range res.Container.NetworkSettings.Ports {
			for _, b := range bindings {
				if p, perr := strconv.Atoi(strings.TrimSpace(b.HostPort)); perr == nil && p > 0 {
					hostPort = p
					break
				}
			}
			if hostPort > 0 {
				break
			}
		}
	}
	return status, hostPort, nil
}

// Logs reads recent stdout and stderr lines from the container via stdcopy demultiplexing.
func (d *DockerRuntime) Logs(ctx context.Context, dockerID string, tail int) (string, error) {
	if d == nil || d.cli == nil {
		return "", ErrRuntimeUnavailable
	}
	if tail <= 0 || tail > 500 {
		tail = 120
	}

	inspectRes, err := d.cli.ContainerInspect(ctx, dockerID, client.ContainerInspectOptions{})
	if err != nil {
		return "", err
	}

	reader, err := d.cli.ContainerLogs(ctx, dockerID, client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Timestamps: true,
		Tail:       strconv.Itoa(tail),
	})
	if err != nil {
		return "", fmt.Errorf("%w: gagal membaca logs: %v", ErrDeployFailed, err)
	}
	defer func() { _ = reader.Close() }()

	limited := io.LimitReader(reader, 256<<10)
	var outBuf, errBuf bytes.Buffer
	if inspectRes.Container.Config != nil && inspectRes.Container.Config.Tty {
		if _, err := io.Copy(&outBuf, limited); err != nil {
			return "", fmt.Errorf("salin log tty: %w", err)
		}
	} else {
		if _, err := stdcopy.StdCopy(&outBuf, &errBuf, limited); err != nil {
			return "", fmt.Errorf("demux log container: %w", err)
		}
	}

	combined := strings.TrimSpace(outBuf.String())
	errText := strings.TrimSpace(errBuf.String())
	if errText != "" {
		if combined != "" {
			combined += "\n" + errText
		} else {
			combined = errText
		}
	}
	return combined, nil
}
