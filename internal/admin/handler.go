package admin

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kosmikpod/internal/auth"
)

// PlatformStats aggregates user and billing counts for admins.
type PlatformStats struct {
	TotalUsers      int64 `json:"total_users"`
	AdminCount      int64 `json:"admin_count"`
	TotalBalanceIDR int64 `json:"total_balance_idr"`
	TotalOrders     int64 `json:"total_orders"`
	PaidOrders      int64 `json:"paid_orders"`
}

// OrderSummary represents a recent top-up order joined with user info.
type OrderSummary struct {
	OrderID   string    `json:"order_id"`
	UserName  string    `json:"user_name"`
	UserEmail string    `json:"user_email"`
	AmountIDR int64     `json:"amount_idr"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// OverviewResponse is returned by GET /api/admin/overview.
type OverviewResponse struct {
	Stats        PlatformStats  `json:"stats"`
	Users        []auth.User    `json:"users"`
	RecentOrders []OrderSummary `json:"recent_orders"`
}

// Handler serves admin-only platform overview endpoints.
type Handler struct {
	db *pgxpool.Pool
}

// NewHandler constructs an admin Handler.
func NewHandler(db *pgxpool.Pool) *Handler {
	return &Handler{db: db}
}

// Overview handles GET /api/admin/overview.
func (h *Handler) Overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var stats PlatformStats
	if err := h.db.QueryRow(ctx, `
		SELECT
			COUNT(*)::bigint,
			COUNT(*) FILTER (WHERE role = 'admin')::bigint,
			COALESCE(SUM(balance_idr), 0)::bigint
		FROM users
	`).Scan(&stats.TotalUsers, &stats.AdminCount, &stats.TotalBalanceIDR); err != nil {
		writeError(w, http.StatusInternalServerError, "gagal memuat statistik pengguna")
		return
	}

	if err := h.db.QueryRow(ctx, `
		SELECT
			COUNT(*)::bigint,
			COUNT(*) FILTER (WHERE status = 'paid')::bigint
		FROM topup_orders
	`).Scan(&stats.TotalOrders, &stats.PaidOrders); err != nil {
		writeError(w, http.StatusInternalServerError, "gagal memuat statistik order")
		return
	}

	userRows, err := h.db.Query(ctx, `
		SELECT id::text, name, email, role, balance_idr, created_at
		FROM users
		ORDER BY created_at DESC
		LIMIT 100
	`)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "gagal memuat daftar pengguna")
		return
	}
	defer userRows.Close()

	users := make([]auth.User, 0)
	for userRows.Next() {
		var u auth.User
		if err := userRows.Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.BalanceIDR, &u.CreatedAt); err != nil {
			writeError(w, http.StatusInternalServerError, "gagal membaca data pengguna")
			return
		}
		users = append(users, u)
	}
	if err := userRows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "gagal iterasi daftar pengguna")
		return
	}

	orderRows, err := h.db.Query(ctx, `
		SELECT o.order_id, u.name, u.email, o.amount_idr, o.status, o.created_at
		FROM topup_orders o
		JOIN users u ON u.id = o.user_id
		ORDER BY o.created_at DESC
		LIMIT 20
	`)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "gagal memuat daftar order")
		return
	}
	defer orderRows.Close()

	orders := make([]OrderSummary, 0)
	for orderRows.Next() {
		var o OrderSummary
		if err := orderRows.Scan(&o.OrderID, &o.UserName, &o.UserEmail, &o.AmountIDR, &o.Status, &o.CreatedAt); err != nil {
			writeError(w, http.StatusInternalServerError, "gagal membaca data order")
			return
		}
		orders = append(orders, o)
	}
	if err := orderRows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "gagal iterasi daftar order")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(OverviewResponse{
		Stats:        stats,
		Users:        users,
		RecentOrders: orders,
	})
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
