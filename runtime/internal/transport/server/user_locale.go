package server

import (
	"context"
	"sync"
	"time"

	"gorm.io/gorm/clause"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

var (
	onUserLocale     func(userID, loc string)
	lookupUserLocale func(userID string) string
	userLocaleCache  sync.Map
)

type cachedLocale struct {
	locale  string
	checked time.Time
}

func (d *Daemon) rememberUserLocale(userID, loc string) {
	if userID == "" || !validLocaleTag(loc) {
		return
	}
	userLocaleCache.Store(userID, cachedLocale{locale: loc, checked: time.Now()})
	if d.gdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	row := models.UserPreference{UserID: userID, Locale: loc, UpdatedAt: time.Now().UTC()}
	_ = d.gdb.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"locale", "updated_at"}),
	}).Create(&row).Error
}

func (d *Daemon) clearUserLocale(ctx context.Context, userID string) {
	if userID == "" {
		return
	}
	userLocaleCache.Store(userID, cachedLocale{locale: "", checked: time.Now()})
	if d.gdb != nil {
		_ = d.gdb.WithContext(ctx).Table("user_preferences").Where("user_id = ?", userID).Update("locale", "").Error
	}
}

func (d *Daemon) storedUserLocale(userID string) string {
	if userID == "" {
		return ""
	}
	if v, ok := userLocaleCache.Load(userID); ok {
		c := v.(cachedLocale)
		if c.locale != "" || time.Since(c.checked) < userTZMissTTL {
			return c.locale
		}
	}
	if d.gdb == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var row models.UserPreference
	if err := d.gdb.WithContext(ctx).Where("user_id = ?", userID).Limit(1).Find(&row).Error; err != nil {
		userLocaleCache.Store(userID, cachedLocale{checked: time.Now()})
		return ""
	}
	userLocaleCache.Store(userID, cachedLocale{locale: row.Locale, checked: time.Now()})
	return row.Locale
}
