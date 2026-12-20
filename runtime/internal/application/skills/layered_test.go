package skills_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/skills"
)

type userLayer struct {
	own   []harness.SkillEntry
	entry harness.SkillEntry
	found bool
	err   error
	calls int
}

func (u *userLayer) Load(_ context.Context, _, _, _ string) (harness.SkillEntry, bool, error) {
	u.calls++
	return u.entry, u.found, u.err
}

func (u *userLayer) UserSkills(_, _ string) []harness.SkillEntry { return u.own }

func bundleWith(t *testing.T) *skills.BundleLoader {
	t.Helper()
	app := &appmgr.RuntimeApp{
		BundleDir: t.TempDir(),
		Definition: &schema.AppDefinition{
			Dev: &schema.DevBlock{Skills: []schema.SkillEntry{
				{Command: "/commit", Description: "app commit", Path: "commit.md"},
			}},
		},
	}
	if err := os.WriteFile(filepath.Join(app.BundleDir, "commit.md"), []byte("APP COMMIT BODY"), 0o644); err != nil {
		t.Fatal(err)
	}
	return skills.New(&fakeApps{apps: map[string]*appmgr.RuntimeApp{"app1": app}})
}

func TestLayered_UserWinsOverApp(t *testing.T) {
	user := &userLayer{entry: harness.SkillEntry{Command: "/commit", Content: "USER COMMIT"}, found: true}
	l := skills.NewLayered(user, bundleWith(t))

	got, err := l.Load(context.Background(), "app1", "user-A", "/commit")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Content != "USER COMMIT" {
		t.Fatalf("expected user skill to win, got %q", got.Content)
	}
}

func TestLayered_FallsThroughToApp(t *testing.T) {
	user := &userLayer{found: false}
	l := skills.NewLayered(user, bundleWith(t))

	got, err := l.Load(context.Background(), "app1", "user-A", "/commit")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Content != "APP COMMIT BODY" {
		t.Fatalf("expected app skill fallback, got %q", got.Content)
	}
	if user.calls != 1 {
		t.Fatalf("user layer should have been consulted once, got %d", user.calls)
	}
}

func TestLayered_AUserSkillThatCannotBeReadIsAnError(t *testing.T) {
	user := &userLayer{err: errors.New("db down")}
	l := skills.NewLayered(user, bundleWith(t))

	got, err := l.Load(context.Background(), "app1", "user-A", "/commit")
	if err == nil || !strings.Contains(err.Error(), "try again") || got.Content != "" {
		t.Fatalf("the agent must not get the app's skill in place of the user's: content=%q err=%v", got.Content, err)
	}
}

func TestLayered_AnUnknownNameIsAnsweredWithWhatExists(t *testing.T) {
	user := &userLayer{own: []harness.SkillEntry{{Command: "/titles"}}}
	l := skills.NewLayered(user, bundleWith(t))

	_, err := l.Load(context.Background(), "app1", "user-A", "/title")
	if err == nil || !strings.Contains(err.Error(), "/commit") || !strings.Contains(err.Error(), "/titles") {
		t.Fatalf("the error names the app's skills and the user's: %v", err)
	}
}

func TestLayered_AnonymousSkipsUserLayer(t *testing.T) {
	user := &userLayer{entry: harness.SkillEntry{Content: "USER"}, found: true}
	l := skills.NewLayered(user, bundleWith(t))

	got, _ := l.Load(context.Background(), "app1", "", "/commit")
	if got.Content != "APP COMMIT BODY" {
		t.Fatalf("anonymous should hit app skills, got %q", got.Content)
	}
	if user.calls != 0 {
		t.Fatalf("user layer must not be consulted for empty userID, got %d", user.calls)
	}
}
