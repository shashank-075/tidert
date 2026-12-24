package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type Config struct {
	Servers         map[string]ServerConfig `json:"servers" yaml:"servers"`
	SettleSeconds   float64                 `json:"settle_seconds" yaml:"settle_seconds"`
	DisableBuiltins bool                    `json:"disable_builtins" yaml:"disable_builtins"`
}

type ServerConfig struct {
	Command     string   `json:"command" yaml:"command"`
	Extensions  []string `json:"extensions" yaml:"extensions"`
	RootMarkers []string `json:"root_markers" yaml:"root_markers"`
	Protocol    string   `json:"protocol" yaml:"protocol"`
}

const maxOpTimeout = 30 * time.Second

type Module struct {
	module.Base

	mu  sync.RWMutex
	mgr *manager
}

func New() *Module {
	m := &Module{}
	m.Base = module.Base{
		ID:          "lsp",
		Version:     "1.0.0",
		Description: "Live code diagnostics (errors/warnings) via Language Server Protocol.",
		SupportedPlatforms: []domainmodule.Platform{
			domainmodule.PlatformLinux,
			domainmodule.PlatformMacOS,
			domainmodule.PlatformWindows,
		},
		ConfigSchema: module.SchemaFromType(&Config{}),
	}

	m.RegisterTool(module.Tool{
		Name: "notify_change",
		Description: "Report that a file changed and return the language server's current diagnostics " +
			"(errors/warnings) for it. Normally triggered automatically by the lsp_diagnose hook after an edit.",
		Params: []tool.ParamSpec{
			{Name: "path", Type: "string", Description: "Path of the changed file.", Required: true, Path: true},
			{Name: "content", Type: "string", Description: "New file content. Omit to let the server read it from disk."},
		},
		RiskLevel: tool.RiskLow,
		Tags:      []string{"lsp", "diagnostics", "code"},
		Handler:   m.notifyChange,
	})

	m.RegisterTool(module.Tool{
		Name:        "diagnostics",
		Description: "Return the current diagnostics (errors/warnings) the language server reports for a file.",
		Params: []tool.ParamSpec{
			{Name: "path", Type: "string", Description: "File path to inspect.", Required: true, Path: true},
		},
		RiskLevel: tool.RiskLow,
		Tags:      []string{"lsp", "diagnostics", "code"},
		Handler:   m.diagnostics,
	})

	m.RegisterTool(module.Tool{
		Name: "reload_app",
		Description: "Recompile THIS SESSION'S OWN app (the one whose files this session's workdir " +
			"is bound to) from what's on disk right now, and make it live for the next test session. " +
			"Refuses if the bundle still has compile errors - fix them first. Call this once, when you " +
			"are done and diagnostics are clean, not after every intermediate edit.",
		RiskLevel: tool.RiskMedium,
		Tags:      []string{"lsp", "tide", "reload"},
		Handler:   m.reloadApp,
	})

	return m
}

func (m *Module) Init(ctx context.Context, cfg map[string]any) error {
	var c Config
	if err := m.BindConfig(cfg, &c); err != nil {
		return err
	}
	settle := 10 * time.Second
	if c.SettleSeconds > 0 {
		settle = time.Duration(c.SettleSeconds * float64(time.Second))
	}
	mgr := newManager(buildSpecs(c), settle)
	m.mu.Lock()
	m.mgr = mgr
	m.mu.Unlock()
	return nil
}

func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	mgr := m.mgr
	m.mu.Unlock()
	if mgr != nil {
		mgr.stopAll(ctx)
	}
	return m.Base.Stop(ctx)
}

func (m *Module) manager() *manager {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mgr
}

type flexContent string

var (
	flexArrayObjectKeys  = []string{"text", "content", "line", "value", "code", "source", "snippet"}
	flexObjectStringKeys = []string{"content", "text", "body", "code", "source"}
)

func (f *flexContent) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*f = ""
		return nil
	}

	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*f = flexContent(s)
		return nil
	}

	var arr []any
	if err := json.Unmarshal(b, &arr); err == nil {
		lines := make([]string, 0, len(arr))
		for i, el := range arr {
			switch v := el.(type) {
			case string:
				lines = append(lines, v)
			case map[string]any:
				sv, ok := firstStringField(v, flexArrayObjectKeys)
				if !ok {
					return fmt.Errorf("lsp: content[%d] is an object with no string field in %v (got keys %v) — send the file body as a string or pick one of those keys", i, flexArrayObjectKeys, sortedKeys(v))
				}
				lines = append(lines, sv)
			case float64, bool, nil:
				return fmt.Errorf("lsp: content[%d] is a %T; expected string or {%s:string}", i, el, strings.Join(flexArrayObjectKeys, "|"))
			default:
				return fmt.Errorf("lsp: content[%d] is %T; expected string or object", i, el)
			}
		}
		*f = flexContent(strings.Join(lines, "\n"))
		return nil
	}

	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err == nil {
		if sv, ok := firstStringField(obj, flexObjectStringKeys); ok {
			*f = flexContent(sv)
			return nil
		}
		return fmt.Errorf("lsp: content is an object with no string field in %v (got keys %v)", flexObjectStringKeys, sortedKeys(obj))
	}

	return fmt.Errorf("lsp: content has unsupported shape %q; pass the file body as a string", strings.TrimSpace(string(b)))
}

func firstStringField(m map[string]any, keys []string) (string, bool) {
	for _, k := range keys {
		if sv, ok := m[k].(string); ok {
			return sv, true
		}
	}
	return "", false
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type changeParams struct {
	Path    string       `json:"path"`
	Content *flexContent `json:"content"`
}

func (m *Module) notifyChange(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p changeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return errResult(err), err
	}
	if strings.TrimSpace(p.Path) == "" {
		err := fmt.Errorf("path is required")
		return errResult(err), err
	}
	mgr := m.manager()
	if mgr == nil {
		err := fmt.Errorf("lsp module not initialized")
		return errResult(err), err
	}

	abs, err := sessionPath(ctx, p.Path)
	if err != nil {
		return errResult(err), err
	}
	ctx, cancel := context.WithTimeout(ctx, maxOpTimeout)
	defer cancel()

	content := ""
	if p.Content != nil {
		content = string(*p.Content)
	} else {
		c, err := readFileText(abs)
		if err != nil {
			return errResult(fmt.Errorf("read %s: %w", p.Path, err)), err
		}
		content = c
	}

	diags, err := mgr.notifyChange(ctx, abs, content)
	if err != nil {
		return errResult(err), err
	}
	return diagnosticsResult(p.Path, diags, mgr.projectSummary(ctx, abs)), nil
}

type diagParams struct {
	Path string `json:"path"`
}

func (m *Module) diagnostics(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p diagParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return errResult(err), err
	}
	if strings.TrimSpace(p.Path) == "" {
		err := fmt.Errorf("path is required")
		return errResult(err), err
	}
	mgr := m.manager()
	if mgr == nil {
		err := fmt.Errorf("lsp module not initialized")
		return errResult(err), err
	}
	ctx, cancel := context.WithTimeout(ctx, maxOpTimeout)
	defer cancel()
	abs, err := sessionPath(ctx, p.Path)
	if err != nil {
		return errResult(err), err
	}
	diags, err := mgr.diagnostics(ctx, abs)
	if err != nil {
		return errResult(err), err
	}
	return diagnosticsResult(p.Path, diags, mgr.projectSummary(ctx, abs)), nil
}

// reloadApp recompiles the CALLING SESSION'S OWN workdir - never a path or
// app id supplied by the model - and, only if that compiles clean, makes it
// live via tool.AppReloader (which re-checks ownership itself; see
// appReloaderAdapter). Deriving the target from the session's already
// ownership-verified workdir, rather than trusting an app_id parameter, is
// what stops one session from ever reloading an app it doesn't own by
// simply naming it.
func (m *Module) reloadApp(ctx context.Context, _ json.RawMessage) (tool.Result, error) {
	pp, ok := workdir.PathPolicyFromContext(ctx)
	if !ok || !pp.HasWorkdir() {
		return errResult(fmt.Errorf("no workdir bound to this session")), nil
	}
	dir := pp.Root()

	res, err := compiler.New().Compile(dir)
	if err != nil {
		return errResult(fmt.Errorf("compile failed: %w", err)), nil
	}
	if !res.OK() {
		errs := res.Diagnostics.Errors()
		msgs := make([]string, 0, len(errs))
		for _, d := range errs {
			msgs = append(msgs, fmt.Sprintf("%s [%s]", d.Message, d.Code))
		}
		return errResult(fmt.Errorf("cannot reload: %d compile error(s) remain: %s",
			len(errs), strings.Join(msgs, "; "))), nil
	}
	if res.Definition == nil || res.Definition.App.AppID == "" {
		return errResult(fmt.Errorf("compiled bundle has no app_id")), nil
	}
	appID := res.Definition.App.AppID

	reloader, ok := tool.AppReloaderFromContext(ctx)
	if !ok || reloader == nil {
		return errResult(fmt.Errorf("reload is not available in this environment")), nil
	}
	id, _ := tool.IdentityFromContext(ctx)
	if err := reloader.ReloadOwned(ctx, appID, id.UserID); err != nil {
		return errResult(fmt.Errorf("reload failed: %w", err)), nil
	}

	return tool.Result{
		Success: true,
		Data:    map[string]any{"app_id": appID, "reloaded": true},
		Display: &tool.DisplayHint{Type: "json", Title: fmt.Sprintf("Reloaded %q - ready to test", appID)},
	}, nil
}

func buildSpecs(c Config) []serverSpec {
	var specs []serverSpec
	for name, sc := range c.Servers {
		argv := strings.Fields(sc.Command)
		if len(argv) == 0 {
			continue
		}
		proto := sc.Protocol
		if proto == "" {
			proto = "lsp"
		}
		specs = append(specs, serverSpec{
			name: name, protocol: proto, argv: argv,
			extensions: sc.Extensions, rootMarkers: sc.RootMarkers,
		})
	}
	if !c.DisableBuiltins {
		specs = append(specs, builtinSpecs()...)
	}
	return specs
}

func diagnosticsResult(path string, diags []Diagnostic, project ProjectSummary) tool.Result {
	if diags == nil {
		diags = []Diagnostic{}
	}
	errs, warns := 0, 0
	for _, d := range diags {
		switch d.Severity {
		case "error":
			errs++
		case "warning":
			warns++
		}
	}
	data := map[string]any{
		"path":        path,
		"diagnostics": diags,
		"count":       len(diags),
		"errors":      errs,
		"warnings":    warns,
		"ok":          errs == 0 && project.TotalErrors == 0,
	}
	if project.TotalErrors > 0 || project.TotalWarnings > 0 {
		data["project"] = project
	}
	title := fmt.Sprintf("LSP: %d error(s), %d warning(s)", errs, warns)
	if project.TotalErrors > 0 || project.TotalWarnings > 0 {
		title += fmt.Sprintf(" | project: +%d / +%d across %d file(s)",
			project.TotalErrors, project.TotalWarnings, len(project.AffectedFiles))
	}
	return tool.Result{
		Success: true,
		Data:    data,
		Display: &tool.DisplayHint{Type: "json", Title: title},
	}
}

func errResult(err error) tool.Result {
	return tool.Result{Success: false, Error: err.Error()}
}

func sessionPath(ctx context.Context, raw string) (string, error) {
	pp, ok := workdir.PathPolicyFromContext(ctx)
	if !ok || !pp.HasWorkdir() {
		return raw, nil
	}
	abs, err := pp.Enforce(raw)
	if err != nil {
		return "", fmt.Errorf("%s: outside this session's workspace", raw)
	}
	return abs, nil
}
