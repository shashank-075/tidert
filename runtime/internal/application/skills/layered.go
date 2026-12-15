package skills

import (
	"context"
	"fmt"
	"strings"

	"github.com/tidert/tidert/runtime/pkg/harness"
)

// UserLoader is the skills the users wrote themselves.
type UserLoader interface {
	// Load returns found=false for a name the user does not have.
	Load(ctx context.Context, appID, userID, command string) (entry harness.SkillEntry, found bool, err error)
	harness.UserSkills
}

// LayeredLoader finds a skill among the user's own, then among the app's.
type LayeredLoader struct {
	User UserLoader
	App  *BundleLoader
}

func NewLayered(user UserLoader, app *BundleLoader) *LayeredLoader {
	return &LayeredLoader{User: user, App: app}
}

func (l *LayeredLoader) Load(ctx context.Context, appID, userID, command string) (harness.SkillEntry, error) {
	if l.User == nil || userID == "" {
		return l.App.Load(ctx, appID, userID, command)
	}
	entry, found, err := l.User.Load(ctx, appID, userID, command)
	if err != nil {
		return harness.SkillEntry{}, fmt.Errorf("skills: %q could not be read, try again: %w", command, err)
	}
	if found {
		return entry, nil
	}
	entry, err = l.App.Load(ctx, appID, userID, command)
	if err == nil {
		return entry, nil
	}
	var own []string
	for _, sk := range l.User.UserSkills(appID, userID) {
		own = append(own, sk.Command)
	}
	if len(own) > 0 {
		err = fmt.Errorf("%w. The user's own skills: %s", err, strings.Join(own, ", "))
	}
	return harness.SkillEntry{}, err
}

var _ harness.SkillLoader = (*LayeredLoader)(nil)
