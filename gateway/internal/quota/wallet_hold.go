package quota

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	comfortableOutputTokens = 16_384
	modestOutputTokens      = 4096
	leastOutputTokens       = 256

	walletWait     = 10 * time.Second
	walletWaitStep = 25 * time.Millisecond
)

// WaitForWallet retries while the wallet is only held by the user's own requests
// in progress, and reports whether try succeeded before the wait ran out.
func WaitForWallet(ctx context.Context, try func() bool) bool {
	ticker := time.NewTicker(walletWaitStep)
	defer ticker.Stop()
	deadline := time.Now().Add(walletWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
			if try() {
				return true
			}
		}
	}
	return false
}

type Reservation int

const (
	Reserved Reservation = iota
	WalletInUse
	WalletTooLow
)

// WalletHold is what one request sets aside on the balance that pays for it:
// the most it can cost, from the moment its model is known until its real cost
// is charged. The balance is a user's wallet, a project's, or the credits left
// on a subscription.
type WalletHold struct {
	lock    sync.Locker
	holds   map[string]float64
	key     string
	balance func() float64
	charge  func(costUSD float64)
	payer   Payer
	release func()
	amount  float64
	refs    atomic.Int32
}

type Payer int

const (
	PayerWallet Payer = iota
	PayerProject
	PayerCredits
)

// HoldWallet takes over the release of a request admitted on a wallet.
func (e *Engine) HoldWallet(userID string, release func()) *WalletHold {
	if e == nil {
		return nil
	}
	billTo := e.BillingIdentity(userID)
	payer := PayerWallet
	if IsProjectIdentity(userID) {
		payer = PayerProject
	}
	sh := e.shard(billTo)
	h := &WalletHold{
		lock: &sh.mu, holds: sh.holds, key: billTo, payer: payer, release: release,
		balance: func() float64 { return sh.overage[billTo] },
		charge:  func(cost float64) { e.ChargeOverage(billTo, cost) },
	}
	h.refs.Store(1)
	return h
}

// CreditHolds keeps what the requests of a subscription have set aside.
type CreditHolds struct {
	mu    sync.Mutex
	holds map[string]float64
}

func NewCreditHolds() *CreditHolds { return &CreditHolds{holds: map[string]float64{}} }

// Hold opens the hold of one request paid by the credits of key. balance is
// what is left of them in USD, charge takes a request's real cost from them.
func (c *CreditHolds) Hold(key string, balance func() float64, charge func(costUSD float64)) *WalletHold {
	h := &WalletHold{lock: &c.mu, holds: c.holds, key: key, payer: PayerCredits, balance: balance, charge: charge, release: func() {}}
	h.refs.Store(1)
	return h
}

func (h *WalletHold) Payer() Payer { return h.payer }

// Charge takes a request's real cost from the balance that pays for it.
func (h *WalletHold) Charge(costUSD float64) {
	if costUSD > 0 {
		h.charge(costUSD)
	}
}

// Settle records what a finished request used: on the plan's counters, or by
// its cost alone when a balance pays for it.
func Settle(ctx context.Context, plan interface{ Record(string, []Increment) }, userID string, used []Increment) {
	h := WalletHoldFrom(ctx)
	if h == nil {
		plan.Record(userID, used)
		return
	}
	for _, u := range used {
		if u.Metric == "cost_usd" {
			h.Charge(u.Delta)
		}
	}
}

// Reserve sets aside inputUSD plus the output tokens wanted, and returns how
// many of them the wallet can pay. A caller who named their own limit gets it
// whole when it fits; otherwise a request alone takes at most a quarter of what
// is free, and one beside others a smaller share, so that many can run at once.
// While the wallet is held by the user's other requests, it waits its turn.
func (h *WalletHold) Reserve(ctx context.Context, inputUSD, outputTokenUSD float64, wanted int, named bool) (int, Reservation) {
	granted, outcome := h.reserve(inputUSD, outputTokenUSD, wanted, named)
	if outcome == WalletInUse {
		WaitForWallet(ctx, func() bool {
			granted, outcome = h.reserve(inputUSD, outputTokenUSD, wanted, named)
			return outcome != WalletInUse
		})
	}
	return granted, outcome
}

func (h *WalletHold) reserve(inputUSD, outputTokenUSD float64, wanted int, named bool) (int, Reservation) {
	h.release()
	h.lock.Lock()
	defer h.lock.Unlock()
	h.giveBackLocked()

	others := h.holds[h.key]
	free := h.balance() - others
	refusal := WalletTooLow
	if others > 0 {
		refusal = WalletInUse
	}
	if free <= 0 || inputUSD > free {
		return 0, refusal
	}
	granted := wanted
	if outputTokenUSD > 0 {
		payable := int(min((free-inputUSD)/outputTokenUSD, math.MaxInt32))
		least := comfortableOutputTokens
		if payable < comfortableOutputTokens {
			least = min(payable, modestOutputTokens)
		}
		part := 4
		if others > 0 {
			part = 100
		}
		share := max(payable/part, least)
		if !named || wanted > payable {
			granted = min(wanted, share)
		}
		if granted < min(wanted, leastOutputTokens) {
			return 0, refusal
		}
	}
	h.amount = inputUSD + float64(granted)*outputTokenUSD
	h.holds[h.key] += h.amount
	return granted, Reserved
}

func (h *WalletHold) Retain() {
	if h != nil {
		h.refs.Add(1)
	}
}

// Release gives the hold back once nothing is left to charge for the request.
func (h *WalletHold) Release() {
	if h == nil || h.refs.Add(-1) != 0 {
		return
	}
	h.release()
	h.lock.Lock()
	h.giveBackLocked()
	h.lock.Unlock()
}

func (h *WalletHold) giveBackLocked() {
	if h.amount > 0 {
		if left := h.holds[h.key] - h.amount; left > 1e-12 {
			h.holds[h.key] = left
		} else {
			delete(h.holds, h.key)
		}
	}
	h.amount = 0
}

type walletHoldKey struct{}

func WithWalletHold(ctx context.Context, h *WalletHold) context.Context {
	return context.WithValue(ctx, walletHoldKey{}, h)
}

// BilledToTheEnd keeps a request paid by a balance running when its caller hangs
// up: the provider charges for it all the same.
func BilledToTheEnd(ctx context.Context) context.Context {
	if WalletHoldFrom(ctx) == nil {
		return ctx
	}
	return context.WithoutCancel(ctx)
}

// WalletRefusal words a refused reservation for whoever sees it: the visitors of
// a project are never told about its creator's balance.
func WalletRefusal(ctx context.Context, outcome Reservation) (status int, kind, message string) {
	payer := PayerWallet
	if h := WalletHoldFrom(ctx); h != nil {
		payer = h.payer
	}
	switch {
	case outcome == WalletInUse:
		return http.StatusTooManyRequests, "wallet_in_use", "Too many requests at once for the remaining credit. Retry in a moment."
	case payer == PayerProject:
		return http.StatusTooManyRequests, "project_balance_exhausted", "This service is temporarily unavailable."
	case payer == PayerCredits:
		return http.StatusTooManyRequests, "quota_exceeded", "The credits left for this product do not cover this request. Move to a bigger plan or wait for the next period."
	}
	return http.StatusPaymentRequired, "insufficient_balance", "Insufficient wallet balance for this request. Top up your account to continue."
}

func WriteWalletRefusal(w http.ResponseWriter, ctx context.Context, outcome Reservation) {
	status, kind, message := WalletRefusal(ctx, outcome)
	w.Header().Set("Content-Type", "application/json")
	if outcome == WalletInUse {
		w.Header().Set("Retry-After", "1")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "error",
		"error":  map[string]any{"message": message, "type": kind, "code": "quota_exceeded"},
		"detail": map[string]any{"code": "quota_exceeded", "reason": kind, "metric": "cost_usd", "window": "balance"},
	})
}

func WalletHoldFrom(ctx context.Context) *WalletHold {
	h, _ := ctx.Value(walletHoldKey{}).(*WalletHold)
	return h
}
