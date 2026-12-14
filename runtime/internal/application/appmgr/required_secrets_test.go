package appmgr_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
)

func TestRequiredSecrets_RealConfigRefCollected(t *testing.T) {
	m, root, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "webhook-app")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `schema_version: 1
app:
  app_id: webhook-app
  name: Webhook App
  version: "0.1.0"
  description: A test app.
  category: coding
  author: tester@example.com
runtime:
  mode: background
  entry_agent: main
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-test"
    system_prompt: "hi"
tools:
  modules:
    channels:
      config:
        default_agent: main
        providers:
          alert_webhook:
            adapter: webhook
            enabled: true
            activation: { agent: main, message: "hi", session: per_event, reply: none }
            config: { inbound_path: /hooks/alerts, auth: bearer, token: "{{secret.ALERT_WEBHOOK_TOKEN}}" }
`
	if err := os.WriteFile(filepath.Join(src, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatalf("install: %v", err)
	}
	got, err := appmgr.ReadRequiredSecrets(filepath.Join(root, "webhook-app"))
	if err != nil {
		t.Fatalf("read required secrets: %v", err)
	}
	if len(got) != 1 || got[0].Kind != "secret" || got[0].Name != "ALERT_WEBHOOK_TOKEN" {
		t.Fatalf("ReadRequiredSecrets() = %+v", got)
	}
}

func TestRequiredSecrets_ApiKeyFieldFlaggedLLM(t *testing.T) {
	m, root, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "byok-app")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `schema_version: 1
app:
  app_id: byok-app
  name: Byok App
  version: "0.1.0"
  description: A test app.
  category: coding
  author: tester@example.com
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "{{secret.MY_MODEL_KEY}}"
    system_prompt: "hi"
`
	if err := os.WriteFile(filepath.Join(src, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatalf("install: %v", err)
	}
	got, err := appmgr.ReadRequiredSecrets(filepath.Join(root, "byok-app"))
	if err != nil {
		t.Fatalf("read required secrets: %v", err)
	}
	if len(got) != 1 || !got[0].LLM {
		t.Fatalf("ReadRequiredSecrets() = %+v, want one LLM-flagged entry", got)
	}
}

func TestRequiredSecrets_EnvNamespaceExcluded(t *testing.T) {
	m, root, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "env-ref-app")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `schema_version: 1
app:
  app_id: env-ref-app
  name: Env Ref App
  version: "0.1.0"
  description: A test app.
  category: coding
  author: tester@example.com
context:
  sections:
    - id: env
      title: Environment
      template: |
        Platform: {{env.platform}} - architecture {{env.arch}}.
        Shell: {{env.shell}}.
      priority: 10
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-test"
    system_prompt: "Use {{secret.MY_API_TOKEN}} when calling the vendor API."
`
	if err := os.WriteFile(filepath.Join(src, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatalf("install: %v", err)
	}
	got, err := appmgr.ReadRequiredSecrets(filepath.Join(root, "env-ref-app"))
	if err != nil {
		t.Fatalf("read required secrets: %v", err)
	}
	if len(got) != 1 || got[0].Kind != "secret" || got[0].Name != "MY_API_TOKEN" {
		t.Fatalf("ReadRequiredSecrets() = %+v, want exactly the one real secret - env.platform/env.arch/env.shell must never appear", got)
	}
}
