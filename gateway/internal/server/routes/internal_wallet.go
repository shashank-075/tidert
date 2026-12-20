package routes

import (
	"crypto/subtle"
	"errors"
	"math"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/tidert/tidert/gateway/internal/background"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/wire"
)

const internalSecretHeader = "X-Gateway-Internal-Secret"

type InternalWalletHandler struct {
	DB     *db.Pool
	Quota  *quota.Engine
	Plans  *quota.Registry
	Secret string
}

func (h *InternalWalletHandler) authOK(w http.ResponseWriter, r *http.Request) bool {
	got := r.Header.Get(internalSecretHeader)
	if got == "" {
		got = wire.Header(r.Header, "Service")
	}
	if h.Secret == "" || got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(h.Secret)) != 1 {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "bad_internal_secret"))
		return false
	}
	return true
}

func (h *InternalWalletHandler) GetWallet(w http.ResponseWriter, r *http.Request) {
	if !h.authOK(w, r) {
		return
	}
	userID := strings.TrimSpace(pathParam(r, "user_id"))
	if userID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_user_id", "user_id is required"))
		return
	}
	bal, granted, err := h.DB.GetOverage(r.Context(), userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, db.ErrNoProjectAccount) {
			bal, granted = 0, 0
		} else {
			writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":           userID,
		"balance_usd":       bal,
		"granted_total_usd": granted,
	})
}

func (h *InternalWalletHandler) Topup(w http.ResponseWriter, r *http.Request) {
	if !h.authOK(w, r) {
		return
	}
	userID := strings.TrimSpace(pathParam(r, "user_id"))
	if userID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_user_id", "user_id is required"))
		return
	}
	var body struct {
		Ref       string  `json:"ref"`
		AmountUSD float64 `json:"amount_usd"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	ref := strings.TrimSpace(body.Ref)
	if ref == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_ref", "ref is required"))
		return
	}
	if math.IsNaN(body.AmountUSD) || math.IsInf(body.AmountUSD, 0) || body.AmountUSD <= 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_amount", "amount_usd must be positive"))
		return
	}
	newBalance, credited, err := h.DB.CreditOverageTopupOnce(r.Context(), ref, userID, body.AmountUSD)
	if err != nil {
		if errors.Is(err, db.ErrNoProjectAccount) {
			writeJSON(w, http.StatusNotFound, errPayload("not_found", err.Error()))
			return
		}
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if credited {
		if h.Quota != nil {
			h.Quota.SetOverageBalance(userID, newBalance)
			h.Quota.ClearBlock(userID)
		}
		if h.Plans != nil {
			h.Plans.InvalidateUser(userID)
		}
		background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "wallet:"+userID)
	} else {
		if bal, _, gerr := h.DB.GetOverage(r.Context(), userID); gerr == nil {
			newBalance = bal
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":     userID,
		"ref":         ref,
		"applied":     credited,
		"amount_usd":  body.AmountUSD,
		"balance_usd": newBalance,
	})
}
