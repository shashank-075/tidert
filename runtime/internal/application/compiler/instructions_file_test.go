package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const instrHead = `schema_version: 1
app:
  app_id: instr
  name: Instructions
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
`

func compileWithFiles(t *testing.T, appYAML string, files map[string]string) (*compileOut, []string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(appYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	var msgs []string
	for _, d := range res.Diagnostics.Errors() {
		msgs = append(msgs, d.Message)
	}
	out := &compileOut{}
	if res.Definition != nil && len(res.Definition.Agents) > 0 {
		out.firstAgentPrompt = res.Definition.Agents[0].SystemPrompt
	}
	for _, d := range res.Diagnostics.Warnings() {
		out.warnings = append(out.warnings, d.Message)
	}
	return out, msgs
}

type compileOut struct {
	firstAgentPrompt string
	warnings         []string
}

// The builder offers "load the agent's instructions from a bundle file"; the
// daemon read that field nowhere, so the agent shipped with no instructions at
// all and nothing said so.
func TestInstructionsFile_ReachesTheAgent(t *testing.T) {
	out, errs := compileWithFiles(t,
		instrHead+"    instructions:\n      file: instructions/main.md\n",
		map[string]string{"instructions/main.md": "You answer in French, briefly.\n"})
	if len(errs) > 0 {
		t.Fatalf("a real instructions file must compile: %v", errs)
	}
	if !strings.Contains(out.firstAgentPrompt, "You answer in French") {
		t.Fatalf("the file must become the agent's prompt, got %q", out.firstAgentPrompt)
	}
}

func TestInstructionsFile_RefusedWhenTheAppDoesNotCarryIt(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml  string
		files map[string]string
		want  string
	}{
		"file missing from the bundle": {
			instrHead + "    instructions:\n      file: instructions/absent.md\n",
			nil,
			"which the app does not carry",
		},
		"file present but empty": {
			instrHead + "    instructions:\n      file: instructions/empty.md\n",
			map[string]string{"instructions/empty.md": "   \n"},
			"which is empty",
		},
		"path climbing out of the app": {
			instrHead + "    instructions:\n      file: ../../etc/passwd\n",
			nil,
			"climbing out",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, errs := compileWithFiles(t, tc.yaml, tc.files)
			for _, m := range errs {
				if strings.Contains(m, tc.want) {
					return
				}
			}
			t.Fatalf("expected an error mentioning %q, got: %v", tc.want, errs)
		})
	}
}

func TestInstructionsFile_SaysWhichOneWinsWhenBothAreSet(t *testing.T) {
	out, errs := compileWithFiles(t,
		instrHead+"    system_prompt: inline\n    instructions:\n      file: instructions/main.md\n",
		map[string]string{"instructions/main.md": "from the file\n"})
	if len(errs) > 0 {
		t.Fatalf("both set is not a refusal: %v", errs)
	}
	if out.firstAgentPrompt != "from the file" {
		t.Fatalf("the file must win, got %q", out.firstAgentPrompt)
	}
	for _, w := range out.warnings {
		if strings.Contains(w, "the file wins") {
			return
		}
	}
	t.Fatalf("the author must be told which one is used, got: %v", out.warnings)
}

// A skill whose file is missing installs clean and fails the first time a user
// types the command, which is the worst place to find out.
func TestSkillFile_RefusedWhenTheAppDoesNotCarryIt(t *testing.T) {
	head := instrHead + "dev:\n  skills:\n"
	for name, tc := range map[string]struct {
		yaml  string
		files map[string]string
		want  string
	}{
		"file missing": {
			head + "    - command: /resume\n      path: skills/absent.md\n",
			nil,
			"does not carry",
		},
		"no path at all": {
			head + "    - command: /resume\n      description: sums up\n",
			nil,
			"has no file to read",
		},
		"path is a directory": {
			head + "    - command: /resume\n      path: skills\n",
			map[string]string{"skills/other.md": "x"},
			"does not carry",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, errs := compileWithFiles(t, tc.yaml, tc.files)
			for _, m := range errs {
				if strings.Contains(m, tc.want) {
					return
				}
			}
			t.Fatalf("expected an error mentioning %q, got: %v", tc.want, errs)
		})
	}
}

func TestSkillFile_RealSkillStillCompiles(t *testing.T) {
	_, errs := compileWithFiles(t,
		instrHead+"dev:\n  skills:\n    - command: /resume\n      description: sums up\n      path: skills/resume.md\n",
		map[string]string{"skills/resume.md": "# Resume\nSum up the conversation.\n"})
	if len(errs) > 0 {
		t.Fatalf("a skill that carries its file must compile: %v", errs)
	}
}

// agents[].skills is read nowhere: skills come from dev.skills and are handed
// to an agent through capabilities.
func TestAgentSkillsField_IsFlaggedAsDoingNothing(t *testing.T) {
	out, errs := compileWithFiles(t, instrHead+"    skills: skills/\n", nil)
	if len(errs) > 0 {
		t.Fatalf("this is not a refusal: %v", errs)
	}
	for _, w := range out.warnings {
		if strings.Contains(w, "nothing reads this field") {
			return
		}
	}
	t.Fatalf("the author must be told the field does nothing, got: %v", out.warnings)
}

// A template that seeds from a folder the app does not carry leaves the user
// with an empty workspace and no explanation: the runtime returns in silence.
func TestTemplateAndDocsFiles_RefusedWhenTheAppDoesNotCarryThem(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml  string
		files map[string]string
		want  string
	}{
		"seed folder missing": {
			instrHead + "templates:\n  - id: t\n    name: T\n    seed_dir: seeds/absent\n",
			nil,
			"would leave an empty workspace",
		},
		"seed folder is a file": {
			instrHead + "templates:\n  - id: t\n    name: T\n    seed_dir: seeds/one.md\n",
			map[string]string{"seeds/one.md": "x"},
			"would leave an empty workspace",
		},
		"documentation page missing": {
			instrHead + "docs:\n  pages:\n    - id: p\n      title: P\n      path: docs/absent.md\n",
			nil,
			"answers that the file is missing",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, errs := compileWithFiles(t, tc.yaml, tc.files)
			for _, m := range errs {
				if strings.Contains(m, tc.want) {
					return
				}
			}
			t.Fatalf("expected an error mentioning %q, got: %v", tc.want, errs)
		})
	}
}

func TestTemplateAndDocsFiles_RealOnesStillCompile(t *testing.T) {
	_, errs := compileWithFiles(t,
		instrHead+
			"templates:\n  - id: t\n    name: T\n    seed_dir: seeds/app\n"+
			"docs:\n  pages:\n    - id: p\n      title: P\n      path: docs/guide.md\n",
		map[string]string{
			"seeds/app/main.py": "print('hi')\n",
			"docs/guide.md":     "# Guide\n",
		})
	if len(errs) > 0 {
		t.Fatalf("an app that carries its files must compile: %v", errs)
	}
}
