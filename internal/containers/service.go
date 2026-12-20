package containers

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kosmikpod/internal/wallet"
)

const maxContainersPerUser = 10

var (
	ErrTemplateNotFound      = errors.New("template container tidak ditemukan")
	ErrInvalidContainerName  = errors.New("nama container harus 3-40 karakter (dimulai huruf/angka, boleh '-' atau '_')")
	ErrContainerLimitReached = errors.New("batas maksimal 10 container per akun telah tercapai")
	ErrContainerNotFound     = errors.New("container tidak ditemukan")
	ErrContainerNoRuntimeID  = errors.New("container ini tidak memiliki runtime ID Docker yang aktif")

	validNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{2,39}$`)
	uuidPattern      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// Instance represents a user-deployed container record stored in PostgreSQL.
type Instance struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	TemplateID        string    `json:"template_id"`
	Image             string    `json:"image"`
	DockerContainerID string    `json:"docker_container_id,omitempty"`
	HostPort          int       `json:"host_port"`
	PublicURL         string    `json:"public_url,omitempty"`
	Status            string    `json:"status"`
	CostIDR           int64     `json:"cost_idr"`
	CreatedAt         time.Time `json:"created_at"`
}

// OverviewStats aggregates deployed containers for the dashboard card.
type OverviewStats struct {
	Total         int   `json:"total"`
	Running       int   `json:"running"`
	TotalSpentIDR int64 `json:"total_spent_idr"`
}

// Overview combines user wallet balance, runtime availability, templates, and containers.
type Overview struct {
	BalanceIDR      int64         `json:"balance_idr"`
	DockerAvailable bool          `json:"docker_available"`
	Templates       []Template    `json:"templates"`
	Containers      []Instance    `json:"containers"`
	Stats           OverviewStats `json:"stats"`
}

// Service orchestrates safe Docker container deployment, lifecycle controls, logs, and atomic billing.
type Service struct {
	db            *pgxpool.Pool
	runtime       ContainerRuntime
	publicHostURL string
}

// NewService creates a containers Service.
func NewService(db *pgxpool.Pool, runtime ContainerRuntime, publicHostURL string) *Service {
	cleanedHost := strings.TrimRight(strings.TrimSpace(publicHostURL), "/")
	if cleanedHost == "" {
		cleanedHost = "http://localhost"
	}
	return &Service{
		db:            db,
		runtime:       runtime,
		publicHostURL: cleanedHost,
	}
}

// ValidateName checks container slug rules.
func ValidateName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !validNamePattern.MatchString(trimmed) {
		return "", ErrInvalidContainerName
	}
	return trimmed, nil
}

// GetOverview fetches user balance, Docker status, templates, and reconciled container list.
func (s *Service) GetOverview(ctx context.Context, userID string) (*Overview, error) {
	var balance int64
	if err := s.db.QueryRow(ctx, `SELECT balance_idr FROM users WHERE id = $1::uuid`, userID).Scan(&balance); err != nil {
		return nil, fmt.Errorf("query balance for containers overview: %w", err)
	}

	dockerUp := s.runtime != nil && s.runtime.Available()

	rows, err := s.db.Query(ctx, `
		SELECT id::text, name, template_id, image, COALESCE(docker_container_id, ''),
		       COALESCE(host_port, 0), COALESCE(public_url, ''), status, cost_idr, created_at
		FROM containers
		WHERE user_id = $1::uuid
		ORDER BY created_at DESC
		LIMIT 30
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query user containers: %w", err)
	}
	defer rows.Close()

	list := make([]Instance, 0)
	var stats OverviewStats
	for rows.Next() {
		var c Instance
		if err := rows.Scan(
			&c.ID, &c.Name, &c.TemplateID, &c.Image, &c.DockerContainerID,
			&c.HostPort, &c.PublicURL, &c.Status, &c.CostIDR, &c.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan container row: %w", err)
		}
		list = append(list, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate container rows: %w", err)
	}

	if dockerUp {
		for i := range list {
			c := &list[i]
			if c.DockerContainerID == "" || c.Status == "failed" {
				continue
			}
			liveStatus, livePort, ierr := s.runtime.Inspect(ctx, c.DockerContainerID)
			if ierr != nil {
				if errdefs.IsNotFound(ierr) && c.Status != "removed" {
					c.Status = "removed"
					_, _ = s.db.Exec(ctx, `UPDATE containers SET status = 'removed' WHERE id = $1::uuid`, c.ID)
				}
				continue
			}
			newURL := c.PublicURL
			if livePort > 0 {
				if tpl, ok := ResolveTemplate(c.TemplateID); ok {
					newURL = s.formatPublicAddress(tpl.Protocol, livePort)
				}
			}
			if liveStatus != c.Status || (livePort > 0 && livePort != c.HostPort) || newURL != c.PublicURL {
				c.Status = liveStatus
				if livePort > 0 {
					c.HostPort = livePort
				}
				c.PublicURL = newURL
				_, _ = s.db.Exec(ctx, `
					UPDATE containers
					SET status = $1, host_port = NULLIF($2, 0), public_url = NULLIF($3, '')
					WHERE id = $4::uuid
				`, c.Status, c.HostPort, c.PublicURL, c.ID)
			}
		}
	}

	for _, c := range list {
		if c.Status != "failed" {
			stats.Total++
			stats.TotalSpentIDR += c.CostIDR
		}
		if c.Status == "running" {
			stats.Running++
		}
	}

	return &Overview{
		BalanceIDR:      balance,
		DockerAvailable: dockerUp,
		Templates:       ListTemplates(),
		Containers:      list,
		Stats:           stats,
	}, nil
}

// Deploy reserves wallet funds atomically, spawns a Docker container from a whitelisted template, and refunds on failure.
func (s *Service) Deploy(ctx context.Context, userID, templateID, rawName string) (*Instance, error) {
	tpl, ok := ResolveTemplate(templateID)
	if !ok {
		return nil, ErrTemplateNotFound
	}
	cleanName, err := ValidateName(rawName)
	if err != nil {
		return nil, err
	}
	if s.runtime == nil || !s.runtime.Available() {
		return nil, ErrRuntimeUnavailable
	}

	recordID := uuid.NewString()

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin deploy tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var lockedUserID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM users WHERE id = $1::uuid FOR UPDATE`, userID).Scan(&lockedUserID); err != nil {
		return nil, fmt.Errorf("lock user for deploy quota: %w", err)
	}

	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM containers
		WHERE user_id = $1::uuid AND status NOT IN ('failed', 'removed')
	`, userID).Scan(&activeCount); err != nil {
		return nil, fmt.Errorf("count user containers: %w", err)
	}
	if activeCount >= maxContainersPerUser {
		return nil, ErrContainerLimitReached
	}

	if _, err := wallet.DebitTx(ctx, tx, userID, tpl.CostIDR, "container", recordID, fmt.Sprintf("Deploy container %s (%s)", cleanName, tpl.ID)); err != nil {
		return nil, err
	}

	var createdAt time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO containers (id, user_id, name, template_id, image, status, cost_idr)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, 'creating', $6)
		RETURNING created_at
	`, recordID, userID, cleanName, tpl.ID, tpl.Image, tpl.CostIDR).Scan(&createdAt)
	if err != nil {
		return nil, fmt.Errorf("insert creating container: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit deploy reservation: %w", err)
	}

	deployed, deployErr := s.runtime.Deploy(ctx, DeploySpec{
		RecordID:   recordID,
		UserID:     userID,
		Name:       cleanName,
		Template:   tpl,
		PublicHost: s.publicHostURL,
	})
	if deployErr != nil {
		s.refundFailedDeploy(userID, recordID, tpl.CostIDR, cleanName)
		return nil, deployErr
	}

	publicURL := s.formatPublicAddress(tpl.Protocol, deployed.HostPort)
	_, err = s.db.Exec(ctx, `
		UPDATE containers
		SET docker_container_id = $1, host_port = $2, public_url = $3, status = $4
		WHERE id = $5::uuid
	`, deployed.DockerID, deployed.HostPort, publicURL, deployed.Status, recordID)
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = s.runtime.Remove(cleanupCtx, deployed.DockerID)
		cancel()
		s.refundFailedDeploy(userID, recordID, tpl.CostIDR, cleanName)
		return nil, fmt.Errorf("update deployed container metadata: %w", err)
	}

	return &Instance{
		ID:                recordID,
		Name:              cleanName,
		TemplateID:        tpl.ID,
		Image:             tpl.Image,
		DockerContainerID: deployed.DockerID,
		HostPort:          deployed.HostPort,
		PublicURL:         publicURL,
		Status:            deployed.Status,
		CostIDR:           tpl.CostIDR,
		CreatedAt:         createdAt,
	}, nil
}

// Start boots a user-owned container and syncs its live state and mapped host port.
func (s *Service) Start(ctx context.Context, userID, id string) (*Instance, error) {
	inst, err := s.getOwned(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	if inst.DockerContainerID == "" {
		return nil, ErrContainerNoRuntimeID
	}
	if s.runtime == nil || !s.runtime.Available() {
		return nil, ErrRuntimeUnavailable
	}

	status, hostPort, err := s.runtime.Start(ctx, inst.DockerContainerID)
	if err != nil {
		return nil, err
	}

	publicURL := inst.PublicURL
	if hostPort > 0 {
		inst.HostPort = hostPort
		if tpl, ok := ResolveTemplate(inst.TemplateID); ok {
			publicURL = s.formatPublicAddress(tpl.Protocol, hostPort)
		}
	}
	inst.Status = status
	inst.PublicURL = publicURL

	if _, err := s.db.Exec(ctx, `
		UPDATE containers
		SET status = $1, host_port = NULLIF($2, 0), public_url = NULLIF($3, '')
		WHERE id = $4::uuid
	`, inst.Status, inst.HostPort, inst.PublicURL, inst.ID); err != nil {
		return nil, fmt.Errorf("update started container: %w", err)
	}
	return inst, nil
}

// Stop halts a user-owned running container and persists its status.
func (s *Service) Stop(ctx context.Context, userID, id string) (*Instance, error) {
	inst, err := s.getOwned(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	if inst.DockerContainerID == "" {
		return nil, ErrContainerNoRuntimeID
	}
	if s.runtime == nil || !s.runtime.Available() {
		return nil, ErrRuntimeUnavailable
	}

	status, err := s.runtime.Stop(ctx, inst.DockerContainerID)
	if err != nil {
		return nil, err
	}
	inst.Status = status

	if _, err := s.db.Exec(ctx, `UPDATE containers SET status = $1 WHERE id = $2::uuid`, status, inst.ID); err != nil {
		return nil, fmt.Errorf("update stopped container: %w", err)
	}
	return inst, nil
}

// Delete destroys the Docker container (if present) and deletes the DB row owned by userID.
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	inst, err := s.getOwned(ctx, userID, id)
	if err != nil {
		return err
	}
	if inst.DockerContainerID != "" {
		if s.runtime == nil || !s.runtime.Available() {
			return ErrRuntimeUnavailable
		}
		if err := s.runtime.Remove(ctx, inst.DockerContainerID); err != nil {
			return err
		}
	}

	if _, err := s.db.Exec(ctx, `DELETE FROM containers WHERE id = $1::uuid AND user_id = $2::uuid`, inst.ID, userID); err != nil {
		return fmt.Errorf("delete container record: %w", err)
	}
	return nil
}

// Logs retrieves container stdout/stderr output for an owned container.
func (s *Service) Logs(ctx context.Context, userID, id string, tail int) (string, string, error) {
	inst, err := s.getOwned(ctx, userID, id)
	if err != nil {
		return "", "", err
	}
	if inst.DockerContainerID == "" {
		return inst.Status, "Container belum memiliki ID Docker aktif (status: " + inst.Status + ").", nil
	}
	if s.runtime == nil || !s.runtime.Available() {
		return "", "", ErrRuntimeUnavailable
	}

	output, err := s.runtime.Logs(ctx, inst.DockerContainerID, tail)
	if err != nil {
		return "", "", err
	}
	return inst.Status, output, nil
}

func (s *Service) getOwned(ctx context.Context, userID, id string) (*Instance, error) {
	cleanID := strings.TrimSpace(id)
	if !uuidPattern.MatchString(cleanID) {
		return nil, ErrContainerNotFound
	}
	var c Instance
	err := s.db.QueryRow(ctx, `
		SELECT id::text, name, template_id, image, COALESCE(docker_container_id, ''),
		       COALESCE(host_port, 0), COALESCE(public_url, ''), status, cost_idr, created_at
		FROM containers
		WHERE id = $1::uuid AND user_id = $2::uuid
	`, cleanID, userID).Scan(
		&c.ID, &c.Name, &c.TemplateID, &c.Image, &c.DockerContainerID,
		&c.HostPort, &c.PublicURL, &c.Status, &c.CostIDR, &c.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrContainerNotFound
		}
		return nil, fmt.Errorf("query owned container: %w", err)
	}
	return &c, nil
}

func (s *Service) formatPublicAddress(protocol string, hostPort int) string {
	if hostPort <= 0 {
		return ""
	}
	if protocol == "tcp" {
		hostOnly := strings.TrimPrefix(strings.TrimPrefix(s.publicHostURL, "http://"), "https://")
		return fmt.Sprintf("%s:%d", hostOnly, hostPort)
	}
	return fmt.Sprintf("%s:%d", s.publicHostURL, hostPort)
}

func (s *Service) refundFailedDeploy(userID, recordID string, amountIDR int64, name string) {
	refundCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tx, err := s.db.Begin(refundCtx)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback(refundCtx) }()

	_, _ = tx.Exec(refundCtx, `UPDATE containers SET status = 'failed' WHERE id = $1::uuid`, recordID)
	if _, err := wallet.CreditTx(refundCtx, tx, userID, amountIDR, "refund", recordID, fmt.Sprintf("Refund gagal deploy container %s", name)); err != nil {
		return
	}
	_ = tx.Commit(refundCtx)
}
