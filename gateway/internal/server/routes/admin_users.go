package routes

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type directoryUser struct {
	UserID    string    `json:"user_id"`
	Email     *string   `json:"email"`
	Name      *string   `json:"name"`
	FirstSeen time.Time `json:"first_seen_at"`
	LastSeen  time.Time `json:"last_seen_at"`
	PlanID    *string   `json:"plan_id"`
	WalletUSD float64   `json:"wallet_usd"`
}

const directorySelect = `
	SELECT u.user_id, u.email, u.name, u.first_seen_at, u.last_seen_at, p.plan_id,
	       COALESCE(p.overage_balance_usd, 0)::float8
	FROM gateway_users u
	LEFT JOIN gateway_user_plans p ON p.user_id = u.user_id`

// ListUsers (GET /admin/users?q=&limit=&offset=) lists the users the gateway
// has seen, most recent first; q matches the id, email or name.
func (h *AdminHandler) ListUsers(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + q + "%"
	var total int
	if err := h.DB.QueryRow(r.Context(), `
		SELECT COUNT(*) FROM gateway_users u
		WHERE $1 = '' OR lower(u.user_id) LIKE $2 OR lower(COALESCE(u.email, '')) LIKE $2 OR lower(COALESCE(u.name, '')) LIKE $2
	`, q, pattern).Scan(&total); err != nil {
		writeDBError(w, r, err)
		return
	}
	rows, err := h.DB.Query(r.Context(), directorySelect+`
		WHERE $1 = '' OR lower(u.user_id) LIKE $2 OR lower(COALESCE(u.email, '')) LIKE $2 OR lower(COALESCE(u.name, '')) LIKE $2
		ORDER BY u.last_seen_at DESC, u.user_id
		LIMIT $3 OFFSET $4
	`, q, pattern, limit, offset)
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	defer rows.Close()
	users := make([]directoryUser, 0, limit)
	for rows.Next() {
		var u directoryUser
		if err := rows.Scan(&u.UserID, &u.Email, &u.Name, &u.FirstSeen, &u.LastSeen, &u.PlanID, &u.WalletUSD); err != nil {
			writeDBError(w, r, err)
			return
		}
		users = append(users, u)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"users": users, "total": total, "limit": limit, "offset": offset, "has_more": offset+len(users) < total,
	})
}

// GetUser (GET /admin/users/{user_id}) is one user of the directory.
func (h *AdminHandler) GetUser(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var u directoryUser
	err := h.DB.QueryRow(r.Context(), directorySelect+` WHERE u.user_id = $1`, pathParam(r, "user_id")).
		Scan(&u.UserID, &u.Email, &u.Name, &u.FirstSeen, &u.LastSeen, &u.PlanID, &u.WalletUSD)
	if err == pgx.ErrNoRows {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "user_not_seen"))
		return
	}
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}
