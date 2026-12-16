package containers

import "strings"

// Template defines an approved container blueprint with bounded compute resources and IDR pricing.
type Template struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Category      string   `json:"category"`
	Image         string   `json:"image"`
	ContainerPort string   `json:"container_port"`
	Protocol      string   `json:"protocol"` // "http" | "tcp"
	MemoryMB      int64    `json:"memory_mb"`
	CPUCores      float64  `json:"cpu_cores"`
	PidsLimit     int64    `json:"pids_limit"`
	CostIDR       int64    `json:"cost_idr"`
	Description   string   `json:"description"`
	Env           []string `json:"-"`
}

var curatedTemplates = []Template{
	{
		ID:            "whoami",
		Name:          "Kosmik Echo (Traefik Whoami)",
		Category:      "Microservice Lab",
		Image:         "traefik/whoami:v1.10",
		ContainerPort: "80/tcp",
		Protocol:      "http",
		MemoryMB:      128,
		CPUCores:      0.25,
		PidsLimit:     64,
		CostIDR:       5_000,
		Description:   "Web service echo ultra-ringan (~20MB) untuk uji endpoint HTTP, header, dan port mapping dalam hitungan detik.",
	},
	{
		ID:            "nginx",
		Name:          "Nginx Web Server (Alpine)",
		Category:      "Web Hosting",
		Image:         "nginx:alpine",
		ContainerPort: "80/tcp",
		Protocol:      "http",
		MemoryMB:      256,
		CPUCores:      0.5,
		PidsLimit:     128,
		CostIDR:       10_000,
		Description:   "Web server produksi Nginx berbasis Alpine Linux untuk aplikasi web statis atau reverse proxy cepat.",
	},
	{
		ID:            "redis",
		Name:          "Redis 7 In-Memory Cache",
		Category:      "Database & Cache",
		Image:         "redis:7-alpine",
		ContainerPort: "6379/tcp",
		Protocol:      "tcp",
		MemoryMB:      256,
		CPUCores:      0.5,
		PidsLimit:     128,
		CostIDR:       15_000,
		Description:   "Server Redis terisolasi untuk cache aplikasi, rate limiter, atau message queue dengan port TCP khusus.",
	},
	{
		ID:            "n8n",
		Name:          "n8n Workflow Automation",
		Category:      "Automation & AI Agent",
		Image:         "docker.n8n.io/n8nio/n8n:latest",
		ContainerPort: "5678/tcp",
		Protocol:      "http",
		MemoryMB:      512,
		CPUCores:      1.0,
		PidsLimit:     256,
		CostIDR:       25_000,
		Description:   "Platform otomasi workflow low-code untuk bot AI Gateway, webhook pembayaran, dan integrasi API.",
		Env:           []string{"N8N_SECURE_COOKIE=false"},
	},
}

// ListTemplates returns the immutable list of curated container templates.
func ListTemplates() []Template {
	out := make([]Template, len(curatedTemplates))
	copy(out, curatedTemplates)
	return out
}

// ResolveTemplate returns a curated container template matching id.
func ResolveTemplate(id string) (Template, bool) {
	trimmed := strings.TrimSpace(strings.ToLower(id))
	for _, tpl := range curatedTemplates {
		if tpl.ID == trimmed {
			return tpl, true
		}
	}
	return Template{}, false
}
