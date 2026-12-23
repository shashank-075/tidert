package appmgr

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/tidert/tidert/runtime/internal/application/compiler/codegen"
	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func incompatibleFeatures(errs []diagnostic.Diagnostic) []string {
	var out []string
	for _, d := range errs {
		switch d.Code {
		case diagnostic.CodeUnknownModule, diagnostic.CodeUnknownTool:
			out = append(out, d.Message)
		}
	}
	return out
}

func (m *gormManager) Install(ctx context.Context, source, userJWT string) (*App, error) {
	return m.InstallWithOpts(ctx, source, userJWT, InstallOpts{})
}

func (m *gormManager) InstallWithOpts(ctx context.Context, source, userJWT string, opts InstallOpts) (*App, error) {
	opts, err := normalizeInstallOpts(opts)
	if err != nil {
		return nil, err
	}

	srcDir, fetchInfo, err := m.fetchSource(ctx, source, userJWT)
	if err != nil {
		return nil, err
	}
	defer fetchInfo.cleanup()

	yamlPath := filepath.Join(srcDir, "app.yaml")
	if _, err := os.Stat(yamlPath); err != nil {
		return nil, ErrSourceMissingYAML
	}
	result, err := m.cfg.Compiler.Compile(srcDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCompileFailed, err)
	}
	if !result.OK() {
		errs := result.Diagnostics.Errors()
		messages := make([]string, 0, len(errs))
		for _, d := range errs {
			messages = append(messages, fmt.Sprintf("[%s] %s", d.Code, d.Message))
		}
		preview := strings.Join(messages, "; ")
		if unsupported := incompatibleFeatures(errs); len(unsupported) > 0 {
			return nil, fmt.Errorf("%w (update the daemon): unsupported %s",
				ErrIncompatible, strings.Join(unsupported, ", "))
		}
		return nil, fmt.Errorf("%w: %d diagnostic(s): %s", ErrCompileFailed, len(errs), preview)
	}
	appID := result.Definition.App.AppID
	if err := validateAppID(appID); err != nil {
		return nil, err
	}

	if fetchInfo.kind == sourceLocal {
		want := filepath.Base(strings.TrimRight(srcDir, string(os.PathSeparator)))
		if want != appID {
			return nil, fmt.Errorf("%w: dir=%q yaml app_id=%q", ErrAppIDMismatch, want, appID)
		}
	}

	artifact, err := m.cfg.Compiler.Build(result)
	if err != nil {
		return nil, fmt.Errorf("appmgr: build artifact: %w", err)
	}
	artifactBytes, err := codegen.EncodeBytes(artifact)
	if err != nil {
		return nil, fmt.Errorf("appmgr: encode bytecode: %w", err)
	}

	lock := m.lockFor(appID)
	lock.Lock()
	defer lock.Unlock()

	if err := m.assertInstallAllowed(ctx, appID, source, opts); err != nil {
		return nil, err
	}

	dest := m.bundleDir(appID)
	// The agent's scratch (.tide-work/) is a LOCAL, persistent working folder
	// that must survive a reinstall - a republish (or an autosave
	// debug-deploy) rewrites `dest` from the client's file map, which never
	// carries the scratch, so without this the agent would lose its in-progress
	// preview source on every deploy. Stash it aside across the verbatim copy and
	// put it back. Best-effort: a failure here never blocks the install.
	restoreScratch := stashScratch(dest)
	if err := copyDirVerbatim(srcDir, dest); err != nil {
		return nil, fmt.Errorf("appmgr: copy source: %w", err)
	}
	restoreScratch()
	if err := writeVisibilityMarker(dest, opts.Visibility); err != nil {
		_ = os.RemoveAll(dest)
		return nil, fmt.Errorf("appmgr: write visibility marker: %w", err)
	}
	if err := writeRequiredSecretsMarker(dest, result.RequiredRefs); err != nil {
		_ = os.RemoveAll(dest)
		return nil, fmt.Errorf("appmgr: write required secrets: %w", err)
	}

	if err := writeFileAtomic(m.artifactPath(appID), artifactBytes, 0o644); err != nil {
		_ = os.RemoveAll(dest)
		return nil, fmt.Errorf("appmgr: write artifact: %w", err)
	}

	now := time.Now().UTC()
	owner := opts.OwnerUserID
	origin := opts.Origin
	teamID := opts.TeamID
	// Preserve existing owner/origin/team on production re-deploy when caller
	// didn't specify them (legacy Install path), so ?mine=1 stays useful and
	// an ordinary republish never silently drops an existing team share.
	// Clearing a share is only ever explicit, via POST .../share ({team_id: ""}).
	var existing models.App
	hadExisting := m.cfg.DB.WithContext(ctx).First(&existing, "app_id = ?", appID).Error == nil
	publisher := owner
	enabled := true
	if hadExisting {
		if owner == "" && existing.OwnerUserID != "" && opts.Visibility == VisibilityProduction {
			owner = existing.OwnerUserID
		}
		if origin == "" && existing.Origin != "" {
			origin = existing.Origin
		}
		if teamID == "" && existing.TeamID != "" {
			teamID = existing.TeamID
		}
		publisher = existing.PublisherUserID
		if publisher == "" {
			publisher = owner
		}
		enabled = existing.Enabled
	}

	byok := hadExisting && existing.BYOK
	byokUserSet := hadExisting && existing.BYOKUserSet
	if pinned, value := BYOKPinned(result.Definition); pinned {
		editable := BYOKEditable(result.Definition, !m.cfg.Cloud)
		switch {
		case !editable:
			byok = value
			byokUserSet = false
		case !byokUserSet:
			byok = value
		}
	} else if m.cfg.NoGateway && !byokUserSet && bringsOwnModel(result.Definition) {
		byok = true
	}

	row := models.App{
		AppID:           appID,
		Name:            firstNonEmpty(result.Definition.App.Name, appID),
		ShortName:       result.Definition.App.ShortName,
		Version:         result.Definition.App.Version,
		Description:     result.Definition.App.Description,
		I18n:            marshalAppI18n(result.Definition.App.I18n),
		Category:        string(result.Definition.App.Category),
		Author:          result.Definition.App.Author,
		Icon:            result.Definition.App.Icon,
		Color:           result.Definition.App.Color,
		Enabled:         enabled,
		Visibility:      opts.Visibility,
		Hidden:          result.Definition.App.Hidden,
		OwnerUserID:     owner,
		TeamID:          teamID,
		PublisherUserID: publisher,
		Origin:          origin,
		Source:          source,
		BYOK:            byok,
		BYOKUserSet:     byokUserSet,
		InstalledAt:     now,
		UpdatedAt:       now,
	}
	if hadExisting {
		row.InstalledAt = existing.InstalledAt
	}
	if err := m.cfg.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "app_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"name", "short_name", "version", "description", "i18n", "category", "author", "icon", "color",
			"enabled", "visibility", "hidden", "owner_user_id", "team_id", "publisher_user_id", "origin", "source", "byok", "byok_user_set", "updated_at",
		}),
	}).Create(&row).Error; err != nil {
		_ = os.RemoveAll(dest)
		return nil, fmt.Errorf("appmgr: upsert row: %w", err)
	}

	var fresh models.App
	if err := m.cfg.DB.WithContext(ctx).First(&fresh, "app_id = ?", appID).Error; err != nil {
		return nil, fmt.Errorf("appmgr: refetch row: %w", err)
	}

	ra := &RuntimeApp{
		Meta:       metaFromRow(&fresh),
		Definition: artifact.Definition,
		BundleDir:  dest,
	}
	m.swapSnapshot(appID, ra)

	m.cfg.Logger.Info("appmgr: app installed",
		slog.String("app_id", appID),
		slog.String("version", fresh.Version),
		slog.String("source_kind", fetchInfo.kind.String()),
		slog.String("install_dir", dest),
		slog.String("visibility", fresh.Visibility),
		slog.String("origin", fresh.Origin),
		slog.Bool("byok", fresh.BYOK),
	)
	meta := metaFromRow(&fresh)
	for _, d := range result.Diagnostics.Warnings() {
		meta.Warnings = append(meta.Warnings, fmt.Sprintf("[%s] %s", d.Code, d.Message))
	}
	return meta, nil
}

// assertInstallAllowed enforces debug/production collision rules without
// changing the zero-opts production Install path for new apps.
func (m *gormManager) assertInstallAllowed(ctx context.Context, appID, source string, opts InstallOpts) error {
	var existing models.App
	err := m.cfg.DB.WithContext(ctx).First(&existing, "app_id = ?", appID).Error
	if err == gorm.ErrRecordNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	if source != existing.Source && slices.Contains(m.cfg.Install, existing.Source) {
		return fmt.Errorf("%w: %q is declared by the host and cannot be overwritten", ErrAppForbidden, appID)
	}
	existVis := existing.Visibility
	if existVis == "" {
		existVis = VisibilityProduction
	}

	switch opts.Visibility {
	case VisibilityDebug:
		if existVis == VisibilityProduction {
			return fmt.Errorf("%w: %q is already production; refuse debug overwrite", ErrAppConflict, appID)
		}
		if existVis == VisibilityDebug && existing.OwnerUserID != "" && existing.OwnerUserID != opts.OwnerUserID {
			return fmt.Errorf("%w: %q debug install belongs to another user", ErrAppForbidden, appID)
		}
	case VisibilityProduction:
		if existVis == VisibilityDebug && existing.OwnerUserID != "" && opts.OwnerUserID != "" &&
			existing.OwnerUserID != opts.OwnerUserID {
			return fmt.Errorf("%w: %q debug install belongs to another user", ErrAppForbidden, appID)
		}
		if existVis == VisibilityProduction && existing.OwnerUserID != "" && opts.OwnerUserID != "" &&
			existing.OwnerUserID != opts.OwnerUserID &&
			(existing.PublisherUserID == "" || existing.PublisherUserID != opts.OwnerUserID) {
			return fmt.Errorf("%w: %q is already owned by another user", ErrAppForbidden, appID)
		}
	}
	return nil
}

func (m *gormManager) Promote(ctx context.Context, appID, userID string) (*App, error) {
	if appID == "" || userID == "" {
		return nil, fmt.Errorf("%w: app_id and user_id required", ErrBadSource)
	}
	lock := m.lockFor(appID)
	lock.Lock()
	defer lock.Unlock()

	var row models.App
	if err := m.cfg.DB.WithContext(ctx).First(&row, "app_id = ?", appID).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, ErrAppNotFound
		}
		return nil, err
	}
	vis := row.Visibility
	if vis == "" {
		vis = VisibilityProduction
	}
	if vis == VisibilityProduction {
		return metaFromRow(&row), nil // already live — idempotent
	}
	if vis != VisibilityDebug {
		return nil, fmt.Errorf("%w: cannot promote visibility %q", ErrBadSource, vis)
	}
	if row.OwnerUserID != userID {
		return nil, ErrAppForbidden
	}
	now := time.Now().UTC()
	if err := m.cfg.DB.WithContext(ctx).Model(&row).Updates(map[string]any{
		"visibility": VisibilityProduction,
		"updated_at": now,
	}).Error; err != nil {
		return nil, err
	}
	m.metaCache.Delete(row.AppID)
	if err := writeVisibilityMarker(m.bundleDir(appID), VisibilityProduction); err != nil {
		return nil, fmt.Errorf("appmgr: write visibility marker: %w", err)
	}
	if err := m.cfg.DB.WithContext(ctx).First(&row, "app_id = ?", appID).Error; err != nil {
		return nil, err
	}
	meta := metaFromRow(&row)
	// Refresh snapshot meta if loaded.
	if snap := m.readSnapshot(); snap != nil {
		if ra, ok := snap.apps[appID]; ok && ra != nil {
			ra.Meta = meta
		}
	}
	m.cfg.Logger.Info("appmgr: app promoted",
		slog.String("app_id", appID),
		slog.String("owner", userID),
	)
	return meta, nil
}

func (m *gormManager) Upgrade(ctx context.Context, appID, source, userJWT string) (*App, error) {
	var existing models.App
	if err := m.cfg.DB.WithContext(ctx).First(&existing, "app_id = ?", appID).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, ErrAppNotFound
		}
		return nil, err
	}
	if source == "" {
		source = existing.Source
	}
	if source == "" {
		return nil, fmt.Errorf("%w: app %q has no recorded source: install it again from its folder", ErrBadSource, appID)
	}
	out, err := m.Install(ctx, source, userJWT)
	if err != nil {
		return nil, err
	}
	if out.AppID != appID {
		return nil, fmt.Errorf("appmgr: upgrade target %q != source app_id %q", appID, out.AppID)
	}
	return out, nil
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
