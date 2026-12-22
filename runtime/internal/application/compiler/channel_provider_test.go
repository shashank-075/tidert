package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const providerHead = `schema_version: 1
app:
  app_id: provider-shape
  name: Provider Shape
  version: "0.1.0"
  description: probe
runtime:
  mode: background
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
tools:
  modules:
    channels:
      config:
        providers:
          p:
`

func compileProvider(t *testing.T, body string) []string {
	t.Helper()
	return compileProviderIn(t, "background", body)
}

func compileProviderIn(t *testing.T, mode, body string) []string {
	t.Helper()
	head := strings.Replace(providerHead, "mode: background", "mode: "+mode, 1)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(head+body), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	var msgs []string
	for _, d := range res.Diagnostics.Errors() {
		msgs = append(msgs, d.Message)
	}
	return msgs
}

// Each of these installs cleanly and then never fires. tide-background drops
// a provider it cannot arm and carries on, so nothing tells the author their
// nine o'clock job will not happen.
func TestChannelProvider_RefusedWhenItCouldNeverFire(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"cron with no schedule": {
			"            adapter: cron\n            activation:\n              agent: main\n",
			"has no schedule",
		},
		"cron with a schedule nothing can read": {
			"            adapter: cron\n            config:\n              schedule: every morning\n            activation:\n              agent: main\n",
			"cannot read the schedule",
		},
		"cron with a descriptor the runtime cannot read": {
			"            adapter: cron\n            config:\n              schedule: \"@daily\"\n            activation:\n              agent: main\n",
			"cannot read the schedule",
		},
		"cron with day names the runtime cannot read": {
			"            adapter: cron\n            config:\n              schedule: \"0 9 * * MON-FRI\"\n            activation:\n              agent: main\n",
			"cannot read the schedule",
		},
		"cron in a timezone nothing can resolve": {
			"            adapter: cron\n            config:\n              schedule: \"0 9 * * 1-5\"\n              timezone: Mars/Olympus\n            activation:\n              agent: main\n",
			"not a timezone the runtime can resolve",
		},
		"rss with no feed": {
			"            adapter: rss\n            activation:\n              agent: main\n",
			"no feed url",
		},
		"telegram with no token": {
			"            adapter: telegram\n            activation:\n              agent: main\n",
			"has no bot token",
		},
		"discord with no token": {
			"            adapter: discord\n            activation:\n              agent: main\n",
			"has no bot token",
		},
		"whatsapp with no inbound path": {
			"            adapter: whatsapp\n            activation:\n              agent: main\n",
			"no inbound_path",
		},
		"connector with no connector": {
			"            adapter: connector\n            config:\n              trigger: new_email\n            activation:\n              agent: main\n",
			"has no connector",
		},
		"connector with no trigger": {
			"            adapter: connector\n            config:\n              connector: gmail\n            activation:\n              agent: main\n",
			"has no trigger",
		},
		"the retired pieces adapter": {
			"            adapter: pieces\n            config:\n              piece: gmail\n              trigger: new_email\n            activation:\n              agent: main\n",
			"does not wire",
		},
		"provider with no activation": {
			"            adapter: cron\n            config:\n              schedule: \"0 9 * * *\"\n",
			"no activation",
		},
		"activation waking an agent that does not exist": {
			"            adapter: cron\n            config:\n              schedule: \"0 9 * * *\"\n            activation:\n              agent: ghost\n",
			"unknown agent",
		},
	} {
		t.Run(name, func(t *testing.T) {
			msgs := compileProvider(t, tc.body)
			for _, m := range msgs {
				if strings.Contains(m, tc.want) {
					return
				}
			}
			t.Fatalf("expected an error mentioning %q, got: %v", tc.want, msgs)
		})
	}
}

func TestChannelProvider_WorkingProvidersStillCompile(t *testing.T) {
	for name, body := range map[string]string{
		"cron":                 "            adapter: cron\n            enabled: true\n            config:\n              schedule: \"0 9 * * 1-5\"\n            activation:\n              agent: main\n              message: morning\n",
		"cron with a timezone": "            adapter: cron\n            config:\n              schedule: \"0 9 * * 1-5\"\n              timezone: Africa/Douala\n            activation:\n              agent: main\n",
		"webhook":              "            adapter: webhook\n            config:\n              inbound_path: /hooks/x\n            activation:\n              agent: main\n",
		"webhook with no inbound path, since each user gets their own URL": "            adapter: webhook\n            activation:\n              agent: main\n",
		"telegram": "            adapter: telegram\n            config:\n              token: shh\n            activation:\n              agent: main\n",
		"discord":  "            adapter: discord\n            config:\n              token: shh\n            activation:\n              agent: main\n",
		"telegram with a per-user credential and no token in YAML": "            adapter: telegram\n            credential:\n              scope: per_user\n              provider: telegram\n            activation:\n              agent: main\n",
		"discord with a per-user credential and no token in YAML":  "            adapter: discord\n            credential:\n              scope: per_user\n              provider: discord\n            activation:\n              agent: main\n",
		"whatsapp":  "            adapter: whatsapp\n            config:\n              inbound_path: /hooks/wa\n            activation:\n              agent: main\n",
		"connector": "            adapter: connector\n            config:\n              connector: gmail\n              trigger: new_email\n            activation:\n              agent: main\n",
	} {
		t.Run(name, func(t *testing.T) {
			if msgs := compileProvider(t, body); len(msgs) > 0 {
				t.Fatalf("a provider that would fire must still compile, got: %v", msgs)
			}
		})
	}
}
