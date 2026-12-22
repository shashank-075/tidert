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
	Ask          []byte
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (linkRow) TableName() string { return "channel_links" }

func (l linkRow) link() *cq.Link {
	return &cq.Link{Instance: l.Instance, Sender: l.Sender, UserID: l.UserID, Conversation: l.Conversation, Ask: l.Ask}
}

type codeRow struct {
	Instance  string    `gorm:"primaryKey;size:191"`
	Hash      string    `gorm:"primaryKey;size:64"`
	UserID    string    `gorm:"size:191;not null"`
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
		DoUpdates: clause.AssignmentColumns([]string{"user_id", "conversation", "ask", "updated_at"}),
	}).Create(&linkRow{Instance: link.Instance, Sender: link.Sender, UserID: link.UserID, Conversation: link.Conversation, Ask: link.Ask}).Error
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

func (s *Store) ListLinks(ctx context.Context, instance, after string, limit int) ([]cq.Link, error) {
	var rows []linkRow
	if err := s.db.WithContext(ctx).Where("instance = ? AND sender > ?", instance, after).Order("sender").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]cq.Link, len(rows))
	for i, r := range rows {
		out[i] = *r.link()
	}
	return out, nil
}

func (s *Store) SaveCode(ctx context.Context, instance, codeHash, userID string, expires time.Time) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("expires_at < ?", time.Now().UTC()).Delete(&codeRow{}).Error; err != nil {
			return err
		}
		return tx.Create(&codeRow{Instance: instance, Hash: codeHash, UserID: userID, ExpiresAt: expires.UTC()}).Error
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
		link = &cq.Link{Instance: instance, Sender: sender, UserID: used[0].UserID}
		return saveLink(tx, *link)
	})
	if err != nil {
		return nil, err
	}
	return link, nil
}
