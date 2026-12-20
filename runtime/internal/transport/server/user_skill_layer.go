package server

import (
	"context"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/userskills"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

// userSkillLayer gives the agents the skills their user wrote, in the apps
// that allow them (dev.allow_user_skills).
type userSkillLayer struct{ d *Daemon }

func (l userSkillLayer) allowed(ctx context.Context, appID string) bool {
	allow, _ := l.d.appDevSkills(ctx, appID)
	return allow
}

func (l userSkillLayer) UserSkills(appID, userID string) []harness.SkillEntry {
	list := l.d.userSkills.Summaries(userID, appID)
	if len(list) == 0 || !l.allowed(context.Background(), appID) {
		return nil
	}
	out := make([]harness.SkillEntry, len(list))
	for i, sk := range list {
		out[i] = harness.SkillEntry{Command: "/" + sk.Name, Description: sk.Description, Updated: skillVersion(sk.UpdatedAt)}
	}
	return out
}

func (l userSkillLayer) Load(ctx context.Context, appID, userID, command string) (harness.SkillEntry, bool, error) {
	if !l.allowed(ctx, appID) {
		return harness.SkillEntry{}, false, nil
	}
	sk, found, err := l.d.userSkills.GetByName(ctx, userID, appID, command)
	if err != nil || !found {
		return harness.SkillEntry{}, false, err
	}
	return userSkillEntry(sk), true, nil
}

func userSkillEntry(sk userskills.Skill) harness.SkillEntry {
	return harness.SkillEntry{
		Command:     "/" + sk.Name,
		Description: sk.Description,
		Content:     sk.Instructions,
		Updated:     skillVersion(sk.UpdatedAt),
	}
}

// skillVersion is how the agent tells a skill changed since it loaded it.
func skillVersion(t time.Time) string { return t.UTC().Format(time.RFC3339) }
