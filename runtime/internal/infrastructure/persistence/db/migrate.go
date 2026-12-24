package db

import (
	"fmt"
	"log/slog"
	"strings"

	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func AutoMigrate(gdb *gorm.DB) error {
	if err := reconcileLegacyCredentials(gdb); err != nil {
		return fmt.Errorf("db: reconcile legacy credentials: %w", err)
	}
	if err := dropDriftedUserTable(gdb, &models.UserSkill{}, "user_skills", "idx_uskill_user_app_name"); err != nil {
		return fmt.Errorf("db: reconcile user_skills: %w", err)
	}
	if err := dropDriftedUserTable(gdb, &models.UserSnippet{}, "user_snippets", "idx_usnip_user_app"); err != nil {
		return fmt.Errorf("db: reconcile user_snippets: %w", err)
	}
	hadLegacyPublicColumn := gdb.Migrator().HasColumn(&models.App{}, "legacy_public")
	if err := gdb.AutoMigrate(
		&models.App{},
		&models.AppInstall{},
		&models.Credential{},
		&models.UserCredential{},
		&models.UserModuleConfig{},
		&models.UserAppSecret{},
		&models.UserAppModelDefault{},
		&models.OAuthState{},
		&models.OAuthClient{},
		&models.AuditLog{},
		&models.ModuleState{},
		&models.UserSkill{},
		&models.UserSnippet{},
		&models.ManagedMCPServer{},
		&models.Team{},
		&models.TeamMember{},
		&models.KnowledgeBase{},
		&models.KBGrant{},
		&models.KBDocument{},
		&models.AgentIdentity{},
		&models.AgentDirective{},
		&models.CompanyProfile{},
		&models.UserPreference{},
		&models.SessionIdentity{},
		&models.MessageQuote{},
		&models.AgentMsgCorrelation{},
		&models.ChannelMemberSession{},
		&models.BudgetSession{},
		&models.WhatsAppLine{},
		&models.WhatsAppThread{},
		&models.WhatsAppSeen{},
		&models.WhatsAppInbox{},
		&models.TelegramLine{},
		&models.TelegramThread{},
		&models.Customer{},
		&models.MetaPage{},
		&models.MetaThread{},
		&models.OutboundMailDay{},
		&models.OutboundActionDay{},
		&models.MessageFeedback{},
		&models.MessagePin{},
		&models.MessageReaction{},
		&models.PublicProject{},
		&models.PublicProjectKey{},
		&models.PublicEndUser{},
		&models.PublicSignInCode{},
		&models.PublicUploadGrant{},
		&models.PublicEndUserSession{},
		&models.PublicPlan{},
		&models.PublicUsage{},
	); err != nil {
		return fmt.Errorf("db: auto-migrate: %w", err)
	}
	if err := backfillLegacyPublicApps(gdb, hadLegacyPublicColumn); err != nil {
		return fmt.Errorf("db: backfill legacy_public: %w", err)
	}
	return nil
}

// backfillLegacyPublicApps grandfathers every production app that existed
// before per-owner visibility shipped, so it stays visible to everyone it
// already was instead of suddenly becoming private to its OwnerUserID. Runs
// exactly once, the first time the legacy_public column is created - every
// app published after that point defaults to legacy_public=false (private).
func backfillLegacyPublicApps(gdb *gorm.DB, hadColumnBefore bool) error {
	if hadColumnBefore {
		return nil
	}
	res := gdb.Exec(
		"UPDATE apps SET legacy_public = ? WHERE owner_user_id != '' AND (visibility = '' OR visibility = ?)",
		true, "production",
	)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		slog.Warn("db: grandfathered pre-existing production apps as legacy_public",
			slog.Int64("rows", res.RowsAffected))
	}
	return nil
}

func reconcileLegacyCredentials(gdb *gorm.DB) error {
	m := gdb.Migrator()
	if !m.HasTable(&models.Credential{}) {
		return nil
	}
	cols, err := m.ColumnTypes(&models.Credential{})
	if err != nil {
		return err
	}
	have := make(map[string]bool, len(cols))
	for _, c := range cols {
		have[strings.ToLower(c.Name())] = true
	}
	if !have["provider_name"] || have["fields"] {
		return nil
	}

	const legacy = "credentials_legacy_py"
	if m.HasTable(legacy) {
		slog.Warn("db: dropping stray legacy credentials table (already preserved)",
			slog.String("preserved_as", legacy))
		return gdb.Exec("DROP TABLE credentials").Error
	}
	slog.Warn("db: legacy Python credentials table detected — renaming aside so the Go schema can be created (data preserved)",
		slog.String("renamed_to", legacy))
	return gdb.Exec("ALTER TABLE credentials RENAME TO " + legacy).Error
}

func dropDriftedUserTable(gdb *gorm.DB, model any, table, idxName string) error {
	m := gdb.Migrator()
	if !m.HasTable(model) {
		return nil
	}
	cols, err := m.ColumnTypes(model)
	if err != nil {
		return err
	}
	userIDNotNull := false
	for _, c := range cols {
		if strings.EqualFold(c.Name(), "user_id") {
			if n, ok := c.Nullable(); ok && !n {
				userIDNotNull = true
			}
		}
	}
	if userIDNotNull && m.HasIndex(model, idxName) {
		return nil
	}
	slog.Warn("db: "+table+" schema drift (GORM can't migrate it) — dropping for a fresh recreate",
		slog.Bool("user_id_not_null", userIDNotNull), slog.Bool("has_index", m.HasIndex(model, idxName)))
	return gdb.Exec("DROP TABLE IF EXISTS " + table).Error
}
