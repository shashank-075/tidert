package wiring_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/injection"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

func skillsApp() *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "skilled", Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{AppID: "skilled", Name: "Skilled", Version: "1.0"},
			Agents: []schema.Agent{{
				ID:           "main",
				Role:         "assistant",
				Brain:        schema.Brain{Provider: "openai", Model: "gpt-4o-mini"},
				SystemPrompt: "Be concise.",
			}},
			Tools: &schema.ToolsBlock{
				Capabilities: &schema.CapabilitiesConfig{
					DefaultPolicy: schema.CapAuto,
					MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
				},
			},
			Dev: &schema.DevBlock{
				Skills: []schema.SkillEntry{
					{Command: "/docx", Description: "Create and edit Word documents.", Path: "skills/docx/SKILL.md"},
					{Command: "/pdf", Description: "Read and produce PDF files.", Path: "skills/pdf/SKILL.md"},
				},
			},
		},
	}
}

func TestBuildFor_SystemPromptListsBundledSkills(t *testing.T) {
	b := wiring.New(&staticActions{})
	app := skillsApp()

	res, err := b.BuildFor(context.Background(), runtime.ContextRequest{
		App:        app,
		Agent:      &app.Definition.Agents[0],
		AppName:    "Skilled",
		AppVersion: "1.0",
	})
	if err != nil {
		t.Fatalf("BuildFor: %v", err)
	}

	if !strings.Contains(res.SystemPrompt, "Available skills (invoke via use_skill)") {
		t.Fatalf("skills catalogue missing from the system prompt:\n%s", res.SystemPrompt)
	}
	for _, want := range []string{
		"/docx", "Create and edit Word documents.",
		"/pdf", "Read and produce PDF files.",
	} {
		if !strings.Contains(res.SystemPrompt, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
}

func TestBuildFor_SkillBodyNeverInSystemPrompt(t *testing.T) {
	b := wiring.New(&staticActions{})
	app := skillsApp()
	app.Definition.Dev.Skills[0].Path = "skills/docx/SECRET_BODY_MARKER.md"

	res, err := b.BuildFor(context.Background(), runtime.ContextRequest{
		App:        app,
		Agent:      &app.Definition.Agents[0],
		AppName:    "Skilled",
		AppVersion: "1.0",
	})
	if err != nil {
		t.Fatalf("BuildFor: %v", err)
	}
	if strings.Contains(res.SystemPrompt, "SECRET_BODY_MARKER") {
		t.Error("skill path/body leaked into the system prompt — the catalogue must be name+description only")
	}
}

func TestBuildFor_NoSkillsNoCatalogue(t *testing.T) {
	b := wiring.New(&staticActions{})
	app := skillsApp()
	app.Definition.Dev = nil

	res, err := b.BuildFor(context.Background(), runtime.ContextRequest{
		App:        app,
		Agent:      &app.Definition.Agents[0],
		AppName:    "Skilled",
		AppVersion: "1.0",
	})
	if err != nil {
		t.Fatalf("BuildFor: %v", err)
	}
	if strings.Contains(res.SystemPrompt, "Available skills") {
		t.Error("catalogue header rendered for an app that declares no skills")
	}
}

func TestBuildFor_FocusSkillsBringTheirBodyForThatTurnOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "skills", "pdf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "pdf", "SKILL.md"), []byte("PDF_RULES_BODY: always cite the page."), 0o644); err != nil {
		t.Fatal(err)
	}
	b := wiring.New(&staticActions{})
	app := skillsApp()
	app.BundleDir = dir
	build := func(focus injection.FocusRequest) runtime.ContextResult {
		res, err := b.BuildFor(context.Background(), runtime.ContextRequest{App: app, Agent: &app.Definition.Agents[0], AppName: "Skilled", AppVersion: "1.0", Focus: focus})
		if err != nil {
			t.Fatalf("BuildFor: %v", err)
		}
		return res
	}

	with := build(injection.FocusRequest{Skills: []string{"/pdf", "missing"}})
	if !strings.Contains(with.SystemPrompt, "PDF_RULES_BODY: always cite the page.") {
		t.Fatalf("the skill the turn names is not in its system prompt:\n%s", with.SystemPrompt)
	}
	if !slices.Contains(with.UnknownFocus, "skill:missing") {
		t.Errorf("a skill the app does not declare is not reported: %v", with.UnknownFocus)
	}
	if without := build(injection.FocusRequest{}); strings.Contains(without.SystemPrompt, "PDF_RULES_BODY") {
		t.Error("a skill named by an earlier turn leaked into a turn that does not name it")
	}
}

type ownSkills map[string][]harness.SkillEntry

func (o ownSkills) UserSkills(appID, userID string) []harness.SkillEntry {
	return o[appID+"/"+userID]
}

func TestBuildFor_TheAgentKnowsItsUsersSkills(t *testing.T) {
	own := ownSkills{"skilled/ada": {
		{Command: "/docx", Description: "How Ada wants her documents.", Updated: "2026-01-02T03:04:05Z"},
		{Command: "/titles", Description: "When naming an event.", Updated: "2026-01-02T03:04:05Z"},
	}}
	b := wiring.New(&staticActions{}).WithUserSkills(own)
	app := skillsApp()
	promptOf := func(user string, useSkill bool) string {
		t.Helper()
		res, err := b.BuildFor(context.Background(), runtime.ContextRequest{App: app, Agent: &app.Definition.Agents[0], AppName: "Skilled", AppVersion: "1.0", UserID: user, UseSkillEnabled: useSkill})
		if err != nil {
			t.Fatal(err)
		}
		return res.SystemPrompt
	}

	ada := promptOf("ada", true)
	for _, want := range []string{"/titles: When naming an event. (updated 2026-01-02T03:04:05Z)", "How Ada wants her documents.", "Read and produce PDF files."} {
		if !strings.Contains(ada, want) {
			t.Errorf("ada's agent does not know %q", want)
		}
	}
	if strings.Contains(ada, "Create and edit Word documents.") {
		t.Error("the app's /docx is still offered beside the user's own /docx")
	}

	bob := promptOf("bob", true)
	if strings.Contains(bob, "THE USER'S OWN SKILLS") || strings.Contains(bob, "/titles") {
		t.Error("bob's agent knows ada's skills")
	}
	if strings.Contains(promptOf("ada", false), "/titles") {
		t.Error("skills are announced to an agent that cannot load them")
	}

	own["skilled/ada"] = []harness.SkillEntry{{Command: "/titles", Description: "Changed."}}
	if after := promptOf("ada", true); !strings.Contains(after, "/titles: Changed.") || !strings.Contains(after, "Create and edit Word documents.") {
		t.Error("a change of the user's skills is not seen on the next turn")
	}
	if before, _, ok := strings.Cut(promptOf("ada", true), "# THE USER'S OWN SKILLS"); !ok || !strings.HasPrefix(bob, strings.TrimSpace(before)) {
		t.Error("the part shared by every user must come first, so the provider's cache serves them all")
	}
}
