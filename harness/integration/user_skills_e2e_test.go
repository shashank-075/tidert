package integration_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const skillsBlock = `
dev:
  allow_user_skills: true
  skills:
    - { command: /late-fees, description: "How late fees are worked out.", path: skills/late-fees.md }
`

// A user's skill is announced on every message, without its text. The agent
// loads the text itself, and sees that the skill changed since.
func TestUserSkills_TheAgentKnowsThemAndLoadsThemItself(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a daemon")
	}
	library, model := startLibrary(t), startScriptedModel(t)
	home := t.TempDir()
	files := map[string]string{
		"app.yaml":            fmt.Sprintf(libraryApp, model.url, library.url) + skillsBlock,
		"skills/late-fees.md": "LATE-FEES-TEXT",
	}
	x := startDesk(t, home, model, files)
	seen := func() string {
		t.Helper()
		raw, err := json.Marshal(model.last(t)["messages"])
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	skills := "/api/apps/library-desk/skills"
	saved := x.send("POST", skills, map[string]any{"name": "loan-titles", "description": "When writing the title of a loan.", "instructions": "FIRST-TEXT"})
	id := saved["skill"].(map[string]any)["id"].(string)

	tools := x.turn(map[string]any{"content": "put Dune in the calendar"})
	if got := seen(); !strings.Contains(got, "/loan-titles: When writing the title of a loan.") || !strings.Contains(got, "/late-fees: How late fees are worked out.") {
		t.Fatal("the agent does not know the skills it can load")
	} else if strings.Contains(got, "FIRST-TEXT") || strings.Contains(got, "LATE-FEES-TEXT") {
		t.Fatal("the text of a skill was sent before the agent asked for it")
	}
	if !slices.Contains(tools, "context_builder__use_skill") {
		t.Fatalf("the agent has no tool to load a skill: %v", tools)
	}

	model.play("context_builder__use_skill", map[string]any{"command": "/loan-titles"})
	x.turn(map[string]any{"content": "and Emma too"})
	if !strings.Contains(seen(), "FIRST-TEXT") {
		t.Fatal("the agent loaded the skill and did not get its text")
	}

	x.send("PATCH", skills+"/"+id, map[string]any{"description": "When writing any title.", "instructions": "SECOND-TEXT"})
	model.play("context_builder__use_skill", map[string]any{"command": "loan-titles"})
	x.turn(map[string]any{"content": "one more"})
	if got := seen(); !strings.Contains(got, "/loan-titles: When writing any title.") || !strings.Contains(got, "SECOND-TEXT") {
		t.Fatal("a skill changed during the conversation is not followed")
	}

	x.open("bob")
	x.turn(map[string]any{"content": "hello"})
	if strings.Contains(seen(), "loan-titles") {
		t.Fatal("bob's agent knows ada's skill")
	}
	model.play("context_builder__use_skill", map[string]any{"command": "/loan-titles"})
	x.turn(map[string]any{"content": "load it"})
	if got := seen(); strings.Contains(got, "SECOND-TEXT") || !strings.Contains(got, "is not a skill use_skill can load") {
		t.Fatal("bob's agent loaded ada's skill")
	}

	x.stop()
	x = startDesk(t, home, model, files)
	x.turn(map[string]any{"content": "after a restart"})
	if !strings.Contains(seen(), "/loan-titles: When writing any title.") {
		t.Fatal("the skills are forgotten when the runtime restarts")
	}
	x.send("DELETE", skills+"/"+id, nil)
	x.turn(map[string]any{"content": "and now"})
	if strings.Contains(seen(), "/loan-titles: ") {
		t.Fatal("a deleted skill is still announced")
	}
}
