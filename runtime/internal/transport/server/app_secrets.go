package server

import (
	"context"
	"os"
)

type daemonAppSecrets struct {
	store *secretStore
	owner func(appID string) string
}

func (d daemonAppSecrets) Get(appID, key string) (string, bool) {
	if d.store != nil {
		if v, ok := d.store.getAny(appID, key); ok && v != "" && v != secretSentinel {
			return v, true
		}
	}
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v, true
	}
	return "", false
}

// GetForUser resolves the user's own secret, then the one the app's owner set
// for the app, then the process env. It never reads another user's credential:
// the owner's value is the app's own key, set by whoever installed it.
func (d daemonAppSecrets) GetForUser(userID, appID, key string) (string, bool) {
	if d.store != nil && userID != "" {
		if v, ok := d.store.get(userID, appID, key); ok && v != "" && v != secretSentinel {
			return v, true
		}
	}
	if d.store != nil && d.owner != nil {
		if owner := d.owner(appID); owner != "" && owner != userID {
			if v, ok := d.store.get(owner, appID, key); ok && v != "" && v != secretSentinel {
				return v, true
			}
		}
	}
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v, true
	}
	return "", false
}

func (d *Daemon) appOwner(appID string) string {
	if d.appMgr == nil {
		return ""
	}
	ra, err := d.appMgr.Get(context.Background(), appID)
	if err != nil || ra == nil || ra.Meta == nil {
		return ""
	}
	return ra.Meta.OwnerUserID
}
