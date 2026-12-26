package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

// endUserProfile: what an app's code may know of the person it runs for, when
// they signed in to one of the creator's published apps. Nil for anyone else.
func (d *Daemon) endUserProfile(ctx context.Context, userID string) map[string]any {
	id, ok := strings.CutPrefix(userID, "eu_")
	if !ok || d.gdb == nil {
		return nil
	}
	u, err := publicapi.New(d.gdb).EndUserRecord(ctx, id)
	if err != nil {
		return nil
	}
	p := map[string]any{"claims": publicapi.ClaimsOf(u)}
	for k, v := range map[string]string{"email": u.Email, "name": u.Name, "picture": u.Picture, "provider": u.Provider} {
		if v != "" {
			p[k] = v
		}
	}
	if u.Kind == publicapi.UserGuest {
		p["guest"] = true
	}
	// The creator's own id for a user its server names: what the app's code
	// uses to look the person up in the creator's systems.
	if u.BilledTo != "" {
		p["visitor_of"] = visitorOf(ctx, publicapi.New(d.gdb), u)
	}
	if u.Kind == publicapi.UserToken {
		p["external_id"] = u.ExternalID
	}
	// Only a sign-in TideRT ran proves the address; the creator's server may
	// name any e-mail when it mints a token.
	if u.Email != "" {
		p["email_verified"] = u.Kind == publicapi.UserManaged
	}
	if plans, err := publicapi.New(d.gdb).PlansOf(ctx, u.ProjectID); err == nil {
		if plan, ok := publicapi.EffectivePlan(plans, u, time.Now()); ok {
			p["plan"] = plan.Key
			p["features"] = plan.Features
		}
	}
	return p
}

var errNotAppAccount = errors.New("not an account of this app")

// appUserOf: what the code of appID may act on — only an account of a project
// of the app's own creator that exposes this app.
func (d *Daemon) appUserOf(ctx context.Context, appID, userID string) (*models.PublicProject, *models.PublicEndUser, error) {
	id, ok := strings.CutPrefix(strings.TrimSpace(userID), "eu_")
	if !ok || id == "" || d.gdb == nil || d.appMgr == nil {
		return nil, nil, errNotAppAccount
	}
	app, err := d.appMgr.Get(ctx, appID)
	if err != nil || app == nil || app.Meta == nil || app.Meta.OwnerUserID == "" {
		return nil, nil, errNotAppAccount
	}
	var u models.PublicEndUser
	if err := d.gdb.WithContext(ctx).First(&u, "id = ?", id).Error; err != nil {
		return nil, nil, errNotAppAccount
	}
	var p models.PublicProject
	if err := d.gdb.WithContext(ctx).First(&p, "id = ?", u.ProjectID).Error; err != nil {
		return nil, nil, errNotAppAccount
	}
	if p.OwnerScope != "user:"+app.Meta.OwnerUserID || !publicapi.Exposes(&p, appID) {
		return nil, nil, errNotAppAccount
	}
	return &p, &u, nil
}

// setAppUserClaims sets the labels of an account, for the code of appID.
func (d *Daemon) setAppUserClaims(ctx context.Context, appID, userID string, claims map[string]any) error {
	p, u, err := d.appUserOf(ctx, appID, userID)
	if err != nil {
		return err
	}
	err = publicapi.New(d.gdb).SetClaims(ctx, p.ID, u.ID, claims)
	if errors.Is(err, publicapi.ErrClaimsLarge) {
		return errors.New("claims are limited to 1000 bytes of JSON")
	}
	return err
}

// appBySlug finds the app whose Cloudflare resources carry this slug.
