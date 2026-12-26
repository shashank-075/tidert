package channelstore

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
)

type linkRow struct {
	Instance     string `gorm:"primaryKey;size:191"`
	Sender       string `gorm:"primaryKey;size:191"`
	UserID       string `gorm:"size:191;not null;index"`
	Conversation string `gorm:"size:191;not null;default:''"`
	App          string `gorm:"size:191;not null;default:''"`
	Context      []byte
	Chat         string `gorm:"size:191;not null;default:''"`
	Told         []byte
	Ask          []byte
	HeardAt      *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (linkRow) TableName() string { return "channel_links" }

func (l linkRow) link() *cq.Link {
	return &cq.Link{Instance: l.Instance, Sender: l.Sender, UserID: l.UserID, Conversation: l.Conversation, App: l.App, Context: l.Context, Chat: l.Chat, Told: l.Told, Ask: l.Ask, Heard: timeOf(l.HeardAt)}
}

type codeRow struct {
	Instance  string `gorm:"primaryKey;size:191"`
	Hash      string `gorm:"primaryKey;size:64"`
	UserID    string `gorm:"size:191;not null"`
	Context   []byte
	ExpiresAt time.Time `gorm:"not null;index"`
}

func (codeRow) TableName() string { return "channel_link_codes" }

var _ cq.Links = (*Store)(nil)

func (s *Store) Link(ctx context.Context, instance, sender string) (*cq.Link, error) {
	var rows []linkRow
	err := s.db.WithContext(ctx).Where("instance = ? AND sender = ?", instance, sender).Limit(1).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0].link(), nil
}

func (s *Store) SaveLink(ctx context.Context, link cq.Link) error {
	return saveLink(s.db.WithContext(ctx), link)
}

func saveLink(tx *gorm.DB, link cq.Link) error {
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "instance"}, {Name: "sender"}},
		DoUpdates: clause.AssignmentColumns([]string{"user_id", "conversation", "app", "context", "chat", "told", "ask", "updated_at"}),
	}).Create(&linkRow{Instance: link.Instance, Sender: link.Sender, UserID: link.UserID, Conversation: link.Conversation, App: link.App, Context: link.Context, Chat: link.Chat, Told: link.Told, Ask: link.Ask}).Error
}

func (s *Store) Assign(ctx context.Context, instance, sender, userID string, about []byte) error {
	ofSameUser := func(column, otherwise string) clause.Expr {
		return clause.Expr{SQL: "CASE WHEN channel_links.user_id = excluded.user_id THEN channel_links." + column + " ELSE " + otherwise + " END"}
	}
	context := ofSameUser("context", "NULL")
	if about != nil {
		context = clause.Expr{SQL: "excluded.context"}
	}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "instance"}, {Name: "sender"}},
		DoUpdates: clause.Assignments(map[string]any{
			"user_id":      clause.Expr{SQL: "excluded.user_id"},
			"updated_at":   clause.Expr{SQL: "excluded.updated_at"},
			"conversation": ofSameUser("conversation", "''"),
			"app":          ofSameUser("app", "''"),
			"ask":          ofSameUser("ask", "NULL"),
			"told":         ofSameUser("told", "NULL"),
			"context":      context,
		}),
	}).Create(&linkRow{Instance: instance, Sender: sender, UserID: userID, Context: about}).Error
}

// ForgetUser also reaches the accounts of these instances.
func (s *Store) ForgetUser(ctx context.Context, instances []string, userID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, id := range instances {
			accounts := id + "/"
			for _, table := range []any{&linkRow{}, &codeRow{}} {
				if err := tx.Where("user_id = ? AND (instance = ? OR substr(instance, 1, ?) = ?)", userID, id, len(accounts), accounts).Delete(table).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Store) SetConversation(ctx context.Context, link cq.Link) error {
	return s.db.WithContext(ctx).Model(&linkRow{}).
		Where("instance = ? AND sender = ? AND user_id = ?", link.Instance, link.Sender, link.UserID).
		Updates(map[string]any{"conversation": link.Conversation, "chat": link.Chat}).Error
}

func (s *Store) SetAsk(ctx context.Context, instance, sender string, ask []byte) error {
	return s.db.WithContext(ctx).Model(&linkRow{}).Where("instance = ? AND sender = ?", instance, sender).Update("ask", ask).Error
}

func (s *Store) Tell(ctx context.Context, link cq.Link, text string, limit int, items ...cq.NewItem) (bool, error) {
	fresh := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		n, err := add(tx, items)
		if err != nil || n == 0 {
			return err
		}
		fresh = true
		of := tx.Model(&linkRow{}).Where("instance = ? AND sender = ? AND user_id = ?", link.Instance, link.Sender, link.UserID)
		read := of.Session(&gorm.Session{})
		if tx.Name() == "postgres" {
			read = read.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var rows []linkRow
		if err := read.Find(&rows).Error; err != nil || len(rows) == 0 {
			return err
		}
		var told []string
		if len(rows[0].Told) > 0 {
			if err := json.Unmarshal(rows[0].Told, &told); err != nil {
				return err
			}
		}
		told = append(told, text)
		raw, err := json.Marshal(told)
		for err == nil && len(raw) > limit && len(told) > 1 {
			told = told[1:]
			raw, err = json.Marshal(told)
		}
		if err != nil {
			return err
		}
		return of.Session(&gorm.Session{}).Update("told", raw).Error
	})
	return fresh, err
}

func (s *Store) ClearTold(ctx context.Context, instance, sender string, read []byte) error {
	return s.db.WithContext(ctx).Model(&linkRow{}).Where("instance = ? AND sender = ? AND told = ?", instance, sender, read).Update("told", nil).Error
}

func (s *Store) DeleteLink(ctx context.Context, instance, sender string) error {
	return s.db.WithContext(ctx).Where("instance = ? AND sender = ?", instance, sender).Delete(&linkRow{}).Error
}

func (s *Store) ListLinks(ctx context.Context, instance, userID, after string, limit int) ([]cq.Link, error) {
	var rows []linkRow
	q := s.db.WithContext(ctx).Where("instance = ? AND sender > ?", instance, after)
	if userID != "" {
		q = q.Where("user_id = ?", userID)
	}
	if err := q.Order("sender").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]cq.Link, len(rows))
	for i, r := range rows {
		out[i] = *r.link()
	}
	return out, nil
}

func (s *Store) SaveCode(ctx context.Context, instance, codeHash, userID string, about []byte, expires time.Time) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("expires_at < ?", time.Now().UTC()).Delete(&codeRow{}).Error; err != nil {
			return err
		}
		return tx.Create(&codeRow{Instance: instance, Hash: codeHash, UserID: userID, Context: about, ExpiresAt: expires.UTC()}).Error
	})
}

func (s *Store) Redeem(ctx context.Context, instance, codeHash, sender string) (*cq.Link, error) {
	var link *cq.Link
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Deleting is what uses the code: of two senders at once, one gets the row.
		var used []codeRow
		if err := tx.Clauses(clause.Returning{}).Where("instance = ? AND hash = ? AND expires_at >= ?", instance, codeHash, time.Now().UTC()).
			Delete(&used).Error; err != nil || len(used) == 0 {
			return err
		}
		link = &cq.Link{Instance: instance, Sender: sender, UserID: used[0].UserID, Context: used[0].Context}
		return saveLink(tx, *link)
	})
	if err != nil {
		return nil, err
	}
	return link, nil
}
