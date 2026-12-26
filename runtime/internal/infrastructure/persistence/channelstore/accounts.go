package channelstore

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
)

// accountRow stays for a while once removed, without its secrets, so that every worker sees the removal.
type accountRow struct {
	Instance   string `gorm:"primaryKey;size:191"`
	Provider   string `gorm:"size:191;not null;index:idx_channel_accounts_changed,priority:1;uniqueIndex:idx_channel_accounts_key,priority:1,where:removed_at IS NULL"`
	AccountKey string `gorm:"size:191;not null;uniqueIndex:idx_channel_accounts_key,priority:2,where:removed_at IS NULL"`
	Owner      string `gorm:"size:191;not null;index"`
	Sealed     string `gorm:"type:text;not null"`
	Revision   string `gorm:"size:64;not null"`
	CreatedAt  time.Time
	UpdatedAt  time.Time `gorm:"index:idx_channel_accounts_changed,priority:2"`
	RemovedAt  *time.Time
}

func (accountRow) TableName() string { return "channel_accounts" }

func (a accountRow) account() cq.Account {
	return cq.Account{Instance: a.Instance, Owner: a.Owner, Key: a.AccountKey, Sealed: a.Sealed, Revision: a.Revision, Removed: a.RemovedAt != nil, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt}
}

var _ cq.Accounts = (*Store)(nil)

func (s *Store) SaveAccount(ctx context.Context, a cq.Account) error {
	now := time.Now().UTC()
	r := accountRow{Instance: a.Instance, Provider: cq.Provider(a.Instance), AccountKey: a.Key, Owner: a.Owner, Sealed: a.Sealed, Revision: a.Revision, CreatedAt: now, UpdatedAt: now}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "instance"}},
		DoUpdates: clause.AssignmentColumns([]string{"account_key", "owner", "sealed", "revision", "updated_at", "removed_at"}),
	}).Create(&r).Error
	if err == nil {
		return nil
	}
	var others int64
	if s.db.WithContext(ctx).Model(&accountRow{}).Where("provider = ? AND account_key = ? AND instance <> ? AND removed_at IS NULL", r.Provider, a.Key, a.Instance).Count(&others).Error == nil && others > 0 {
		return cq.ErrAccountTaken
	}
	return err
}

func (s *Store) RemoveAccount(ctx context.Context, instance string) (bool, error) {
	now := time.Now().UTC()
	removed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&accountRow{}).Where("instance = ? AND removed_at IS NULL", instance).
			Updates(map[string]any{"sealed": "", "removed_at": now, "updated_at": now})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		removed = true
		return errors.Join(
			tx.Model(&row{}).Where("instance = ? AND state IN ?", instance, []itemState{itemPending, itemLeased, itemHeld}).
				Updates(map[string]any{"state": itemFailed, "last_error": "the account was removed", "claim_token": "", "locked_until": nil, "ended_at": now, "updated_at": now}).Error,
			tx.Where("instance = ?", instance).Delete(&linkRow{}).Error,
			tx.Where("instance = ?", instance).Delete(&codeRow{}).Error,
			tx.Where("instance = ?", instance).Delete(&pluginState{}).Error,
		)
	})
	return removed && err == nil, err
}

func (s *Store) Account(ctx context.Context, instance string) (*cq.Account, error) {
	var rows []accountRow
	err := s.db.WithContext(ctx).Where("instance = ? AND removed_at IS NULL", instance).Limit(1).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	a := rows[0].account()
	return &a, nil
}

func (s *Store) AccountsAfter(ctx context.Context, provider string, since time.Time, after string, limit int) ([]cq.Account, error) {
	return accounts(s.db.WithContext(ctx).Where("provider = ? AND updated_at > ?", provider, since.UTC()), after, limit)
}

func (s *Store) Accounts(ctx context.Context, provider, owner, after string, limit int) ([]cq.Account, error) {
	q := s.db.WithContext(ctx).Where("provider = ? AND removed_at IS NULL", provider)
	if owner != "" {
		q = q.Where("owner = ?", owner)
	}
	return accounts(q, after, limit)
}

func accounts(q *gorm.DB, after string, limit int) ([]cq.Account, error) {
	var rows []accountRow
	if err := q.Where("instance > ?", after).Order("instance").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]cq.Account, len(rows))
	for i, r := range rows {
		out[i] = r.account()
	}
	return out, nil
}
