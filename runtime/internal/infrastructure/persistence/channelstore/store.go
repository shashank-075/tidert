// Package channelstore keeps the messages of the channels in the database shared by the runtime's instances.
package channelstore

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
)

type itemState string

const (
	itemPending itemState = "pending"
	itemLeased  itemState = "leased"
	itemDone    itemState = "done"
	itemFailed  itemState = "failed"
	// itemHeld waits for the person to write. It is out of its lane: the messages behind it go.
	itemHeld itemState = "held"
)

// row is one message on its way in or out. The two partial indexes hold the unfinished rows only, so taking a
// message costs the same whatever the past of its chat.
type row struct {
	ID        uint64       `gorm:"primaryKey;autoIncrement;index:idx_channel_items_open_lane,priority:2"`
	Direction cq.Direction `gorm:"size:8;not null;index:idx_channel_items_open_due,priority:1,where:state IN ('pending'\\,'leased')"`
	Instance  string       `gorm:"size:191;not null;index:idx_channel_items_held,priority:1,where:state = 'held';index:idx_channel_items_message,priority:1,where:message_id <> ''"`
	// Provider is empty on the rows stored before the column was.
	Provider    string    `gorm:"size:191;not null;default:''"`
	Chat        string    `gorm:"size:191;not null"`
	Sender      string    `gorm:"size:191;not null;default:'';index:idx_channel_items_held,priority:2,where:state = 'held'"`
	MessageID   string    `gorm:"size:400;not null;default:'';index:idx_channel_items_message,priority:2,where:message_id <> ''"`
	Lane        string    `gorm:"size:400;not null;index:idx_channel_items_open_lane,priority:1,where:state IN ('pending'\\,'leased')"`
	Key         string    `gorm:"size:400;not null;uniqueIndex"`
	Payload     []byte    `gorm:"not null"`
	State       itemState `gorm:"size:16;not null"`
	Attempts    int       `gorm:"not null;default:0"`
	RunAfter    time.Time `gorm:"not null;index:idx_channel_items_open_due,priority:2"`
	LockedUntil *time.Time
	ClaimToken  string `gorm:"size:64;not null;default:''"`
	LastError   string `gorm:"type:text"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
	EndedAt     *time.Time `gorm:"index"`
}

func (row) TableName() string { return "channel_items" }

func (r row) item() cq.Item {
	return cq.Item{ID: r.ID, Direction: r.Direction, Instance: r.Instance, Chat: r.Chat, Key: r.Key, Payload: r.Payload, Attempts: r.Attempts, ClaimToken: r.ClaimToken, At: r.CreatedAt, Sender: r.Sender}
}

func newRow(n cq.NewItem, now time.Time) row {
	scope := string(n.Direction) + ":" + n.Instance + ":"
	return row{Direction: n.Direction, Instance: n.Instance, Provider: cq.Provider(n.Instance), Chat: n.Chat, Sender: n.Sender, Lane: scope + n.Chat, Key: scope + n.Key, Payload: n.Payload, State: itemPending, RunAfter: now}
}

type pluginState struct {
	Instance string `gorm:"primaryKey;size:191"`
	Name     string `gorm:"primaryKey;size:191"`
	Value    []byte
}

func (pluginState) TableName() string { return "channel_plugin_state" }

type Store struct {
	db *gorm.DB
}

var _ cq.Store = (*Store)(nil)

func New(db *gorm.DB) (*Store, error) {
	if err := db.AutoMigrate(&row{}, &pluginState{}, &linkRow{}, &codeRow{}, &accountRow{}); err != nil {
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Add(ctx context.Context, items ...cq.NewItem) (int, error) {
	return add(s.db.WithContext(ctx), items)
}

func add(tx *gorm.DB, items []cq.NewItem) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	now := time.Now().UTC()
	rows := make([]row, len(items))
	for i, n := range items {
		rows[i] = newRow(n, now)
	}
	res := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}}, DoNothing: true}).Create(&rows)
	return int(res.RowsAffected), res.Error
}

// The first unfinished item of its lane, due, and not held by a live worker.
const claimable = `channel_items.direction = @direction AND run_after <= @now
	AND state IN ('pending', 'leased') AND (state = 'pending' OR (state = 'leased' AND locked_until < @now))
	AND NOT EXISTS (SELECT 1 FROM channel_items earlier
		WHERE earlier.lane = channel_items.lane AND earlier.id < channel_items.id AND earlier.state IN ('pending', 'leased'))`

// claimed is an item to take, with the link of its sender when there is one.
type claimed struct {
	ID           uint64
	UserID       *string
	Conversation *string
	App          *string
	Context      []byte
	Told         []byte
	Ask          []byte
	HeardAt      *time.Time
	PausedUntil  *time.Time
}

func (s *Store) Claim(ctx context.Context, direction cq.Direction, providers []string, limit int, lease time.Duration) ([]cq.Item, error) {
	now := time.Now().UTC()
	args := map[string]any{"direction": direction, "now": now}
	token := uuid.NewString()
	var rows []row
	links := map[uint64]claimed{}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The sender's link comes with the claim: handling a message reads nothing more, and what it uses is current
		// whatever another instance changed.
		sel := tx.Model(&row{}).Joins("LEFT JOIN channel_links link ON link.instance = channel_items.instance AND link.sender = channel_items.sender").
			Where("(channel_items.provider IN ? OR (channel_items.provider = '' AND channel_items.instance IN ?))", providers, providers).Where(claimable, args).Order("channel_items.id").Limit(limit)
		if tx.Name() == "postgres" {
			sel = sel.Clauses(clause.Locking{Strength: "UPDATE", Table: clause.Table{Name: "channel_items"}, Options: "SKIP LOCKED"})
		}
		var found []claimed
		err := sel.Select("channel_items.id, link.user_id, link.conversation, link.app, link.context, link.told, link.ask, link.heard_at, link.paused_until").Scan(&found).Error
		if err != nil || len(found) == 0 {
			return err
		}
		ids := make([]uint64, len(found))
		for i, f := range found {
			ids[i], links[f.ID] = f.ID, f
		}
		return tx.Model(&rows).Clauses(clause.Returning{}).Where("id IN ?", ids).Where(claimable, args).Updates(map[string]any{
			"state": itemLeased, "locked_until": now.Add(lease), "claim_token": token, "attempts": gorm.Expr("attempts + 1"),
		}).Error
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b row) int { return cmp.Compare(a.ID, b.ID) })
	out := make([]cq.Item, len(rows))
	for i, r := range rows {
		out[i] = r.item()
		if l := links[r.ID]; l.UserID != nil {
			out[i].Link = &cq.Link{Instance: r.Instance, Sender: r.Sender, UserID: *l.UserID, Conversation: *l.Conversation, App: *l.App, Context: l.Context, Told: l.Told, Ask: l.Ask, Heard: timeOf(l.HeardAt), PausedUntil: timeOf(l.PausedUntil)}
		}
	}
	return out, nil
}

func (s *Store) Extend(ctx context.Context, items []cq.Item, lease time.Duration) ([]cq.Item, error) {
	if len(items) == 0 {
		return nil, nil
	}
	ids, tokens := make([]uint64, len(items)), map[string]bool{}
	for i, it := range items {
		ids[i], tokens[it.ClaimToken] = it.ID, true
	}
	mine := func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&row{}).Where("id IN ? AND state = ? AND claim_token IN ?", ids, itemLeased, slices.Collect(maps.Keys(tokens)))
	}
	if err := mine(s.db.WithContext(ctx)).Update("locked_until", time.Now().UTC().Add(lease)).Error; err != nil {
		return nil, err
	}
	var rows []row
	if err := mine(s.db.WithContext(ctx)).Select("id", "claim_token").Find(&rows).Error; err != nil {
		return nil, err
	}
	held := map[uint64]string{}
	for _, r := range rows {
		held[r.ID] = r.ClaimToken
	}
	var lost []cq.Item
	for _, it := range items {
		if held[it.ID] != it.ClaimToken {
			lost = append(lost, it)
		}
	}
	return lost, nil
}

func (s *Store) Outcomes(ctx context.Context, instance string, keys []string) ([]cq.Outcome, error) {
	full, short := make([]string, len(keys)), map[string]string{}
	for i, k := range keys {
		full[i] = newRow(cq.NewItem{Direction: cq.Outbound, Instance: instance, Key: k}, time.Time{}).Key
		short[full[i]] = k
	}
	var rows []row
	if err := s.db.WithContext(ctx).Where("key IN ?", full).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]cq.Outcome, len(rows))
	for i, r := range rows {
		out[i] = cq.Outcome{Key: short[r.Key], Sender: r.Sender, Payload: r.Payload, Done: r.State == itemDone, Failed: r.State == itemFailed, Held: r.State == itemHeld, Reason: r.LastError}
	}
	return out, nil
}

func (s *Store) Purge(ctx context.Context, before time.Time, limit int) (int, error) {
	old := s.db.Model(&row{}).Select("id").Where("ended_at < ? OR (state = 'held' AND created_at < ?)", before.UTC(), before.UTC()).Limit(limit)
	res := s.db.WithContext(ctx).Where("id IN (?)", old).Delete(&row{})
	if res.Error != nil {
		return 0, res.Error
	}
	// Every worker has long seen that these accounts were removed.
	err := s.db.WithContext(ctx).Where("removed_at < ?", before.UTC()).Delete(&accountRow{}).Error
	return int(res.RowsAffected), err
}

func (s *Store) Following(ctx context.Context, it cq.Item) ([]cq.Item, error) {
	lane := laneOf(it.Direction, it.Instance, it.Chat)
	var rows []row
	err := s.db.WithContext(ctx).Where("lane = ? AND id > ? AND state IN ('pending', 'leased')", lane, it.ID).Order("id").Find(&rows).Error
	out := make([]cq.Item, len(rows))
	for i, r := range rows {
		out[i] = r.item()
	}
	return out, err
}

func (s *Store) Absorb(ctx context.Context, it cq.Item, followers []cq.Item, payload []byte) error {
	ids := make([]uint64, len(followers))
	for i, f := range followers {
		ids[i] = f.ID
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := held(tx, it, map[string]any{"payload": payload}); err != nil {
			return err
		}
		res := tx.Model(&row{}).Where("id IN ? AND state = ?", ids, itemPending).Updates(map[string]any{"state": itemDone, "ended_at": time.Now().UTC()})
		if res.Error == nil && res.RowsAffected != int64(len(ids)) {
			return cq.ErrLeaseLost
		}
		return res.Error
	})
}

func laneOf(d cq.Direction, instance, chat string) string {
	return newRow(cq.NewItem{Direction: d, Instance: instance, Chat: chat}, time.Time{}).Lane
}

func (s *Store) Drop(ctx context.Context, chat string, before cq.Item) ([]cq.Item, error) {
	return drop(s.db.WithContext(ctx), before.Instance, chat, before.ID, "stopped by the person")
}

// drop ends the unfinished inbound items of a chat, oldest first: those before an id, or all of them when it is 0.
func drop(tx *gorm.DB, instance, chat string, before uint64, why string) ([]cq.Item, error) {
	var rows []row
	q := tx.Model(&rows).Clauses(clause.Returning{}).Where("lane = ? AND state IN ('pending', 'leased')", laneOf(cq.Inbound, instance, chat))
	if before > 0 {
		q = q.Where("id < ?", before)
	}
	err := q.Updates(map[string]any{"state": itemDone, "ended_at": time.Now().UTC(), "locked_until": nil, "claim_token": "", "last_error": why}).Error
	slices.SortFunc(rows, func(a, b row) int { return cmp.Compare(a.ID, b.ID) })
	out := make([]cq.Item, len(rows))
	for i, r := range rows {
		out[i] = r.item()
	}
	return out, err
}

func (s *Store) Finish(ctx context.Context, it cq.Item, produced ...cq.NewItem) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := held(tx, it, map[string]any{"state": itemDone, "ended_at": time.Now().UTC(), "locked_until": nil, "claim_token": "", "last_error": "", "message_id": it.MessageID}); err != nil {
			return err
		}
		_, err := add(tx, produced)
		return err
	})
}

func (s *Store) Retry(ctx context.Context, it cq.Item, after time.Duration, reason string) error {
	return held(s.db.WithContext(ctx), it, map[string]any{
		"state": itemPending, "run_after": time.Now().UTC().Add(after), "locked_until": nil, "claim_token": "", "last_error": reason,
	})
}

func (s *Store) Release(ctx context.Context, it cq.Item, after time.Duration) error {
	return held(s.db.WithContext(ctx), it, map[string]any{
		"state": itemPending, "run_after": time.Now().UTC().Add(after), "locked_until": nil, "claim_token": "", "attempts": gorm.Expr("attempts - 1"),
	})
}

func (s *Store) Fail(ctx context.Context, it cq.Item, reason string, produced ...cq.NewItem) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := held(tx, it, map[string]any{"state": itemFailed, "ended_at": time.Now().UTC(), "locked_until": nil, "claim_token": "", "last_error": reason}); err != nil {
			return err
		}
		_, err := add(tx, produced)
		return err
	})
}

func (s *Store) Hold(ctx context.Context, it cq.Item, since time.Time) (bool, error) {
	kept := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Locked against Heard: a person who writes now either is seen here, or finds the item held.
		link := tx.Where("instance = ? AND sender = ?", it.Instance, it.Sender)
		if tx.Name() == "postgres" {
			link = link.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var rows []linkRow
		if err := link.Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > 0 && !timeOf(rows[0].HeardAt).Before(since) {
			return nil
		}
		kept = true
		return held(tx, it, map[string]any{"state": itemHeld, "locked_until": nil, "claim_token": "", "attempts": 0, "message_id": it.MessageID})
	})
	return kept && err == nil, err
}

func (s *Store) Heard(ctx context.Context, instance, sender string, at time.Time) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&linkRow{}).Where("instance = ? AND sender = ?", instance, sender).Update("heard_at", at.UTC())
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		return tx.Model(&row{}).Where("instance = ? AND sender = ? AND state = 'held'", instance, sender).
			Updates(map[string]any{"state": itemPending, "run_after": time.Now().UTC()}).Error
	})
}

func (s *Store) Undelivered(ctx context.Context, instance, messageID, reason string) (*cq.Item, error) {
	if messageID == "" {
		return nil, nil
	}
	var rows []row
	named := func() *gorm.DB {
		return s.db.WithContext(ctx).Model(&rows).Clauses(clause.Returning{}).Where("instance = ? AND message_id = ? AND message_id <> ''", instance, messageID)
	}
	// Without its message id, a held item no longer counts as an invitation: the next one is sent again.
	err := named().Where("state = 'held'").Updates(map[string]any{"message_id": "", "last_error": reason}).Error
	stillHeld := err == nil && len(rows) > 0
	if err == nil && !stillHeld {
		err = named().Where("state IN ('done', 'failed')").Updates(map[string]any{"state": itemFailed, "last_error": reason, "ended_at": time.Now().UTC()}).Error
	}
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	it := rows[0].item()
	it.Held = stillHeld
	return &it, nil
}

func (s *Store) Invited(ctx context.Context, instance, sender string, since time.Time) (bool, error) {
	var ids []uint64
	err := s.db.WithContext(ctx).Model(&row{}).
		Where("instance = ? AND sender = ? AND state = 'held' AND message_id <> '' AND created_at >= ?", instance, sender, since.UTC()).
		Limit(1).Pluck("id", &ids).Error
	return len(ids) > 0, err
}

func timeOf(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

func held(tx *gorm.DB, it cq.Item, changes map[string]any) error {
	res := tx.Model(&row{}).Where("id = ? AND state = ? AND claim_token = ?", it.ID, itemLeased, it.ClaimToken).Updates(changes)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return cq.ErrLeaseLost
	}
	return nil
}

func (s *Store) PluginState(ctx context.Context, instance, key string) (json.RawMessage, error) {
	var found pluginState
	err := s.db.WithContext(ctx).Where("instance = ? AND name = ?", instance, key).Limit(1).Find(&found).Error
	return found.Value, err
}

func (s *Store) SetPluginState(ctx context.Context, instance, key string, value json.RawMessage) error {
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).
		Create(&pluginState{Instance: instance, Name: key, Value: value}).Error
}
