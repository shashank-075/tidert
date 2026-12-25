package publicapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

// Plans: a creator's own offers for the end users of a project (free, pro…).
// TideRT names none of them; it only counts and enforces.

const (
	CounterMessages = "messages"

	PeriodDay      = "day"
	PeriodWeek     = "week"
	PeriodMonth    = "month"
	PeriodLifetime = "lifetime"

	maxPlans    = 20
	maxLimits   = 30
	maxFeatures = 50
)

var (
	ErrPlanNotFound = errors.New("publicapi: plan not found")
	planKeyRe       = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	featureKeyRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,39}$`)
)

// Counters TideRT counts itself. More come later (cost, the creator's own).
var knownCounters = map[string]bool{CounterMessages: true}

type Limit struct {
	Counter string  `json:"counter"`
	Amount  float64 `json:"amount"`
	Period  string  `json:"period"`
}

type Plan struct {
	Key       string         `json:"key"`
	Name      string         `json:"name"`
	IsDefault bool           `json:"is_default"`
	Position  int            `json:"position"`
	Limits    []Limit        `json:"limits"`
	Features  map[string]any `json:"features"`
}

func validLimits(ls []Limit) error {
	if len(ls) > maxLimits {
		return ErrBadInput
	}
	for _, l := range ls {
		if !knownCounters[l.Counter] || l.Amount < 0 || l.Amount > 1e9 || math.IsNaN(l.Amount) || l.Amount != math.Trunc(l.Amount) {
			return ErrBadInput
		}
		switch l.Period {
		case PeriodDay, PeriodWeek, PeriodMonth, PeriodLifetime:
		default:
			return ErrBadInput
		}
	}
	return nil
}

func validFeatures(f map[string]any) error {
	if len(f) > maxFeatures {
		return ErrBadInput
	}
	for k, v := range f {
		if !featureKeyRe.MatchString(k) {
			return ErrBadInput
		}
		switch t := v.(type) {
		case bool, float64:
		case string:
			if len(t) > 200 {
				return ErrBadInput
			}
		default:
			return ErrBadInput
		}
	}
	return nil
}

func validPlan(p Plan) error {
	if !planKeyRe.MatchString(p.Key) {
		return ErrBadInput
	}
	if n := strings.TrimSpace(p.Name); n == "" || len(n) > 80 {
		return ErrBadInput
	}
	if err := validLimits(p.Limits); err != nil {
		return err
	}
	return validFeatures(p.Features)
}

func planOf(r models.PublicPlan) Plan {
	p := Plan{Key: r.Key, Name: r.Name, IsDefault: r.IsDefault, Position: r.Position, Limits: []Limit{}, Features: map[string]any{}}
	_ = json.Unmarshal([]byte(r.Limits), &p.Limits)
	_ = json.Unmarshal([]byte(r.Features), &p.Features)
	if p.Limits == nil {
		p.Limits = []Limit{}
	}
	if p.Features == nil {
		p.Features = map[string]any{}
	}
	return p
}

// PlansOf lists a project's plans (system use, no owner check).
func (s *Store) PlansOf(ctx context.Context, projectID string) ([]Plan, error) {
	l, version, mem := rememberList(s.db, tablePlans)
	if mem {
		if plans, hit := l.plans.Get(projectID, version); hit {
			return clonePlans(plans), nil
		}
	}
	var rows []models.PublicPlan
	if err := s.db.WithContext(ctx).Where("project_id = ?", projectID).Order("position, created_at").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Plan, 0, len(rows))
	for _, r := range rows {
		out = append(out, planOf(r))
	}
	if mem {
		l.plans.Put(projectID, version, clonePlans(out))
	}
	return out, nil
}

func (s *Store) ListPlans(ctx context.Context, ownerScope, projectID string) ([]Plan, error) {
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return nil, err
	}
	return s.PlansOf(ctx, projectID)
}

// SavePlan creates or replaces the plan p.Key. The first plan of a project is
// its default; making a plan the default unmarks the previous one.
func (s *Store) SavePlan(ctx context.Context, ownerScope, projectID string, p Plan) (Plan, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Features == nil {
		p.Features = map[string]any{}
	}
	if p.Limits == nil {
		p.Limits = []Limit{}
	}
	if err := validPlan(p); err != nil {
		return Plan{}, err
	}
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return Plan{}, err
	}
	limits, _ := json.Marshal(p.Limits)
	features, _ := json.Marshal(p.Features)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n int64
		tx.Model(&models.PublicPlan{}).Where("project_id = ?", projectID).Count(&n)
		var cur models.PublicPlan
		err := tx.First(&cur, "project_id = ? AND key = ?", projectID, p.Key).Error
		now := time.Now()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if n >= maxPlans {
				return ErrBadInput
			}
			if n == 0 {
				p.IsDefault = true
			}
			cur = models.PublicPlan{ID: uuid.NewString(), ProjectID: projectID, Key: p.Key, CreatedAt: now}
		} else if err != nil {
			return err
		} else if cur.IsDefault {
			p.IsDefault = true // the default is changed by marking another plan, never by unmarking it
		}
		if p.IsDefault {
			if err := tx.Model(&models.PublicPlan{}).Where("project_id = ? AND key <> ?", projectID, p.Key).Update("is_default", false).Error; err != nil {
				return err
			}
		}
		cur.Name, cur.IsDefault, cur.Position = p.Name, p.IsDefault, p.Position
		cur.Limits, cur.Features, cur.UpdatedAt = string(limits), string(features), now
		return tx.Save(&cur).Error
	})
	if err != nil {
		return Plan{}, err
	}
	return p, nil
}

// DeletePlan removes a plan; its users go back to the default. The default
// plan cannot be deleted while other plans exist.
func (s *Store) DeletePlan(ctx context.Context, ownerScope, projectID, key string) error {
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var cur models.PublicPlan
		if err := tx.First(&cur, "project_id = ? AND key = ?", projectID, key).Error; err != nil {
			return ErrPlanNotFound
		}
		var n int64
		tx.Model(&models.PublicPlan{}).Where("project_id = ?", projectID).Count(&n)
		if cur.IsDefault && n > 1 {
			return ErrBadInput
		}
		if err := tx.Model(&models.PublicEndUser{}).Where("project_id = ? AND plan_key = ?", projectID, key).
			Updates(map[string]any{"plan_key": "", "plan_until": nil}).Error; err != nil {
			return err
		}
		return tx.Delete(&models.PublicPlan{}, "id = ?", cur.ID).Error
	})
}

// GetEndUser loads one end user of an owner's project, blocked or not.
func (s *Store) GetEndUser(ctx context.Context, ownerScope, projectID, id string) (*models.PublicProject, *models.PublicEndUser, error) {
	p, err := s.GetProject(ctx, ownerScope, projectID)
	if err != nil {
		return nil, nil, err
	}
	var u models.PublicEndUser
	if err := s.db.WithContext(ctx).First(&u, "id = ? AND project_id = ?", id, projectID).Error; err != nil {
		return nil, nil, ErrNotFound
	}
	return p, &u, nil
}

// SetEndUserPlan puts an end user on a plan (” = the default) until a date
// (nil = no end). System use: callers check the right to do it.
func (s *Store) SetEndUserPlan(ctx context.Context, projectID, endUserID, key string, until *time.Time) error {
	if key != "" {
		var n int64
		s.db.WithContext(ctx).Model(&models.PublicPlan{}).Where("project_id = ? AND key = ?", projectID, key).Count(&n)
		if n == 0 {
			return ErrPlanNotFound
		}
	}
	res := s.db.WithContext(ctx).Model(&models.PublicEndUser{}).Where("id = ? AND project_id = ?", endUserID, projectID).
		Updates(map[string]any{"plan_key": key, "plan_until": until})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// SetEndUserLimits replaces the user's own exceptions (nil clears them).
func (s *Store) SetEndUserLimits(ctx context.Context, projectID, endUserID string, ls []Limit) error {
	if err := validLimits(ls); err != nil {
		return err
	}
	raw := ""
	if ls != nil {
		b, _ := json.Marshal(ls)
		raw = string(b)
	}
	res := s.db.WithContext(ctx).Model(&models.PublicEndUser{}).Where("id = ? AND project_id = ?", endUserID, projectID).
		Update("limits_override", raw)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// EffectivePlan is the plan an end user is on now: theirs while it exists and
// has not ended, else the project's default. ok is false when the project has
// no plan at all.
func EffectivePlan(plans []Plan, u *models.PublicEndUser, now time.Time) (Plan, bool) {
	var def *Plan
	for i := range plans {
		if plans[i].IsDefault {
			def = &plans[i]
		}
	}
	if u != nil && u.PlanKey != "" && (u.PlanUntil == nil || now.Before(*u.PlanUntil)) {
		for _, p := range plans {
			if p.Key == u.PlanKey {
				return p, true
			}
		}
	}
	if def != nil {
		return *def, true
	}
	return Plan{}, false
}

// UserLimits: the user's own exceptions replace, counter by counter, the
// limits of their plan.
func UserLimits(plan Plan, u *models.PublicEndUser) []Limit {
	var over []Limit
	if u != nil && u.LimitsOverride != "" {
		_ = json.Unmarshal([]byte(u.LimitsOverride), &over)
	}
	if len(over) == 0 {
		return plan.Limits
	}
	overridden := map[string]bool{}
	for _, l := range over {
		overridden[l.Counter] = true
	}
	out := append([]Limit{}, over...)
	for _, l := range plan.Limits {
		if !overridden[l.Counter] {
			out = append(out, l)
		}
	}
	return out
}

// ProjectLocation: the project's calendar (UTC when unset or unknown).
func ProjectLocation(p *models.PublicProject) *time.Location {
	if tz := SettingsOf(p).Quota.Timezone; tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}

// Window names the calendar window of period that holds now, and when it ends.
func Window(period string, now time.Time, loc *time.Location) (string, time.Time) {
	t := now.In(loc)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	switch period {
	case PeriodDay:
		return day.Format("2006-01-02"), day.AddDate(0, 0, 1)
	case PeriodWeek:
		y, w := t.ISOWeek()
		back := (int(t.Weekday()) + 6) % 7
		return fmt.Sprintf("%d-W%02d", y, w), day.AddDate(0, 0, 7-back)
	case PeriodMonth:
		first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
		return first.Format("2006-01"), first.AddDate(0, 1, 0)
	}
	return "all", time.Time{}
}

// Block says which limit refused a use.
type Block struct {
	Scope    string    `json:"scope"` // user | project
	Counter  string    `json:"counter"`
	Limit    float64   `json:"limit"`
	Used     float64   `json:"used"`
	Period   string    `json:"period"`
	ResetsAt time.Time `json:"resets_at"`
	Plan     string    `json:"plan,omitempty"`
}

// bucket is one row to count: a (who, window) pair, with the strictest limit
// that applies to it (-1 = only counted, never refused).
type bucket struct {
	user   string
	period string
	window string
	resets time.Time
	limit  float64
}

// Consume counts amount of counter for an end user, against their limits and
// the project's, all or nothing: either every limit has room and every count
// moves, or none does and the first full limit is returned. Concurrent calls
// can never go over a limit (each count is a conditional update).
func (s *Store) Consume(ctx context.Context, p *models.PublicProject, u *models.PublicEndUser, counter string, amount float64, now time.Time) (*Block, error) {
	plans, err := s.PlansOf(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	plan, _ := EffectivePlan(plans, u, now)
	loc := ProjectLocation(p)
	byKey := map[string]*bucket{}
	var buckets []*bucket
	add := func(user string, l Limit) {
		win, resets := Window(l.Period, now, loc)
		k := user + "\x00" + win
		b := byKey[k]
		if b == nil {
			b = &bucket{user: user, period: l.Period, window: win, resets: resets, limit: -1}
			byKey[k] = b
			buckets = append(buckets, b)
		}
		if l.Amount >= 0 && (b.limit < 0 || l.Amount < b.limit) {
			b.limit = l.Amount
		}
	}
	for _, l := range UserLimits(plan, u) {
		if l.Counter == counter {
			add(u.ID, l)
		}
	}
	for _, l := range SettingsOf(p).Quota.ProjectLimits {
		if l.Counter == counter {
			add("", l)
		}
	}
	// Day and month are always counted, limited or not, so usage can be shown.
	for _, who := range []string{u.ID, ""} {
		for _, per := range []string{PeriodDay, PeriodMonth} {
			add(who, Limit{Counter: counter, Amount: -1, Period: per})
		}
	}
	sort.SliceStable(buckets, func(i, j int) bool { return buckets[i].limit >= 0 && buckets[j].limit < 0 })

	// In memory, all or nothing under one lock: on this node concurrent uses can
	// never go over a limit. The counts reach the database in the background.
	m := meterOf(s.db)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range buckets {
		if b.limit < 0 {
			continue
		}
		c := m.count(usageKey{project: p.ID, user: b.user, counter: counter, window: b.window})
		if used := c.stored + c.pending; used+amount > b.limit {
			block := &Block{Scope: "user", Counter: counter, Limit: b.limit, Used: used, Period: b.period, ResetsAt: b.resets, Plan: plan.Key}
			if b.user == "" {
				block.Scope, block.Plan = "project", ""
			}
			return block, nil
		}
	}
	for _, b := range buckets {
		c := m.count(usageKey{project: p.ID, user: b.user, counter: counter, window: b.window})
		c.pending += amount
		c.resets, c.touched = b.resets, now
	}
	return nil, nil
}

// UsageLine is one counter of an end user (or of the project) in one window.
type UsageLine struct {
	Counter  string     `json:"counter"`
	Period   string     `json:"period"`
	Used     float64    `json:"used"`
	Limit    *float64   `json:"limit"` // nil = unlimited
	ResetsAt *time.Time `json:"resets_at,omitempty"`
}

// PlanView is what a person (or the creator) sees of a user's plan now.
type PlanView struct {
	Plan     string         `json:"plan"`
	Name     string         `json:"name"`
	Until    *time.Time     `json:"until,omitempty"`
	Features map[string]any `json:"features"`
	Usage    []UsageLine    `json:"usage"`
}

// UserPlan reports the plan an end user is on, its features, and for every
// limited counter (plus messages today and this month) what is used and left.
func (s *Store) UserPlan(ctx context.Context, p *models.PublicProject, u *models.PublicEndUser, now time.Time) (PlanView, error) {
	plans, err := s.PlansOf(ctx, p.ID)
	if err != nil {
		return PlanView{}, err
	}
	plan, _ := EffectivePlan(plans, u, now)
	view := PlanView{Plan: plan.Key, Name: plan.Name, Features: plan.Features, Usage: []UsageLine{}}
	if view.Features == nil {
		view.Features = map[string]any{}
	}
	if plan.Key != "" && plan.Key == u.PlanKey && u.PlanUntil != nil {
		view.Until = u.PlanUntil
	}
	loc := ProjectLocation(p)
	lines := map[string]*UsageLine{}
	var order []string
	add := func(counter, period string, limit *float64) {
		k := counter + "/" + period
		if l, ok := lines[k]; ok {
			if limit != nil && (l.Limit == nil || *limit < *l.Limit) {
				l.Limit = limit
			}
			return
		}
		win, resets := Window(period, now, loc)
		used, known := meterOf(s.db).used(usageKey{project: p.ID, user: u.ID, counter: counter, window: win})
		if !known {
			var cur models.PublicUsage
			s.db.WithContext(ctx).Where("project_id = ? AND end_user_id = ? AND counter = ? AND bucket = ?", p.ID, u.ID, counter, win).Limit(1).Find(&cur)
			used = cur.Used
		}
		line := &UsageLine{Counter: counter, Period: period, Used: used, Limit: limit}
		if !resets.IsZero() {
			line.ResetsAt = &resets
		}
		lines[k] = line
		order = append(order, k)
	}
	for _, l := range UserLimits(plan, u) {
		amount := l.Amount
		add(l.Counter, l.Period, &amount)
	}
	add(CounterMessages, PeriodDay, nil)
	add(CounterMessages, PeriodMonth, nil)
	for _, k := range order {
		view.Usage = append(view.Usage, *lines[k])
	}
	return view, nil
}
