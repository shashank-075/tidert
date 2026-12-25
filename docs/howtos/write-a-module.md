---
id: write-a-module
title: How to write a module
---

# How to write a module

A module gives your agents new tools. In this guide you write `wordcount`, a module with one tool that counts the words, lines and characters of a text, then you test it and use it from an app. It takes about 30 minutes.

If the tools you want already live in your own product, you do not need a module: expose them over MCP and use the `mcp` module ([How to install an MCP server](install-an-mcp-server.md)). Write a module when the tool belongs in the runtime itself.

## What a module is

- A Go package in `runtime/internal/infrastructure/modules/<id>/`.
- A struct that embeds `module.Base` from `pkg/module`. `Base` gives you the lifecycle, the manifest, config binding and tool dispatch.
- Tools registered in the constructor. Each tool has a name, a description the model reads, typed parameters, a risk level and a handler.
- An `init()` function that registers the module, and a blank import that compiles it into the daemon.

`runtime/internal/infrastructure/modules/decide` is a short, complete module to read alongside this guide.

## 1. Write the module

Create `runtime/internal/infrastructure/modules/wordcount/module.go`:

```go
package wordcount

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/pkg/module"
)

// Config is what an app can set under tools.modules.wordcount.config.
type Config struct {
	MaxChars int `json:"max_chars" yaml:"max_chars" description:"Longest text the tool accepts; 0 means no limit."`
}

type Module struct {
	module.Base
	cfg Config
}

func init() {
	module.MustRegister(func() domainmodule.Module { return New() })
}

func New() *Module {
	m := &Module{}
	m.Base = module.Base{
		ID:          "wordcount",
		Version:     "0.1.0",
		Description: "Counts the words, lines and characters of a text.",
		SupportedPlatforms: []module.Platform{
			module.PlatformLinux, module.PlatformMacOS, module.PlatformWindows,
		},
		ConfigSchema: module.SchemaFromType(&Config{}),
	}
	m.RegisterTool(module.Tool{
		Name:        "count",
		Description: "Count the words, lines and characters of a text. Use it when the user asks how long a text is.",
		Params: []module.ParamSpec{
			{Name: "text", Type: "string", Description: "The text to measure.", Required: true},
		},
		RiskLevel: module.RiskLow,
		Handler:   m.count,
	})
	return m
}

func (m *Module) Init(ctx context.Context, cfg map[string]any) error {
	return m.BindConfig(cfg, &m.cfg)
}

func (m *Module) count(ctx context.Context, raw json.RawMessage) (module.Result, error) {
	var p struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return module.Result{Success: false, Error: "invalid parameters: " + err.Error()}, nil
	}
	chars := utf8.RuneCountInString(p.Text)
	if m.cfg.MaxChars > 0 && chars > m.cfg.MaxChars {
		return module.Result{Success: false, Error: "text is longer than max_chars"}, nil
	}
	lines := 0
	if p.Text != "" {
		lines = strings.Count(p.Text, "\n") + 1
	}
	return module.Result{
		Success: true,
		Data: map[string]any{
			"words":      len(strings.Fields(p.Text)),
			"lines":      lines,
			"characters": chars,
		},
	}, nil
}
```

Points that matter:

- **The description is a prompt.** The model decides when to call the tool from its description and its parameters' descriptions. Say what the tool does and when to use it.
- **A failure is a result, not an error.** Return `Success: false` with a message the model can act on. Return a Go `error` only when the runtime itself must know the call broke.
- **Risk and approval.** Set `RiskLevel` honestly. Set `RequireApproval: true` on a tool that changes something the user should confirm first: the turn pauses until the user decides, and resumes after.
- **The caller.** `module.UserID(ctx)`, `module.SessionID(ctx)`, `module.AppID(ctx)` and `module.Workspace(ctx)` tell the handler who is calling and where it may write.

## 2. Test it

Create `runtime/internal/infrastructure/modules/wordcount/module_test.go`. `Invoke` runs a tool the way the runtime does, constraints included:

```go
package wordcount

import (
	"context"
	"testing"
)

func TestCount(t *testing.T) {
	m := New()
	if err := m.Init(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	res, err := m.Invoke(context.Background(), "count", []byte(`{"text":"hello brave\nnew world"}`))
	if err != nil || !res.Success {
		t.Fatalf("count failed: %v %s", err, res.Error)
	}
	got := res.Data.(map[string]any)
	if got["words"] != 4 || got["lines"] != 2 || got["characters"] != 21 {
		t.Fatalf("unexpected counts: %v", got)
	}
}

func TestCount_RespectsMaxChars(t *testing.T) {
	m := New()
	_ = m.Init(context.Background(), map[string]any{"max_chars": 3})
	res, _ := m.Invoke(context.Background(), "count", []byte(`{"text":"too long"}`))
	if res.Success {
		t.Fatal("expected a refusal above max_chars")
	}
}
```

```bash
cd runtime && go test ./internal/infrastructure/modules/wordcount/
```

## 3. Compile it into the daemon

Add a blank import to `runtime/cmd/tided/main.go`, with the other modules:

```go
_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/wordcount"
```

If the module may run in a worker process (`workers.pools` in `config.yaml`), add the same import to `runtime/cmd/tide-worker/main.go`. Rebuild with `make -C runtime build`; the binaries land in `runtime/bin/`.

## 4. Use it from an app

Enable the module and grant its tool in the app's manifest:

```yaml
tools:
  modules:
    wordcount:
      config:
        max_chars: 20000
  capabilities:
    grant:
      - module: wordcount
        tools: [count]
```

Install the app, ask the agent "how many words are in this paragraph?", and watch the `wordcount.count` call in the conversation's events.

## Before you open a pull request

- `gofmt`, `go vet ./internal/infrastructure/modules/wordcount/` and its tests pass.
- Every tool has a description that says when to use it, and its parameters are described.
- The module never queries the database on the call path ([Architecture](https://github.com/tidert/tidert/blob/main/runtime/ARCHITECTURE.md), the hot-path rule).
- Commits carry a DCO sign-off (`git commit -s`).
