package products

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/quota"
)

const DefaultCreditsPerUSD = 500

type Tier struct {
	ID              string         `json:"id"`
	Credits         float64        `json:"credits"`
	PriceMonthCents int64          `json:"price_month_cents"`
	PriceYearCents  int64          `json:"price_year_cents"`
	Features        []string       `json:"features,omitempty"`
	Limits          map[string]any `json:"limits,omitempty"`
}

type Prepay struct {
	Months     int `json:"months"`
	OffPercent int `json:"off_percent"`
}

type Product struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Currency      string   `json:"currency"`
	Apps          []string `json:"apps"`
	Origins       []string `json:"origins,omitempty"`
	Tiers         []Tier   `json:"tiers"`
	Required      bool     `json:"required,omitempty"`
	TrialDays     int      `json:"trial_days,omitempty"`
	TrialTier     string   `json:"trial_tier,omitempty"`
	Prepay        []Prepay `json:"prepay,omitempty"`
	GraceDays     int      `json:"grace_days,omitempty"`
	CreditsPerUSD float64  `json:"credits_per_usd,omitempty"`
}

func (p *Product) Credits(usd float64) float64 {
	rate := p.CreditsPerUSD
	if rate <= 0 {
		rate = DefaultCreditsPerUSD
	}
	return usd * rate
}

func (p *Product) LiveFor(sub Subscription, now time.Time) bool {
	if sub.Live(now) {
		return true
	}
	return p != nil && p.GraceDays > 0 && sub.Status == "active" && sub.StripeSubscriptionID == "" && sub.Interval == IntervalPrepaid &&
		now.Before(sub.PeriodEnd.AddDate(0, 0, p.GraceDays))
}

func (p *Product) GraceUntil(sub Subscription, now time.Time) (time.Time, bool) {
	if sub.Live(now) || !p.LiveFor(sub, now) {
		return time.Time{}, false
	}
	return sub.PeriodEnd.AddDate(0, 0, p.GraceDays), true
}

func (p *Product) PrepayPrice(t *Tier, months int) (int64, bool) {
	if t == nil || months < 1 || t.PriceMonthCents <= 0 {
		return 0, false
	}
	if months == 1 {
		return t.PriceMonthCents, true
	}
	for _, o := range p.Prepay {
		if o.Months == months {
			return t.PriceMonthCents * int64(months) * int64(100-o.OffPercent) / 100, true
		}
	}
	return 0, false
}

func (p *Product) Tier(id string) *Tier {
	for i := range p.Tiers {
		if p.Tiers[i].ID == id {
			return &p.Tiers[i]
		}
	}
	return nil
}

func ParseCatalog(raw string) ([]Product, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var list []Product
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, err
	}
	seenApp := map[string]string{}
	seenOrigin := map[string]string{}
	for i := range list {
		p := &list[i]
		p.ID = strings.TrimSpace(p.ID)
		if p.ID == "" || len(p.Tiers) == 0 || len(p.Apps)+len(p.Origins) == 0 {
			return nil, errors.New("products: every product needs an id, apps or origins, and tiers")
		}
		for _, o := range p.Origins {
			if other, ok := seenOrigin[o]; ok && other != p.ID {
				return nil, errors.New("products: origin " + o + " belongs to two products")
			}
			seenOrigin[o] = p.ID
		}
		if p.Currency == "" {
			p.Currency = "eur"
		}
		if p.CreditsPerUSD < 0 {
			return nil, errors.New("products: " + p.ID + " has a negative credits_per_usd")
		}
		for _, a := range p.Apps {
			if other, ok := seenApp[a]; ok && other != p.ID {
				return nil, errors.New("products: app " + a + " belongs to two products")
			}
			seenApp[a] = p.ID
		}
		for _, t := range p.Tiers {
			if t.ID == "" || t.Credits <= 0 {
				return nil, errors.New("products: every tier needs an id and credits")
			}
		}
		if p.TrialDays > 0 && p.Tier(p.TrialTier) == nil {
			return nil, errors.New("products: " + p.ID + " has a trial on an unknown tier")
		}
		for _, o := range p.Prepay {
			if p.GraceDays < 0 {
				return nil, errors.New("products: " + p.ID + " has a negative grace")
			}
			if o.Months < 2 || o.OffPercent < 0 || o.OffPercent >= 100 {
				return nil, errors.New("products: " + p.ID + " has a prepay option that is not 2 months or more with a discount under 100%")
			}
		}
	}
	return list, nil
}

type Subscription struct {
	UserID               string    `json:"-"`
	Product              string    `json:"product"`
	Tier                 string    `json:"tier"`
	Status               string    `json:"status"`
	Interval             string    `json:"interval"`
	StripeSubscriptionID string    `json:"-"`
	PeriodStart          time.Time `json:"current_period_start"`
	PeriodEnd            time.Time `json:"current_period_end"`
	CancelAtPeriodEnd    bool      `json:"cancel_at_period_end"`
}

const (
	graceAfterPeriod = 72 * time.Hour
	IntervalPrepaid  = "prepaid"
	IntervalTrial    = "trial"
)

func (s Subscription) Live(now time.Time) bool {
	switch s.Status {
	case "active", "trialing", "past_due":
	default:
		return false
	}
	if s.StripeSubscriptionID == "" && (s.Interval == IntervalPrepaid || s.Interval == IntervalTrial) {
		return now.Before(s.PeriodEnd)
	}
	return s.PeriodEnd.IsZero() || now.Before(s.PeriodEnd.Add(graceAfterPeriod))
}

func (s Subscription) Window(now time.Time) (time.Time, time.Time) {
	if s.Interval != IntervalPrepaid || s.PeriodStart.IsZero() {
		return s.PeriodStart, s.PeriodEnd
	}
	if !s.PeriodEnd.IsZero() && !now.Before(s.PeriodEnd) {
		now = s.PeriodEnd.Add(-time.Second)
	}
	start := s.PeriodStart
	for k := 1; ; k++ {
		next := s.PeriodStart.AddDate(0, k, 0)
		if next.After(now) {
			end := next
			if !s.PeriodEnd.IsZero() && s.PeriodEnd.Before(end) {
				end = s.PeriodEnd
			}
			return start, end
		}
		start = next
	}
}

type Block struct {
	Product string
	Tier    string
	Credits float64
	Used    float64
	Resets  time.Time
	Missing bool
}

type Store struct {
	pool     *db.Pool
	catalog  []Product
	byApp    map[string]*Product
	byOrigin map[string]*Product

	mu      sync.RWMutex
	grantMu sync.Mutex
	subs    map[string]map[string]Subscription
	used    map[string]float64
	pending map[string]float64
	holds   *quota.CreditHolds
	loaded  time.Time
	done    chan struct{}
}

func NewStore(pool *db.Pool, catalog []Product) *Store {
	s := &Store{
		pool:     pool,
		catalog:  catalog,
		byApp:    map[string]*Product{},
		byOrigin: map[string]*Product{},
		subs:     map[string]map[string]Subscription{},
		used:     map[string]float64{},
		pending:  map[string]float64{},
		holds:    quota.NewCreditHolds(),
	}
	for i := range s.catalog {
		for _, a := range s.catalog[i].Apps {
			s.byApp[a] = &s.catalog[i]
		}
		for _, o := range s.catalog[i].Origins {
			s.byOrigin[o] = &s.catalog[i]
		}
	}
	return s
}

func (s *Store) Enabled() bool { return s != nil && len(s.catalog) > 0 }

func (s *Store) Catalog() []Product {
	if s == nil {
		return nil
	}
	return s.catalog
}

func (s *Store) Product(id string) *Product {
	if s == nil {
		return nil
	}
	for i := range s.catalog {
		if s.catalog[i].ID == id {
			return &s.catalog[i]
		}
	}
	return nil
}

func usageKey(userID, product string, periodStart time.Time) string {
	return userID + "\x00" + product + "\x00" + periodStart.UTC().Format(time.RFC3339)
}

func (s *Store) Subscription(userID, product string) (Subscription, bool) {
	if s == nil {
		return Subscription{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	sub, ok := s.subs[userID][product]
	return sub, ok
}

func (s *Store) Used(sub Subscription) float64 {
	start, _ := sub.Window(time.Now())
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.used[usageKey(sub.UserID, sub.Product, start)]
}

// Route says whether a request from appID is paid by a product subscription:
// only when the app belongs to a product AND the user holds a live
// subscription to it. Everything else stays on the account plan, untouched.
func (s *Store) Route(userID, appID string, now time.Time) (Subscription, *Block, bool) {
	return s.RouteFrom(userID, appID, "", now)
}

func (s *Store) RouteFrom(userID, appID, origin string, now time.Time) (Subscription, *Block, bool) {
	return s.RouteFromTrusted(userID, appID, origin, true, now)
}

func (s *Store) RouteFromTrusted(userID, appID, origin string, allowTrial bool, now time.Time) (Subscription, *Block, bool) {
	if !s.Enabled() || userID == "" || (appID == "" && origin == "") {
		return Subscription{}, nil, false
	}
	p := s.byApp[appID]
	if p == nil && origin != "" {
		p = s.byOrigin[origin]
	}
	if p == nil {
		return Subscription{}, nil, false
	}
	sub, ok := s.Subscription(userID, p.ID)
	if !ok && allowTrial && p.TrialDays > 0 {
		sub, ok = s.startTrial(userID, p, now), true
	}
	if !ok || !p.LiveFor(sub, now) {
		if p.Required {
			return Subscription{}, &Block{Product: p.ID, Tier: sub.Tier, Resets: sub.PeriodEnd, Missing: true}, true
		}
		return Subscription{}, nil, false
	}
	tier := p.Tier(sub.Tier)
	if tier == nil {
		return Subscription{}, nil, false
	}
	used := p.Credits(s.Used(sub))
	if used >= tier.Credits {
		_, resets := sub.Window(now)
		return sub, &Block{Product: p.ID, Tier: tier.ID, Credits: tier.Credits, Used: used, Resets: resets}, true
	}
	return sub, nil, true
}

func (s *Store) startTrial(userID string, p *Product, now time.Time) Subscription {
	s.mu.Lock()
	if prev, ok := s.subs[userID][p.ID]; ok {
		s.mu.Unlock()
		return prev
	}
	sub := Subscription{UserID: userID, Product: p.ID, Tier: p.TrialTier, Status: "trialing", Interval: IntervalTrial,
		PeriodStart: now.UTC().Truncate(time.Second), PeriodEnd: now.UTC().Truncate(time.Second).AddDate(0, 0, p.TrialDays)}
	if s.subs[userID] == nil {
		s.subs[userID] = map[string]Subscription{}
	}
	s.subs[userID][p.ID] = sub
	s.mu.Unlock()
	if s.pool != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := s.pool.Exec(ctx, `
				INSERT INTO gateway_product_subscriptions (user_id, product, tier, status, billing_interval, current_period_start, current_period_end)
				VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (user_id, product) DO NOTHING`,
				sub.UserID, sub.Product, sub.Tier, sub.Status, sub.Interval, sub.PeriodStart, sub.PeriodEnd); err != nil {
				log.Warn().Err(err).Str("user", userID).Str("product", p.ID).Msg("products: trial not saved")
			}
		}()
	}
	return sub
}

type Payment struct {
	Ref      string
	UserID   string
	Product  string
	Tier     string
	Months   int
	Amount   int64
	Currency string
}

var ErrStripeManaged = errors.New("products: this subscription is billed by Stripe")

func (s *Store) Grant(ctx context.Context, pay Payment, now time.Time) (Subscription, bool, error) {
	p := s.Product(pay.Product)
	if p == nil {
		return Subscription{}, false, errors.New("products: unknown product")
	}
	tier := p.Tier(pay.Tier)
	if tier == nil || pay.Months < 1 || pay.Ref == "" || pay.UserID == "" {
		return Subscription{}, false, errors.New("products: a payment needs a known tier, months, a reference and a user")
	}
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	now = now.UTC().Truncate(time.Second)
	cur, had := s.Subscription(pay.UserID, p.ID)
	if s.pool == nil {
		next, err := grantedFrom(p, tier, pay, cur, had, now)
		if err != nil {
			return cur, false, err
		}
		s.Put(next)
		return next, true, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Subscription{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "product-grant:"+pay.UserID+"/"+p.ID); err != nil {
		return Subscription{}, false, err
	}
	var saved Subscription
	err = tx.QueryRow(ctx, `
		SELECT user_id, product, tier, status, billing_interval, COALESCE(stripe_subscription_id, ''),
		       COALESCE(current_period_start, created_at), COALESCE(current_period_end, 'epoch'::timestamptz), cancel_at_period_end
		FROM gateway_product_subscriptions WHERE user_id = $1 AND product = $2`, pay.UserID, p.ID).
		Scan(&saved.UserID, &saved.Product, &saved.Tier, &saved.Status, &saved.Interval, &saved.StripeSubscriptionID, &saved.PeriodStart, &saved.PeriodEnd, &saved.CancelAtPeriodEnd)
	switch {
	case err == nil:
		saved.PeriodStart, saved.PeriodEnd = saved.PeriodStart.UTC(), saved.PeriodEnd.UTC()
		if saved.PeriodEnd.Unix() == 0 {
			saved.PeriodEnd = time.Time{}
		}
		cur, had = saved, true
	case !errors.Is(err, pgx.ErrNoRows):
		return Subscription{}, false, err
	}
	next, err := grantedFrom(p, tier, pay, cur, had, now)
	if err != nil {
		return cur, false, err
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO gateway_product_payments (ref, user_id, product, tier, months, amount, currency, period_end)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (ref) DO NOTHING`,
		pay.Ref, pay.UserID, p.ID, tier.ID, pay.Months, pay.Amount, pay.Currency, next.PeriodEnd)
	if err != nil {
		return Subscription{}, false, err
	}
	if tag.RowsAffected() == 0 {
		return cur, false, nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO gateway_product_subscriptions
		  (user_id, product, tier, status, billing_interval, stripe_subscription_id, current_period_start, current_period_end, cancel_at_period_end, updated_at)
		VALUES ($1, $2, $3, $4, $5, NULL, $6, $7, false, NOW())
		ON CONFLICT (user_id, product) DO UPDATE SET
		  tier = EXCLUDED.tier, status = EXCLUDED.status, billing_interval = EXCLUDED.billing_interval, stripe_subscription_id = NULL,
		  current_period_start = EXCLUDED.current_period_start, current_period_end = EXCLUDED.current_period_end,
		  cancel_at_period_end = false, updated_at = NOW()`,
		next.UserID, next.Product, next.Tier, next.Status, next.Interval, next.PeriodStart, next.PeriodEnd); err != nil {
		return Subscription{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Subscription{}, false, err
	}
	s.Put(next)
	return next, true, nil
}

// MaxTrialExtension bounds one extension: an admin gives days, never months for free.
const MaxTrialExtension = 60

// trialExtended is a trial lengthened by days from its end, or from now once it is over: an owner whose trial
// ran out before they could use it gets the days in full. Only a trial without Stripe is lengthened this way.
func trialExtended(cur Subscription, days int, now time.Time) (Subscription, error) {
	if days < 1 || days > MaxTrialExtension {
		return cur, fmt.Errorf("products: a trial is extended by 1 to %d days", MaxTrialExtension)
	}
	if cur.Interval != IntervalTrial || cur.StripeSubscriptionID != "" {
		return cur, errors.New("products: only a trial is extended, this subscription is not one")
	}
	from := cur.PeriodEnd
	if from.Before(now) {
		from = now
	}
	next := cur
	next.Status = "trialing"
	next.PeriodEnd = from.UTC().Truncate(time.Second).AddDate(0, 0, days)
	return next, nil
}

// ExtendTrial lengthens a user's trial of a product (see trialExtended), saved before it is served.
func (s *Store) ExtendTrial(ctx context.Context, userID, product string, days int, now time.Time) (Subscription, error) {
	p := s.Product(product)
	if p == nil || userID == "" {
		return Subscription{}, errors.New("products: unknown product or user")
	}
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	now = now.UTC().Truncate(time.Second)
	cur, had := s.Subscription(userID, p.ID)
	if s.pool == nil {
		if !had {
			return Subscription{}, errors.New("products: this user has no trial")
		}
		next, err := trialExtended(cur, days, now)
		if err != nil {
			return cur, err
		}
		s.Put(next)
		return next, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Subscription{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "product-grant:"+userID+"/"+p.ID); err != nil {
		return Subscription{}, err
	}
	var saved Subscription
	err = tx.QueryRow(ctx, `
		SELECT user_id, product, tier, status, billing_interval, COALESCE(stripe_subscription_id, ''),
		       COALESCE(current_period_start, created_at), COALESCE(current_period_end, 'epoch'::timestamptz), cancel_at_period_end
		FROM gateway_product_subscriptions WHERE user_id = $1 AND product = $2`, userID, p.ID).
		Scan(&saved.UserID, &saved.Product, &saved.Tier, &saved.Status, &saved.Interval, &saved.StripeSubscriptionID, &saved.PeriodStart, &saved.PeriodEnd, &saved.CancelAtPeriodEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return Subscription{}, errors.New("products: this user has no trial")
	}
	if err != nil {
		return Subscription{}, err
	}
	saved.PeriodStart, saved.PeriodEnd = saved.PeriodStart.UTC(), saved.PeriodEnd.UTC()
	if saved.PeriodEnd.Unix() == 0 {
		saved.PeriodEnd = time.Time{}
	}
	next, err := trialExtended(saved, days, now)
	if err != nil {
		return saved, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE gateway_product_subscriptions SET status = $3, current_period_end = $4, updated_at = NOW()
		WHERE user_id = $1 AND product = $2`, userID, p.ID, next.Status, next.PeriodEnd); err != nil {
		return Subscription{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Subscription{}, err
	}
	s.Put(next)
	return next, nil
}

func grantedFrom(p *Product, tier *Tier, pay Payment, cur Subscription, had bool, now time.Time) (Subscription, error) {
	if had && cur.StripeSubscriptionID != "" && cur.Live(now) {
		return Subscription{}, ErrStripeManaged
	}
	next := Subscription{UserID: pay.UserID, Product: p.ID, Tier: tier.ID, Status: "active", Interval: IntervalPrepaid, PeriodStart: now}
	from := now
	if had && p.LiveFor(cur, now) {
		switch {
		case cur.Interval == IntervalTrial:
			from = cur.PeriodEnd
		case cur.Tier == tier.ID:
			next.PeriodStart = cur.PeriodStart
			from = cur.PeriodEnd
		default:
			if old := p.Tier(cur.Tier); old != nil && old.PriceMonthCents > 0 && tier.PriceMonthCents > 0 {
				left := cur.PeriodEnd.Sub(now)
				from = now.Add(time.Duration(float64(left) * float64(old.PriceMonthCents) / float64(tier.PriceMonthCents))).Truncate(time.Second)
			}
		}
	}
	next.PeriodEnd = from.AddDate(0, pay.Months, 0)
	return next, nil
}

func (s *Store) All(product string) []Subscription {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Subscription
	for _, byProduct := range s.subs {
		if sub, ok := byProduct[product]; ok {
			out = append(out, sub)
		}
	}
	return out
}

func (s *Store) Record(sub Subscription, costUSD float64) {
	if s == nil || costUSD <= 0 || sub.UserID == "" {
		return
	}
	start, _ := sub.Window(time.Now())
	k := usageKey(sub.UserID, sub.Product, start)
	s.mu.Lock()
	s.used[k] += costUSD
	s.pending[k] += costUSD
	s.mu.Unlock()
}

// Hold opens the hold of one request on the credits left in sub's period.
func (s *Store) Hold(sub Subscription) *quota.WalletHold {
	p := s.Product(sub.Product)
	if p == nil {
		return nil
	}
	tier := p.Tier(sub.Tier)
	if tier == nil {
		return nil
	}
	start, _ := sub.Window(time.Now())
	total := tier.Credits / p.Credits(1)
	return s.holds.Hold(usageKey(sub.UserID, sub.Product, start),
		func() float64 { return total - s.Used(sub) },
		func(cost float64) { s.Record(sub, cost) })
}

func (s *Store) Put(sub Subscription) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subs[sub.UserID] == nil {
		s.subs[sub.UserID] = map[string]Subscription{}
	}
	s.subs[sub.UserID][sub.Product] = sub
}

func (s *Store) Reload(ctx context.Context) error {
	if !s.Enabled() || s.pool == nil {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT user_id, product, tier, status, billing_interval, COALESCE(stripe_subscription_id, ''),
		       COALESCE(current_period_start, created_at), COALESCE(current_period_end, 'epoch'::timestamptz), cancel_at_period_end
		FROM gateway_product_subscriptions`)
	if err != nil {
		return err
	}
	subs := map[string]map[string]Subscription{}
	for rows.Next() {
		var sub Subscription
		if err := rows.Scan(&sub.UserID, &sub.Product, &sub.Tier, &sub.Status, &sub.Interval, &sub.StripeSubscriptionID, &sub.PeriodStart, &sub.PeriodEnd, &sub.CancelAtPeriodEnd); err != nil {
			rows.Close()
			return err
		}
		sub.PeriodStart, sub.PeriodEnd = sub.PeriodStart.UTC(), sub.PeriodEnd.UTC()
		if sub.PeriodEnd.Unix() == 0 {
			sub.PeriodEnd = time.Time{}
		}
		if subs[sub.UserID] == nil {
			subs[sub.UserID] = map[string]Subscription{}
		}
		subs[sub.UserID][sub.Product] = sub
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	used := map[string]float64{}
	urows, err := s.pool.Query(ctx, `SELECT user_id, product, period_start, cost_usd FROM gateway_product_usage WHERE period_start > NOW() - INTERVAL '400 days'`)
	if err != nil {
		return err
	}
	for urows.Next() {
		var uid, product string
		var start time.Time
		var cost float64
		if err := urows.Scan(&uid, &product, &start, &cost); err != nil {
			urows.Close()
			return err
		}
		used[usageKey(uid, product, start)] = cost
	}
	urows.Close()
	s.mu.Lock()
	s.subs = subs
	for k, v := range s.pending {
		used[k] += v
	}
	s.used = used
	s.loaded = time.Now()
	s.mu.Unlock()
	return nil
}

// Stop waits for the background loop started by Start to end (its context
// must be done) and writes what is still pending.
func (s *Store) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if s.done != nil {
		select {
		case <-s.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.Flush(ctx)
}

func (s *Store) Flush(ctx context.Context) error {
	if s == nil || s.pool == nil {
		return nil
	}
	s.mu.Lock()
	batch := s.pending
	s.pending = map[string]float64{}
	s.mu.Unlock()
	keys := make([]string, 0, len(batch))
	for k := range batch {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		parts := strings.SplitN(k, "\x00", 3)
		start, err := time.Parse(time.RFC3339, parts[2])
		if err != nil {
			continue
		}
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO gateway_product_usage (user_id, product, period_start, cost_usd, updated_at)
			VALUES ($1, $2, $3, $4, NOW())
			ON CONFLICT (user_id, product, period_start) DO UPDATE
			SET cost_usd = gateway_product_usage.cost_usd + EXCLUDED.cost_usd, updated_at = NOW()`,
			parts[0], parts[1], start, batch[k]); err != nil {
			s.mu.Lock()
			for _, rest := range keys[i:] {
				s.pending[rest] += batch[rest]
			}
			s.mu.Unlock()
			return err
		}
	}
	return nil
}

func (s *Store) Save(ctx context.Context, sub Subscription) error {
	if s.pool != nil {
		var start, end any
		if !sub.PeriodStart.IsZero() {
			start = sub.PeriodStart
		}
		if !sub.PeriodEnd.IsZero() {
			end = sub.PeriodEnd
		}
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO gateway_product_subscriptions
			  (user_id, product, tier, status, billing_interval, stripe_subscription_id, current_period_start, current_period_end, cancel_at_period_end, updated_at)
			VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7, $8, $9, NOW())
			ON CONFLICT (user_id, product) DO UPDATE SET
			  tier = EXCLUDED.tier, status = EXCLUDED.status, billing_interval = EXCLUDED.billing_interval,
			  stripe_subscription_id = EXCLUDED.stripe_subscription_id,
			  current_period_start = COALESCE(EXCLUDED.current_period_start, gateway_product_subscriptions.current_period_start),
			  current_period_end = COALESCE(EXCLUDED.current_period_end, gateway_product_subscriptions.current_period_end),
			  cancel_at_period_end = EXCLUDED.cancel_at_period_end, updated_at = NOW()`,
			sub.UserID, sub.Product, sub.Tier, sub.Status, sub.Interval, sub.StripeSubscriptionID, start, end, sub.CancelAtPeriodEnd); err != nil {
			return err
		}
	}
	if prev, ok := s.Subscription(sub.UserID, sub.Product); ok {
		if sub.PeriodStart.IsZero() {
			sub.PeriodStart = prev.PeriodStart
		}
		if sub.PeriodEnd.IsZero() {
			sub.PeriodEnd = prev.PeriodEnd
		}
	}
	if sub.PeriodStart.IsZero() {
		sub.PeriodStart = time.Now().UTC().Truncate(time.Second)
	}
	s.Put(sub)
	return nil
}

func (s *Store) BySubscriptionID(id string) (Subscription, bool) {
	if s == nil || id == "" {
		return Subscription{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, byProduct := range s.subs {
		for _, sub := range byProduct {
			if sub.StripeSubscriptionID == id {
				return sub, true
			}
		}
	}
	return Subscription{}, false
}

func (s *Store) Start(ctx context.Context) {
	if !s.Enabled() {
		return
	}
	if err := s.Reload(ctx); err != nil {
		log.Warn().Err(err).Msg("products: initial load failed")
	}
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		flush := time.NewTicker(5 * time.Second)
		reload := time.NewTicker(60 * time.Second)
		defer flush.Stop()
		defer reload.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-flush.C:
				if err := s.Flush(ctx); err != nil {
					log.Warn().Err(err).Msg("products: flush failed")
				}
			case <-reload.C:
				if err := s.Flush(ctx); err != nil {
					log.Warn().Err(err).Msg("products: flush failed")
				}
				if err := s.Reload(ctx); err != nil {
					log.Warn().Err(err).Msg("products: reload failed")
				}
			}
		}
	}()
}

type ctxKey struct{}

func WithSubscription(ctx context.Context, sub Subscription) context.Context {
	return context.WithValue(ctx, ctxKey{}, sub)
}

func FromContext(ctx context.Context) (Subscription, bool) {
	sub, ok := ctx.Value(ctxKey{}).(Subscription)
	return sub, ok
}
