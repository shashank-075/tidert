package channelstore

import (
	"context"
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
	Ask          []byte
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (linkRow) TableName() string { return "channel_links" }

func (l linkRow) link() *cq.Link {
	return &cq.Link{Instance: l.Instance, Sender: l.Sender, UserID: l.UserID, Conversation: l.Conversation, App: l.App, Context: l.Context, Ask: l.Ask}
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
		DoUpdates: clause.AssignmentColumns([]string{"user_id", "conversation", "app", "context", "ask", "updated_at"}),
	}).Create(&linkRow{Instance: link.Instance, Sender: link.Sender, UserID: link.UserID, Conversation: link.Conversation, App: link.App, Context: link.Context, Ask: link.Ask}).Error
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
			"context":      context,
		}),
	}).Create(&linkRow{Instance: instance, Sender: sender, UserID: userID, Context: about}).Error
}

func (s *Store) ForgetUser(ctx context.Context, instances []string, userID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ? AND instance IN ?", userID, instances).Delete(&linkRow{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ? AND instance IN ?", userID, instances).Delete(&codeRow{}).Error
	})
}

func (s *Store) SetConversation(ctx context.Context, link cq.Link, conversation string) error {
	return s.db.WithContext(ctx).Model(&linkRow{}).
		Where("instance = ? AND sender = ? AND user_id = ?", link.Instance, link.Sender, link.UserID).
		Update("conversation", conversation).Error
}

func (s *Store) SetAsk(ctx context.Context, instance, sender string, ask []byte) error {
	return s.db.WithContext(ctx).Model(&linkRow{}).Where("instance = ? AND sender = ?", instance, sender).Update("ask", ask).Error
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
