package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/tidert/tidert/harness/internal/runtime/context/prompt"
	"github.com/tidert/tidert/harness/internal/runtime/decision"
	"github.com/tidert/tidert/harness/internal/runtime/flow"
	"github.com/tidert/tidert/harness/internal/runtime/guard"
	"github.com/tidert/tidert/harness/internal/runtime/projectsettings"
	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/adapter"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/approval"
	"github.com/tidert/tidert/runtime/pkg/harness/attachments"
	"github.com/tidert/tidert/runtime/pkg/harness/contextcompact"
	"github.com/tidert/tidert/runtime/pkg/harness/contextsvc"
	"github.com/tidert/tidert/runtime/pkg/harness/docextract"
	"github.com/tidert/tidert/runtime/pkg/harness/errclass"
	"github.com/tidert/tidert/runtime/pkg/harness/hooks"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	coremw "github.com/tidert/tidert/runtime/pkg/harness/middleware"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/ports"
	"github.com/tidert/tidert/runtime/pkg/harness/safego"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
	"github.com/tidert/tidert/runtime/pkg/harness/traceid"
	"github.com/tidert/tidert/runtime/pkg/harness/workdir"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

type AppLookup interface {
	Get(ctx context.Context, appID string) (*appmgr.RuntimeApp, error)
}

type SessionAccess interface {
	State(sid string) (*sessionstore.SessionState, error)
	AppendDurable(ctx context.Context, ev sessionstore.Event) (uint64, error)
	Append(ctx context.Context, ev sessionstore.Event) (uint64, error)
}

type LLMChat interface {
	Chat(ctx context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error)
}

type LLMStream interface {
	ChatStream(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.ChatChunk, error)
}

type Engine struct {
	Apps         AppLookup
	Sessions     SessionAccess
	LLM          LLMChat
	Blobs        BlobLoader
	CredResolver CredentialResolver
	AppSecrets   AppSecretLookup
	MediaGen     MediaGenerator
	Tools        ToolCatalog
	Dispatcher   ToolDispatcher

	onceGrants        sync.Map
	SkillLoader       SkillLoader
	ModelWindowLookup func(model string) int
	// ModelWindowWarm fetches a model's window into the cache ModelWindowLookup reads, in the background, with the turn's user
	// token. Without it a runtime driven by its public API never learned a window, so the context was never compacted.
	ModelWindowWarm func(userJWT, model string)

	DrainMidTurnInject func(ctx context.Context, sessionID, appID string) bool
	ApprovalSummary    func(userID, toolName string, params map[string]any) string

	Compactor          EmergencyCompactor
	PromptCounter      PromptCounter
	MessageFramePrior  int
	Recall             Recaller
	RecallMaxHits      int
	RecallShare        float64
	RecallMaxBytes     int
	RecallOnTools      bool
	RecallToolMaxBytes int
	RecallQueryBytes   int
	recallMemo         sessionCache[recallMemo]
	promptLedgers      sessionCache[*promptLedger]
	SessionCacheSize   int
	ContextTouch       func(sessionID string)
	ContextSettle      func(sessionID string)
	ContextRecordParts func(sessionID string, system []string, tools []llm.ToolSpec)
	PrepareSummary     func(sessionID, jwt string)
	MicroCompactView   bool
	HistoryRecall      bool
	ContextLookup      func(sessionID string) (contextsvc.ContextView, bool)
	// Task-manager context for a task-bound session (nil otherwise); injected as the task_context directive.
	TaskContext func(sessionID string) map[string]any
	// Extra app ids whose connector tools a session may use (nil = only its own app).
	ConnectorScopes func(sessionID string) []string

	SessionModules func(sessionID string) []string

	SessionToolGuard func(sessionID, toolName string) string
	// IdentityGuard applies the owner's rules for the agent a session runs as:
	// "deny" blocks the call, "approve" makes it wait for the owner, "" lets
	// the app's own policy decide. reason is shown to the agent and the owner.
	IdentityGuard func(sessionID, module, action string, args map[string]any) (verdict, reason string)
	// Current channel briefing for a channel member session, so role/mission edits
	// reach members already running. ok=false keeps the briefing stored at start.
	ChannelBriefing func(sessionID string) (string, bool)
	IdentityVars    func(sessionID string) (company, agent map[string]any)
	LocalizeNames   func(sessionID, text string) string
	LanguageNote    func(sessionID string) string
	UserTimezone    func(userID string) string
	// AccountProfile: what the server knows for sure about a published app's
	// user (name, the creator's id for them, plan, labels); nil for others.
	AccountProfile func(userID string) map[string]any
	Pool           *turn.Pool

	taskSeq sync.Map

	SubAgentPool *turn.Pool

	LLMSem *PrioritySemaphore

	IDGen  turn.IDGen
	Logger *slog.Logger

	PolicyEvaluator PolicyEvaluator
	// Guard judges the calls of the tools an app lists in security.guard; nil when the server has no decision model.
	Guard *guard.Guard

	PathPolicies PathPolicySource

	ApprovalRegistry *approval.Registry

	Context ContextBuilder

	Hooks HookSource

	MaxToolIterations int

	ToolTimeout time.Duration

	BackgroundNotifications BackgroundNotifier

	Streaming bool

	ResponseNormalizer func(*llm.ChatResponse)

	MiddlewareCustomFactory func(name string, cfg map[string]any) (ports.AppMiddleware, error)

	middlewareMu    sync.Mutex
	middlewarePipes map[string]appMiddleware

	MaxCallAppDepth int
}

func (e *Engine) middlewareFor(app *appmgr.RuntimeApp) *coremw.Pipeline {
	if app == nil || app.Definition == nil || app.Definition.Runtime == nil ||
		len(app.Definition.Runtime.Middleware) == 0 {
		return nil
	}
	appID := ""
	if app.Meta != nil {
		appID = app.Meta.AppID
	}
	e.middlewareMu.Lock()
	defer e.middlewareMu.Unlock()
	if e.middlewarePipes == nil {
		e.middlewarePipes = map[string]appMiddleware{}
	}
	if m, ok := e.middlewarePipes[appID]; ok && m.def == app.Definition {
		return m.pipe
	}
	p := coremw.Build(app.Definition.Runtime.Middleware, coremw.Deps{
		CustomFactory: e.MiddlewareCustomFactory,
	}, e.Logger)
	if e.Sessions != nil {
		p = p.WithSink(e.Sessions, appID)
	}
	e.middlewarePipes[appID] = appMiddleware{def: app.Definition, pipe: p}
	return p
}

type appMiddleware struct {
	def  *schema.AppDefinition
	pipe *coremw.Pipeline
}

// Generous by design: a real build/agent turn can legitimately run hundreds of
// tool steps, and hitting this wall mid-task ("Turn stopped after N tool steps")
// is worse than the rare runaway it guards against. Apps needing a tighter or
// looser bound set agents[].max_tool_iterations (or a mode's max_turns, which
// MINs against this). 500 matches the built-in code/craft caps.
const defaultMaxToolIterations = 500

const defaultMaxStopVetoes = 1

func resolveMaxStopVetoes(rt *schema.RuntimeBlock) int {
	if rt != nil && rt.MaxStopRetries != nil {
		if v := *rt.MaxStopRetries; v >= 0 {
			return v
		}
	}
	return defaultMaxStopVetoes
}

func toolSignature(module, action string, args map[string]any) string {
	base := module + "." + action
	matchedKeys := 0
	if m, ok := args["method"]; ok {
		if s, ok := m.(string); ok && s != "" {
			base += ":" + strings.ToUpper(s)
			matchedKeys++
		}
	}
	primaryKeys := []string{"command", "path", "query", "url", "name"}
	matchedPrimary := ""
	for _, k := range primaryKeys {
		if v, ok := args[k]; ok {
			if s, ok := v.(string); ok && s != "" {
				base += ":" + s
				matchedPrimary = k
				matchedKeys++
				break
			}
		}
	}
	if len(args) > matchedKeys {
		extra := make(map[string]any, len(args)-matchedKeys)
		for k, v := range args {
			if k == "method" && matchedKeys > 0 && (matchedPrimary == "" || matchedKeys == 2) {
				if s, ok := v.(string); ok && s != "" {
					continue
				}
			}
			if k == matchedPrimary {
				continue
			}
			extra[k] = v
		}
		if len(extra) > 0 {
			if raw, err := json.Marshal(extra); err == nil {
				sum := sha256.Sum256(raw)
				base += "#" + hex.EncodeToString(sum[:8])
			}
		}
	}
	return base
}

// isToolAllowed reports whether the user allowed this call for good in this session. The list lives in the session's
// state and nowhere else, so it is freed with it.
func (e *Engine) isToolAllowed(sessionID, module, action string, args map[string]any) bool {
	if e.Sessions == nil || sessionID == "" {
		return false
	}
	st, err := e.Sessions.State(sessionID)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	if len(st.AllowedSignatures) == 0 {
		return false
	}
	return slices.Contains(st.AllowedSignatures, toolSignature(module, action, args)) ||
		slices.Contains(st.AllowedSignatures, module+"."+action)
}

// onceGrantLife is how long an approval given after its turn ended waits for its call. The call normally follows at once;
// one that never comes must not stay in memory, nor be usable the next day.
const onceGrantLife = time.Hour

// GrantOnce lets one exact call through: the same tool with the same arguments, once.
func (e *Engine) GrantOnce(sessionID, toolName string, params map[string]any) {
	module, action := splitToolName(toolName)
	if module == "" || action == "" || sessionID == "" {
		return
	}
	now := time.Now()
	e.onceGrants.Range(func(k, v any) bool {
		if now.Sub(v.(time.Time)) > onceGrantLife {
			e.onceGrants.Delete(k)
		}
		return true
	})
	if key, ok := onceKey(sessionID, module, action, params); ok {
		e.onceGrants.Store(key, now)
	}
}

func (e *Engine) consumeOnce(sessionID, module, action string, args map[string]any) bool {
	key, ok := onceKey(sessionID, module, action, args)
	if !ok {
		return false
	}
	granted, ok := e.onceGrants.LoadAndDelete(key)
	return ok && time.Since(granted.(time.Time)) <= onceGrantLife
}

// onceKey names a call by everything it would do. A signature is not enough: for a tool without a command or a path it is
// the tool's name alone, and the approval of one deletion would let another through.
func onceKey(sessionID, module, action string, args map[string]any) (string, bool) {
	if len(args) == 0 {
		args = nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(raw)
	return sessionID + "\x00" + module + "." + action + "\x00" + string(sum[:]), true
}

func loadProjectCaps(_ string) *schema.CapabilitiesConfig {
	return nil
}

func (e *Engine) loadBlob(ctx context.Context, hash string) ([]byte, error) {
	if e.Blobs == nil {
		return nil, nil
	}
	return e.Blobs.LoadBlob(ctx, hash)
}

func (e *Engine) tools() ToolCatalog {
	if e.Tools == nil {
		return NoToolsCatalog{}
	}
	return e.Tools
}

type blobPutter interface {
	Put(ctx context.Context, mime string, r io.Reader) (sessionstore.BlobRef, error)
}

func (e *Engine) buildAssistantParts(ctx context.Context, resp *llm.ChatResponse) []sessionstore.MessagePart {
	if resp == nil {
		return nil
	}
	var parts []sessionstore.MessagePart
	if resp.Content != "" {
		parts = append(parts, sessionstore.MessagePart{
			Type: sessionstore.PartTypeText,
			Text: resp.Content,
		})
	}
	for _, tc := range resp.ToolCalls {
		parts = append(parts, sessionstore.MessagePart{
			Type: sessionstore.PartTypeToolCall,
			ToolCall: &sessionstore.ToolCallSpec{
				ID:   tc.ID,
				Name: tc.Name,
				Args: tc.Arguments,
			},
		})
	}
	for i := range resp.OutputMedia {
		mp := resp.OutputMedia[i]
		pt := sessionstore.PartTypeImage
		if mp.Type == llm.ContentTypeVideo {
			pt = sessionstore.PartTypeVideo
		}
		if mp.URL != "" {
			parts = append(parts, sessionstore.MessagePart{
				Type:      pt,
				URL:       mp.URL,
				Thumbnail: mp.Thumbnail,
				Blob:      &sessionstore.BlobRef{Mime: mp.Mime},
			})
			continue
		}
		if len(mp.Data) == 0 {
			continue
		}
		putter, ok := e.Blobs.(blobPutter)
		if !ok {
			continue
		}
		ref, err := putter.Put(ctx, mp.Mime, bytes.NewReader(mp.Data))
		if err != nil {
			if e.Logger != nil {
				e.Logger.Warn("buildAssistantParts: blob put failed", slog.String("err", err.Error()))
			}
			continue
		}
		parts = append(parts, sessionstore.MessagePart{
			Type:      pt,
			Blob:      &ref,
			Thumbnail: mp.Thumbnail,
		})
	}
	return parts
}

// VideoGenerator is the BYOK video path - satisfied by *llm.Client, which
// forwards to bifrost.Service.GenerateVideo running in the LLM worker. Kept
// separate from MediaGenerator/LLMChat rather than widening either: BYOK
// video calls the resolved provider directly (needs req's BYOK/APIKey/
// BaseURL), while MediaGenerator's gateway path only ever needs a bearer
// JWT for TideRT's own gateway.
type VideoGenerator interface {
	GenerateVideo(ctx context.Context, req *llm.VideoRequest) (*llm.VideoResponse, error)
}

func (e *Engine) generateMedia(ctx context.Context, in TurnInput, agent *schema.Agent, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	prompt := lastUserText(req.Messages)
	if prompt == "" {
		return nil, fmt.Errorf("media generation: no prompt")
	}
	var media []llm.ContentPart
	var err error
	switch agent.Brain.Kind {
	case "image":
		if e.MediaGen == nil {
			return nil, fmt.Errorf("media generation not configured")
		}
		media, err = e.MediaGen.GenerateImage(ctx, agent.Brain.Model, prompt, in.UserJWT)
	case "video":
		if req.BYOK {
			vg, ok := e.LLM.(VideoGenerator)
			if !ok {
				return nil, fmt.Errorf("media generation: BYOK video generation not available")
			}
			var resp *llm.VideoResponse
			resp, err = vg.GenerateVideo(ctx, &llm.VideoRequest{
				Provider: req.Provider, Model: agent.Brain.Model, Prompt: prompt,
				BYOK: req.BYOK, APIKey: req.APIKey, BaseURL: req.BaseURL, UserJWT: req.UserJWT,
				CorrelationID: req.CorrelationID, AppID: req.AppID,
				SessionID: req.SessionID, UserID: req.UserID, AgentID: req.AgentID,
			})
			if err == nil {
				media = resp.Media
			}
		} else {
			if e.MediaGen == nil {
				return nil, fmt.Errorf("media generation not configured")
			}
			media, err = e.MediaGen.GenerateVideo(ctx, agent.Brain.Model, prompt, in.UserJWT)
		}
	default:
		return nil, fmt.Errorf("media generation: unsupported kind %q", agent.Brain.Kind)
	}
	if err != nil {
		return nil, err
	}
	saved := e.persistGeneratedMedia(ctx, in, media)
	content := ""
	if len(saved) > 0 {
		var b strings.Builder
		b.WriteString("Generated media saved in the session workdir. Use these relative paths in the project:\n")
		for _, p := range saved {
			b.WriteString("- ")
			b.WriteString(p)
			b.WriteByte('\n')
		}
		content = strings.TrimSpace(b.String())
	}
	return &llm.ChatResponse{
		Model:        agent.Brain.Model,
		FinishReason: "stop",
		Content:      content,
		OutputMedia:  media,
	}, nil
}

// persistGeneratedMedia writes image bytes under generated/ in the session
// workdir and returns workdir-relative paths for the agent.
func (e *Engine) persistGeneratedMedia(ctx context.Context, in TurnInput, media []llm.ContentPart) []string {
	wd := ""
	if st, err := e.Sessions.State(in.SessionID); err == nil && st != nil {
		wd = strings.TrimSpace(st.Snapshot().Workdir)
	}
	if wd == "" {
		if e.Logger != nil {
			e.Logger.Warn("runtime: media generation — no session workdir; image stays chat-only")
		}
		return nil
	}
	dir := filepath.Join(wd, "generated")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		if e.Logger != nil {
			e.Logger.Warn("runtime: media generation — mkdir generated failed", slog.String("err", err.Error()))
		}
		return nil
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	var saved []string
	for i, mp := range media {
		if mp.Type == llm.ContentTypeVideo {
			// Videos are typically URL-backed; persist a small pointer file.
			if mp.URL == "" {
				continue
			}
			name := fmt.Sprintf("video-%s-%d.url.txt", stamp, i+1)
			abs := filepath.Join(dir, name)
			body := mp.URL + "\n"
			if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
				continue
			}
			rel := filepath.ToSlash(filepath.Join("generated", name))
			saved = append(saved, rel)
			continue
		}
		data := mp.Data
		if len(data) == 0 {
			continue
		}
		ext := ".png"
		switch {
		case strings.Contains(mp.Mime, "jpeg"), strings.Contains(mp.Mime, "jpg"):
			ext = ".jpg"
		case strings.Contains(mp.Mime, "webp"):
			ext = ".webp"
		case strings.Contains(mp.Mime, "gif"):
			ext = ".gif"
		}
		name := fmt.Sprintf("image-%s-%d%s", stamp, i+1, ext)
		abs := filepath.Join(dir, name)
		tmp := abs + ".tmp"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			continue
		}
		if err := os.Rename(tmp, abs); err != nil {
			_ = os.Remove(tmp)
			continue
		}
		rel := filepath.ToSlash(filepath.Join("generated", name))
		saved = append(saved, rel)
	}
	_ = ctx
	return saved
}

func lastUserText(msgs []llm.ChatMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "user" {
			continue
		}
		if t := strings.TrimSpace(msgs[i].Content); t != "" {
			return t
		}
		var b strings.Builder
		for _, p := range msgs[i].Parts {
			if p.Type == llm.ContentTypeText && p.Text != "" {
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(p.Text)
			}
		}
		if t := strings.TrimSpace(b.String()); t != "" {
			return t
		}
	}
	return ""
}

type slogReporter struct {
	log *slog.Logger
}

func (r *slogReporter) Warn(msg string, kv ...any) {
	if r == nil || r.log == nil {
		return
	}
	r.log.Warn(msg, kv...)
}

var _ Runner = (*Engine)(nil)

func New(apps AppLookup, sessions SessionAccess, llmClient LLMChat, logger *slog.Logger) (*Engine, error) {
	if apps == nil {
		return nil, errors.New("runtime: nil AppLookup")
	}
	if sessions == nil {
		return nil, errors.New("runtime: nil SessionAccess")
	}
	if llmClient == nil {
		return nil, errors.New("runtime: nil LLMChat")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		Apps:         apps,
		Sessions:     sessions,
		LLM:          llmClient,
		Pool:         turn.NewPool(turn.PoolConfig{}),
		SubAgentPool: turn.NewPool(turn.PoolConfig{}),
		IDGen:        uuid.NewString,
		Logger:       logger,
	}, nil
}

func (e *Engine) injectTemplateDirective(ctx context.Context, in TurnInput, correlationID string, app *appmgr.RuntimeApp, snap *sessionstore.SessionSnapshot) {
	if app == nil || app.Definition == nil {
		return
	}
	var tpl *schema.TemplateBlock
	explicit := in.Template != ""
	if explicit {
		for i := range app.Definition.Templates {
			if app.Definition.Templates[i].ID == in.Template {
				tpl = &app.Definition.Templates[i]
				break
			}
		}
		if tpl == nil {
			e.Logger.Warn("runtime: template not found",
				slog.String("template", in.Template), slog.String("app", in.AppID))
			return
		}
	} else {
		// No explicit pick: fall back to the app's default template, if any. It
		// auto-seeds a fresh workdir (and speaks up) only on the seeding turn —
		// so apps built around a single scaffold always have their project ready.
		for i := range app.Definition.Templates {
			if app.Definition.Templates[i].Default {
				tpl = &app.Definition.Templates[i]
				break
			}
		}
		if tpl == nil {
			return
		}
	}
	seeded := e.seedTemplateWorkdir(in, app, tpl)
	// An explicit pick injects its guidance on the pick turn (its historical
	// behavior). A default template speaks only when it actually seeded, then
	// stays silent on later turns.
	if !explicit && !seeded {
		return
	}
	if strings.TrimSpace(tpl.SystemPrompt) == "" {
		return
	}
	body := "Template " + tpl.Name + " — follow these instructions:\n\n" + tpl.SystemPrompt
	content := wrapRuntimeDirective("template", "high", body)
	e.injectSystemDirective(ctx, in, correlationID, content, DirectiveTemplate,
		map[string]any{"template_id": tpl.ID, "name": tpl.Name}, nil)
	if st, err := e.Sessions.State(in.SessionID); err == nil && st != nil {
		*snap = st.Snapshot()
	}
}

// seedTemplateWorkdir copies a template's seed_dir into the session workdir,
// but ONLY while that workdir is still empty (nothing but dotfiles). Returns
// true when it actually seeded — callers use that to speak up (inject the
// template's guidance) exactly on the seeding turn and stay silent afterwards.
func (e *Engine) seedTemplateWorkdir(in TurnInput, app *appmgr.RuntimeApp, tpl *schema.TemplateBlock) bool {
	if tpl.SeedDir == "" || app.BundleDir == "" || e.PathPolicies == nil {
		return false
	}
	pp, ok := e.PathPolicies.PathPolicyFor(in.AppID, in.SessionID)
	if !ok || !pp.HasWorkdir() {
		return false
	}
	dst := pp.Root()

	if entries, err := os.ReadDir(dst); err == nil {
		for _, e := range entries {
			name := e.Name()
			// Dot-entries (.tide) and the upload-created `attachments/` don't
			// count as "the user already has a project" — a first message WITH a
			// file attached must still seed the template, or the app loses its
			// whole engine (export, presenter).
			if strings.HasPrefix(name, ".") || name == "attachments" {
				continue
			}
			return false
		}
	}
	base := filepath.Clean(app.BundleDir)
	src := filepath.Clean(filepath.Join(base, filepath.FromSlash(tpl.SeedDir)))
	if src != base && !strings.HasPrefix(src, base+string(filepath.Separator)) {
		return false
	}
	if fi, err := os.Stat(src); err != nil || !fi.IsDir() {
		return false
	}
	if err := copyTreeNoClobber(src, dst); err != nil {
		e.Logger.Warn("runtime: template seed failed",
			slog.String("template", tpl.ID), slog.String("err", err.Error()))
		return false
	}
	workdir.EnsureVitePreviewConfig(dst)
	e.Logger.Info("runtime: template workdir seeded",
		slog.String("template", tpl.ID), slog.String("workdir", dst))
	return true
}

func copyTreeNoClobber(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if _, err := os.Stat(target); err == nil {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

var errModeTimeout = errors.New("turn mode timeout exceeded")

func (e *Engine) Run(ctx context.Context, in TurnInput) (*TurnResult, error) {
	if in.AppID == "" || in.SessionID == "" {
		return nil, errors.New("runtime: AppID and SessionID required")
	}

	ctx = llm.WithUserJWT(ctx, in.UserJWT)
	ctx = pkgmodule.WithClientContext(ctx, in.ClientContext)

	app, err := e.Apps.Get(ctx, in.AppID)
	if err != nil {
		return nil, fmt.Errorf("runtime: lookup app %q: %w", in.AppID, err)
	}
	if app == nil || app.Definition == nil {
		return nil, fmt.Errorf("runtime: app %q has no Definition", in.AppID)
	}
	if app.Definition.Flow != nil && !in.SkipFlowEntry {
		return e.runFlow(ctx, app, in)
	}

	if len(app.Definition.Agents) == 0 {
		return nil, fmt.Errorf("runtime: app %q has no agents", in.AppID)
	}
	agent := resolveAgent(app.Definition, in.AgentID)
	if agent == nil {
		return nil, fmt.Errorf("runtime: app %q has no agent %q", in.AppID, in.AgentID)
	}

	state, err := e.Sessions.State(in.SessionID)
	if err != nil {
		return nil, fmt.Errorf("runtime: load session %q: %w", in.SessionID, err)
	}
	if state == nil {
		return nil, fmt.Errorf("runtime: session %q has no state", in.SessionID)
	}
	preSnap := state.Snapshot()

	e.materializeAttachments(ctx, preSnap)

	agent = applyEntryAgent(app.Definition, agent, in.AgentID, preSnap.EntryAgent)

	if ovr := e.modelOverrideFor(in.SessionID, agent.ID, preSnap.ModelOverrides); ovr != "" {
		ag := *agent
		ag.Brain.Model = ovr

		if pov := e.providerOverrideFor(in.SessionID, agent.ID, preSnap.ProviderOverrides); pov != "" {
			ag.Brain.Provider = pov
		}

		if out := e.outputOverrideFor(in.SessionID, agent.ID, preSnap.OutputTokenOverrides); out > 0 {
			v := out
			ag.Brain.MaxTokens = &v
		}
		// Drop the yaml window of the PREVIOUS model — it must not stick
		// under a different override. Re-bind from session/gateway below.
		if ag.Brain.Context != nil {
			cc := *ag.Brain.Context
			cc.MaxTokens = 0
			ag.Brain.Context = &cc
		}
		agent = &ag
		if w := e.resolvedModelWindow(preSnap, agent.Brain); w > 0 {
			if agent.Brain.Context == nil {
				agent.Brain.Context = &schema.ContextConfig{MaxTokens: w}
			} else {
				cc := *agent.Brain.Context
				cc.MaxTokens = w
				agent.Brain.Context = &cc
			}
		}
	}

	if _, err := turn.RecoverInFlight(ctx, preSnap, e.Sessions); err != nil {
		return nil, fmt.Errorf("runtime: recover in-flight: %w", err)
	}

	pool := e.Pool
	if in.SubAgent && e.SubAgentPool != nil {
		pool = e.SubAgentPool
	}
	tr, err := turn.New(turn.Options{
		TraceParent: in.TraceParent,
		SessionID:   in.SessionID,
		AppID:       in.AppID,
		AgentID:     agent.ID,
		UserID:      in.UserID,
		UserJWT:     in.UserJWT,
		Pool:        pool,
		Sink:        e.Sessions,
		IDGen:       e.IDGen,
		Logger:      e.Logger,
	})
	if err != nil {
		return nil, fmt.Errorf("runtime: new turn: %w", err)
	}
	if err := tr.Start(ctx); err != nil {
		return nil, fmt.Errorf("runtime: start turn: %w", err)
	}

	if preSnap.TurnCount <= 1 {
		ssRes := e.fireHook(ctx, in.AppID, agent, schema.HookEventSessionStart, hooks.Payload{
			AppID: in.AppID, SessionID: in.SessionID, UserID: in.UserID, TurnID: tr.ID,
		})
		e.applyInjections(ctx, in, tr, ssRes.Injects)
	}

	turnStartPayload := withTurnState(hooks.Payload{
		AppID: in.AppID, SessionID: in.SessionID, UserID: in.UserID, TurnID: tr.ID,
	}, e.computeHookMetrics(state.Snapshot(), agent, "", 0))
	turnStartRes := e.fireHook(ctx, in.AppID, agent, schema.HookEventTurnStart, turnStartPayload)
	e.applyInjections(ctx, in, tr, turnStartRes.Injects)

	e.injectBackgroundNotifications(ctx, in, tr.ID)

	snap := state.Snapshot()

	res, endMetrics, runErr := e.runPhases(ctx, tr, app, agent, snap, in)
	if runErr != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if isCancellation(ctx, runErr) {
			reason := runErr.Error()
			if cause := context.Cause(ctx); cause != nil && cause != ctx.Err() {
				reason = cause.Error()
			} else if cerr := ctx.Err(); cerr != nil {
				reason = cerr.Error()
			}
			if errors.Is(context.Cause(ctx), ErrTurnSafetyCutoff) {
				e.persistInterruptedAssistant(tr, in,
					"[Turn stopped: no progress for the safety window — the task may be stuck (a tool that never returned, or a hung model call). Send another message to continue.]")
				e.emitTurnError(closeCtx, in, tr, context.Cause(ctx))
			}
			e.Logger.Warn("runtime: turn interrupted before completion",
				slog.String("turn_id", tr.ID),
				slog.String("session_id", in.SessionID),
				slog.String("app_id", in.AppID),
				slog.String("reason", reason),
				slog.Any("cause", context.Cause(ctx)))
			if closeErr := tr.Interrupt(closeCtx, reason); closeErr != nil {
				e.Logger.Warn("runtime: tr.Interrupt emit error",
					slog.String("turn_id", tr.ID),
					slog.String("err", closeErr.Error()))
			}
			return nil, runErr
		}
		e.emitTurnError(closeCtx, in, tr, runErr)
		if closeErr := tr.Fail(closeCtx, runErr); closeErr != nil {
			e.Logger.Warn("runtime: tr.Fail emit error",
				slog.String("turn_id", tr.ID),
				slog.String("err", closeErr.Error()))
		}
		errRes := e.fireHook(closeCtx, in.AppID, agent, schema.HookEventError, hooks.Payload{
			AppID: in.AppID, SessionID: in.SessionID, UserID: in.UserID,
			TurnID: tr.ID, ErrorType: runErr.Error(),
		})
		e.applyInjections(closeCtx, in, tr, errRes.Injects)
		return nil, runErr
	}
	if err := tr.CloseDone(ctx); err != nil {
		e.Logger.Warn("runtime: tr.CloseDone emit error",
			slog.String("turn_id", tr.ID),
			slog.String("err", err.Error()))
	}
	turnEndRes := e.fireHook(ctx, in.AppID, agent, schema.HookEventTurnEnd, withTurnState(hooks.Payload{
		AppID: in.AppID, SessionID: in.SessionID, UserID: in.UserID, TurnID: tr.ID,
	}, endMetrics))
	e.applyInjections(ctx, in, tr, turnEndRes.Injects)
	res.TurnID = tr.ID
	return res, nil
}

func (e *Engine) runPhases(
	ctx context.Context,
	tr *turn.Turn,
	app *appmgr.RuntimeApp,
	agent *schema.Agent,
	snap sessionstore.SessionSnapshot,
	in TurnInput,
) (*TurnResult, hooks.Payload, error) {
	ctx = llm.WithUserJWT(ctx, in.UserJWT)
	ctx = decision.WithCaller(ctx, decision.Caller{AppID: in.AppID, SessionID: in.SessionID, AgentID: agentRunID(in.AgentRunID, agent.ID)})
	if e.ModelWindowWarm != nil && in.UserJWT != "" {
		e.ModelWindowWarm(in.UserJWT, agent.Brain.Model)
	}
	if err := tr.TransitionTo(ctx, turn.PhaseLoading); err != nil {
		return nil, hooks.Payload{}, fmt.Errorf("runtime: phase loading: %w", err)
	}

	var (
		systemPrompt string
		reachable    []llm.ToolSpec
		tools        []llm.ToolSpec
	)
	if e.Context != nil {
		appName := ""
		appVersion := ""
		if app != nil {
			if app.Definition != nil {
				appName = app.Definition.App.Name
				appVersion = app.Definition.App.Version
			}
			if appName == "" && app.Meta != nil {
				appName = app.Meta.AppID
			}
		}
		memEnabled := appMemoryEnabled(app)
		agentEnabled := appAgentSpawnEnabled(app)
		var memView *prompt.WorkingMemoryView
		if memEnabled {
			memView = workingMemoryView(snap)
		}
		callAppEnabled, askUserWired, useSkillWired, agentMsgWired := false, false, false, false
		if pa, ok := e.Dispatcher.(primitiveAvailability); ok {
			callAppEnabled = pa.CallAppWired()
			askUserWired = pa.AskUserWired()
			useSkillWired = pa.UseSkillWired()
			agentMsgWired = pa.AgentMsgWired()
		}
		ctxRes, err := e.Context.BuildFor(ctx, ContextRequest{
			App:                      app,
			Agent:                    agent,
			AppName:                  appName,
			AppVersion:               appVersion,
			UserID:                   in.UserID,
			Focus:                    in.Focus,
			UsedTools:                usedToolsInList(snap, appRuntime(app), agent),
			MemoryEnabled:            memEnabled,
			HistoryEnabled:           e.HistoryRecall,
			AgentEnabled:             agentEnabled,
			CallAppEnabled:           callAppEnabled,
			AskUserEnabled:           askUserWired && appGrantsAskUser(app),
			UseSkillEnabled:          useSkillWired && appHasSkills(app, agent),
			AgentMsgEnabled:          agentMsgWired && appGrantsAgentMsg(app),
			RequestConnectionEnabled: askUserWired && appGrantsToolByName(app, "request_connection"),
			RequestSecretEnabled:     askUserWired && appGrantsToolByName(app, "request_secret"),
			ReportProblemEnabled:     appGrantsToolByName(app, "report_problem"),
			Memory:                   memView,
			ConnectorApps:            e.connectorScopes(in.SessionID),
			ExtraModules:             e.sessionModules(in.SessionID),
		})
		if err != nil {
			return nil, hooks.Payload{}, fmt.Errorf("runtime: context_builder: %w", err)
		}
		systemPrompt = ctxRes.SystemPrompt
		tools = ctxRes.Tools
		reachable = ctxRes.Reachable
		e.reportUnknownFocus(in, ctxRes.UnknownFocus)
	} else {
		systemPrompt = agent.SystemPrompt
		if systemPrompt == "" {
			systemPrompt = agent.Prompt
		}
		tools = e.tools().ToolsForAgent(agent)
	}
	blocks := promptBlocks{}
	blocks.add(systemPrompt)

	mwPipe := e.middlewareFor(app)

	// Counted before the mode filter runs: applyTurnMode replaces the slice with
	// what the active mode allows, and an empty result there means "blocked by
	// the mode", not "this app has no tools".
	agentHasTools := len(tools) > 0

	modeAgentID := ""
	if agent != nil {
		modeAgentID = agent.ID
	}
	// Complete tool surface, captured BEFORE the mode filter reduces `tools` in
	// place. Needed to re-derive tools when the agent switches to a
	// less-restrictive mode mid-turn (a filter can't add back what it removed).
	fullTools := append([]llm.ToolSpec(nil), tools...)
	modeGate, modeMaxTurns, modeTimeout, modePrompt := e.applyTurnMode(ctx, tr, app, in, modeAgentID, &snap, &tools)
	// The mode now in effect. After applyTurnMode, snap.ActiveMode equals the
	// applied mode (it re-reads the snapshot after any switch it injects), so
	// this is the baseline the loop compares against to detect a mid-turn switch.
	appliedMode := snap.ActiveMode

	if modePrompt != "" {
		blocks.add(modePrompt)
	}
	if modeTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, time.Duration(modeTimeout*float64(time.Second)), errModeTimeout)
		defer cancel()
	}

	if e.PathPolicies != nil {
		if pp, ok := e.PathPolicies.PathPolicyFor(in.AppID, in.SessionID); ok && pp.HasWorkdir() {
			// The absolute path is deliberately absent: an agent that has it
			// will eventually say it, and on a public app that hands out the
			// server's layout. Nothing needs it — every tool takes paths
			// relative to the root and resolves them itself.
			block := "# Working directory\n" +
				"Every file path you use is relative to your working directory — `index.html`, `./index.html`, and `src/App.tsx` all work, and a leading `./` is always fine. You can only read and write inside it; anything outside is denied.\n" +
				"You do NOT know where this directory sits on the machine and must never write an absolute path. Even when a shell command prints an absolute path (pwd, ls, a build log), keep addressing files by their path relative to the working directory — never copy that absolute path back into a tool call."
			blocks.add(block)
			if projCaps := loadProjectCaps(pp.Root()); projCaps != nil {
				ctx = WithProjectCaps(ctx, projCaps)
			}
		}
	}

	contextExtra := snap.ContextExtra
	if e.ChannelBriefing != nil && in.SessionID != "" {
		if fresh, ok := e.ChannelBriefing(in.SessionID); ok {
			contextExtra = fresh
		}
	}
	if contextExtra != "" {
		blocks.add(contextExtra)
	}

	stableContext, turnContext := e.contextSections(in, agent, app, snap)
	blocks.add(stableContext)

	if in.Template != "" && app.Definition != nil {
		for i := range app.Definition.Templates {
			if app.Definition.Templates[i].ID != in.Template {
				continue
			}
			if tp := strings.TrimSpace(app.Definition.Templates[i].SystemPrompt); tp != "" {
				block := "# Active starter template: " + app.Definition.Templates[i].Name + "\n" + tp
				blocks.add(block)
			}
			break
		}
	}

	var (
		apiKey  string
		baseURL string
	)
	if app.Meta != nil && app.Meta.BYOK {

		var resolved bool
		apiKey, baseURL, resolved = e.resolveByokAuth(ctx, agent.Brain, in.AppID, in.UserID)
		// Without a key the call goes out unauthenticated and comes back a bare
		// "provider API error (status 401)", which reads as an expired TideRT
		// session and sends the user to log in again. A base_url alone does not
		// save it. Say what is actually missing instead.
		if !resolved && apiKey == "" {
			if key := appSecretName(agent.Brain); key != "" {
				return nil, hooks.Payload{}, fmt.Errorf(
					"runtime: the model key %s is not set for this app; set it with: tide secret set %s %s",
					key, in.AppID, key)
			}
			return nil, hooks.Payload{}, fmt.Errorf(
				"runtime: this app uses your own keys but you have no %s credential — add one in Settings › Credentials, or turn BYOK off for this app",
				agent.Brain.Provider)
		}
	}

	if err := tr.TransitionTo(ctx, turn.PhaseRunning); err != nil {
		return nil, hooks.Payload{}, fmt.Errorf("runtime: phase running: %w", err)
	}

	maxIter := e.MaxToolIterations
	if maxIter <= 0 {
		maxIter = defaultMaxToolIterations
	}
	if agent.MaxToolIterations != nil && *agent.MaxToolIterations > 0 {
		maxIter = *agent.MaxToolIterations
	}
	if modeMaxTurns > 0 && modeMaxTurns < maxIter {
		maxIter = modeMaxTurns
	}
	maxStopHold := resolveMaxStopVetoes(app.Definition.Runtime)

	e.injectSkillDirective(ctx, in, tr.ID, &snap)
	e.injectTemplateDirective(ctx, in, tr.ID, app, &snap)
	systemPrompt = blocks.text()
	systemPrompt = e.expandBusinessVars(in.SessionID, agent, systemPrompt)
	turnContext = turnContextBlock(e.expandBusinessVars(in.SessionID, agent, turnContext))
	if agent.Brain.Kind == "image" || agent.Brain.Kind == "video" {
		turnContext = "" // the user's message is the whole prompt of the picture
	}
	if e.LanguageNote != nil && in.SessionID != "" {
		if note := e.LanguageNote(in.SessionID); note != "" {
			systemPrompt = strings.TrimRight(systemPrompt, "\n") + "\n\n" + note
		}
	}

	var (
		lastSeq       uint64
		lastContent   string
		lastModel     string
		usage         llm.Usage
		turnUsage     llm.Usage
		toolCallsUsed int
		finalAnswer   bool
		stopVetoes    int
		emptyNudged   bool
	)

	convOpts := adapter.Options{
		LoadBlob:   e.loadBlob,
		Report:     &slogReporter{log: e.Logger},
		ExtractDoc: docextract.ExtractNow,
	}
	if v := agent.Brain.Vision; v != nil && !*v {
		convOpts.ImageToText = docextract.OCRNow
	}
	convOpts.NoWorkdir = strings.TrimSpace(snap.Workdir) == ""
	conv := adapter.NewConverter(convOpts)
	var mainCompactCtx *schema.ContextConfig
	if ma := resolveAgent(app.Definition, ""); ma != nil {
		mainCompactCtx = ma.Brain.Context
	}
	compactPol := resolveAutoCompact(app.Definition.Runtime, mainCompactCtx, agent.Brain.Context)
	guardKeep := compactPol.keep
	pressure := 0
	var toolsMemo toolsPiece
	injCount := 0
	promoted := 0 // tools found by search this turn and now offered directly (promoteFound)
	var idle idleSearches
	maxIdle := schema.MaxIdleSearchesOf(appRuntime(app), agent)
	// heldOpen says whether a stop hook keeps a turn that is about to end.
	heldOpen := func(content string) bool {
		if stopVetoes >= maxStopHold {
			e.Logger.Warn("runtime: stop-veto cap reached; ending turn",
				slog.String("session_id", in.SessionID),
				slog.Int("cap", maxStopHold))
			return false
		}
		stopRes := e.fireHook(ctx, in.AppID, agent, schema.HookEventStop,
			withTurnState(hooks.Payload{
				AppID: in.AppID, SessionID: in.SessionID, UserID: in.UserID, TurnID: tr.ID,
			}, e.computeHookMetrics(snap, agent, content, toolCallsUsed)))
		if stopRes.Gate == nil || stopRes.Gate.Allow {
			return false
		}
		stopVetoes++
		if len(stopRes.Injects) > 0 {
			e.applyInjections(ctx, in, tr, stopRes.Injects)
		} else if r := strings.TrimSpace(stopRes.Gate.Reason); r != "" {
			e.injectSystemDirective(ctx, in, tr.ID,
				wrapRuntimeDirective("stop", "critical", r),
				DirectiveHookInject, map[string]any{"hook": "stop"}, nil)
		}
		if st, sErr := e.Sessions.State(in.SessionID); sErr == nil && st != nil {
			snap = st.Snapshot()
		}
		e.Logger.Info("runtime: stop hook held the turn open",
			slog.String("session_id", in.SessionID),
			slog.Int("veto", stopVetoes))
		return true
	}
	for iter := 0; iter < maxIter; iter++ {
		if err := ctx.Err(); err != nil {
			return nil, hooks.Payload{}, fmt.Errorf("runtime: turn cancelled at iter %d: %w", iter, err)
		}
		tr.StepID = fmt.Sprintf("%s:s%d", tr.ID, iter)
		PingTurnKeepalive(ctx)

		if e.DrainMidTurnInject != nil && e.DrainMidTurnInject(ctx, in.SessionID, in.AppID) {
			if st, sErr := e.Sessions.State(in.SessionID); sErr == nil && st != nil {
				snap = st.Snapshot()
				// A file sent while the agent works lands in attachments/ now,
				// not at the next turn.
				e.materializeAttachments(ctx, snap)
			}

			injCount++
			tr.SegmentID = fmt.Sprintf("%s#i%d", tr.ID, injCount)
		}

		pp, perr := e.preparePrompt(ctx, in, agent, &snap, promptInput{conv: conv, systemPrompt: systemPrompt, turnContext: turnContext, tools: tools,
			toolsMemo: &toolsMemo, guard: true, pol: compactPol, keep: &guardKeep, pressure: &pressure})
		if perr != nil {
			return nil, hooks.Payload{}, perr
		}
		msgs := pp.msgs

		req := &llm.ChatRequest{
			BYOK:        app.Meta != nil && app.Meta.BYOK,
			Attribution: agent.Brain.Attribution != nil && *agent.Brain.Attribution,
			Provider:    agent.Brain.Provider,
			Model:       agent.Brain.Model,
			APIKey:      apiKey,
			BaseURL:     baseURL,
			UserJWT:     in.UserJWT,
			Messages:    msgs,
			Tools:       tools,

			ExtraBody: extraBody(agent.Brain),

			AppID:         in.AppID,
			SessionID:     in.SessionID,
			UserID:        in.UserID,
			AgentID:       agentRunID(in.AgentRunID, agent.ID),
			AgentRole:     agent.Role,
			CorrelationID: tr.StepID,
			TraceParent:   traceid.TraceParent(in.SessionID, tr.ID, in.TraceParent),
		}
		e.recordContextParts(in.SessionID, tools, systemPrompt, turnContext)
		if agent.Brain.Temperature != nil {
			req.Temperature = agent.Brain.Temperature
		}
		if agent.Brain.MaxTokens != nil {
			req.MaxTokens = agent.Brain.MaxTokens
		} else {
			// No per-request output cap defined (the app's brain didn't set one and
			// the gateway published no max_output for this model — every GLM/Kimi on
			// Cloudflare). Send an explicit default instead of nothing: otherwise the
			// provider applies its OWN (often low) default and truncates long
			// tool-call arguments — a big file being written, a 700-line script — at a
			// fixed ceiling ("tronqué toujours au même endroit"). 64k is generous for
			// any single turn and safe for the large-context models this hits.
			v := defaultMaxOutputTokens
			req.MaxTokens = &v
		}
		pp.clampOutput(req)
		if agent.Brain.TopP != nil {
			req.TopP = agent.Brain.TopP
		}
		if agent.Brain.Backend != "" {
			req.Backend = string(agent.Brain.Backend)
		}
		if agent.Brain.Timeout != nil && *agent.Brain.Timeout > 0 {
			req.Timeout = time.Duration(*agent.Brain.Timeout * float64(time.Second))
		}
		if eff := e.resolveReasoningEffort(in.SessionID, agent.ID, agent.Brain.ReasoningEffort); eff != "" {
			req.ReasoningEffort = eff
		}

		var (
			mctx           *ports.MiddlewareContext
			shortCircuited bool
			resp           *llm.ChatResponse
		)
		if mwPipe != nil {
			mctx = buildMiddlewareContext(agent, in, iter, systemPrompt, req.Messages)
			scResp, sc, mwErr := mwPipe.Before(ctx, mctx)
			if mwErr != nil {
				return nil, hooks.Payload{}, fmt.Errorf("runtime: middleware before (iter %d): %w", iter, mwErr)
			}
			applyMiddlewareContext(req.Messages, mctx, systemPrompt)
			if sc {
				shortCircuited = true
				resp = &llm.ChatResponse{Content: scResp, Model: "middleware"}
			}
		}

		req.Messages = withTurnContext(req.Messages, turnContext)

		if !shortCircuited {
			var r *llm.ChatResponse
			var err error
			isMediaAgent := agent.Brain.Kind == "image" || agent.Brain.Kind == "video"
			baseStepID := tr.StepID
			usingFallback := false
			refusals := 0
			for retries := 0; ; {
				if isMediaAgent {
					r, err = e.generateMedia(ctx, in, agent, req)
				} else {
					r, err = e.chatOrStream(ctx, tr, in, req)
				}
				if err != nil && !isMediaAgent && refusals < maxRefusals && (r == nil || strings.TrimSpace(r.Content) == "") && contextcompact.IsContextOverflow(err) {
					refusals++
					e.refused(ctx, in, agent, &snap, pp, req, err, refusals, usingFallback, compactPol)
					if pressure < maxContextPressure {
						pressure++
					}
					npp, nerr := e.preparePrompt(ctx, in, agent, &snap, promptInput{conv: conv, systemPrompt: systemPrompt, turnContext: turnContext, tools: req.Tools,
						toolsMemo: &toolsMemo, keep: &guardKeep, pressure: &pressure})
					if nerr != nil {
						return nil, hooks.Payload{}, nerr
					}
					pp = npp
					req.Messages = npp.msgs
					npp.clampOutput(req)
					if mwPipe != nil {
						mctx = buildMiddlewareContext(agent, in, iter, systemPrompt, req.Messages)
						scResp, sc, mwErr := mwPipe.Before(ctx, mctx)
						if mwErr != nil {
							return nil, hooks.Payload{}, fmt.Errorf("runtime: middleware before (iter %d): %w", iter, mwErr)
						}
						applyMiddlewareContext(req.Messages, mctx, systemPrompt)
						if sc {
							r, err = &llm.ChatResponse{Content: scResp, Model: "middleware"}, nil
							break
						}
					}
					req.Messages = withTurnContext(req.Messages, turnContext)
					tr.StepID = fmt.Sprintf("%s:c%d", baseStepID, refusals)
					continue
				}
				if err != nil && !usingFallback && agent.Brain.Fallback != nil && fallbackWorthy(errclass.Classify(err).Category, retries) {
					usingFallback = true
					e.applyBrainFallback(ctx, in, tr, agent, req, app.Meta != nil && app.Meta.BYOK, err)
					continue
				}
				if err == nil || retries >= MaxTurnRetries || !transientRetryable(err, r) {
					break
				}
				retries++
				delay := turnRetryBackoff(retries)
				e.emitTurnRetry(in, tr, err, retries, delay)
				PingTurnKeepalive(ctx)
				select {
				case <-ctx.Done():
				case <-time.After(delay):
				}
				if ctx.Err() != nil {
					err = ctx.Err()
					break
				}
				tr.StepID = fmt.Sprintf("%s:r%d", baseStepID, retries)
			}
			if err != nil {
				if r != nil && strings.TrimSpace(r.Content) != "" {
					e.persistInterruptedAssistant(tr, in,
						r.Content+interruptMarker(err))
				}
				return nil, hooks.Payload{}, fmt.Errorf("runtime: llm chat (iter %d): %w", iter, err)
			}
			if r == nil {
				return nil, hooks.Payload{}, fmt.Errorf("runtime: llm returned nil response (iter %d)", iter)
			}
			resp = r
		}

		if e.ResponseNormalizer != nil {
			e.ResponseNormalizer(resp)
		}

		if clean, reasoning := splitInlineReasoning(resp.Content); reasoning != "" {
			resp.Content = clean
			if resp.ReasoningContent == "" {
				resp.ReasoningContent = reasoning
			} else {
				resp.ReasoningContent = resp.ReasoningContent + "\n" + reasoning
			}
		}

		if mwPipe != nil {
			out, mwErr := mwPipe.After(ctx, mctx, resp.Content, toPortsToolCalls(resp.ToolCalls))
			if mwErr != nil {
				return nil, hooks.Payload{}, fmt.Errorf("runtime: middleware after (iter %d): %w", iter, mwErr)
			}
			resp.Content = out
		}

		canonicalizeToolCallNames(resp.ToolCalls, tools)
		matchArgumentTypes(resp.ToolCalls, tools, reachable)

		if stopVetoes > 0 && len(resp.ToolCalls) == 0 && strings.TrimSpace(resp.Content) == "" {
			finalAnswer = true
			break
		}

		if replyOnlyInReasoning(resp) && !emptyNudged && iter+1 < maxIter {
			emptyNudged = true
			e.injectSystemDirective(ctx, in, tr.ID,
				wrapRuntimeDirective("empty_reply", "high", emptyReplyNudge),
				DirectiveOther, map[string]any{"reason": "empty_reply"}, nil)
			if st, sErr := e.Sessions.State(in.SessionID); sErr == nil && st != nil {
				snap = st.Snapshot()
			}
			e.Logger.Info("runtime: reply was empty with reasoning, asking once for a visible answer",
				slog.String("session_id", in.SessionID))
			continue
		}

		seq, err := e.persistAssistantStep(ctx, tr, in, resp)
		if err != nil {
			return nil, hooks.Payload{}, err
		}
		lastSeq = seq
		lastContent = resp.Content
		lastModel = resp.Model
		usage = resp.Usage
		turnUsage = turnUsage.Plus(resp.Usage)
		if pp.ledger != nil && req.Model == agent.Brain.Model {
			pp.ledger.learn(pp.measure, resp.Usage.PromptTokens)
		}

		if len(resp.ToolCalls) == 0 {
			if heldOpen(resp.Content) {
				continue
			}
			finalAnswer = true
			break
		}

		e.persistToolCallEvents(ctx, tr, in, resp.ToolCalls)

		toolCallsUsed += len(resp.ToolCalls)
		metrics := e.computeHookMetrics(snap, agent, resp.Content, toolCallsUsed)

		readable := canReadSpilledFiles(tools, reachable)
		batch := e.newToolBatch(tr, in, resp.ToolCalls, readable)
		dispatchCtx := WithOfferedTools(withToolBatch(ctx, batch), tools)
		if maxIdle > 0 && idle.count >= maxIdle {
			dispatchCtx = WithSearchesStopped(dispatchCtx, idle.count)
		}
		outcomes := e.dispatchToolsParallel(dispatchCtx, tr, in, app, agent, resp.ToolCalls, metrics, modeGate)
		if maxIdle > 0 {
			idle.step(resp.ToolCalls, outcomes)
		}
		if !agentHasTools {
			explainNoToolsDeclared(outcomes, resp.ToolCalls)
		}

		PingTurnKeepalive(ctx)

		if err := e.persistToolResults(ctx, tr, in, resp.ToolCalls, outcomes, readable, batch.savedSet()); err != nil {
			return nil, hooks.Payload{}, err
		}

		if st, sErr := e.Sessions.State(in.SessionID); sErr == nil && st != nil {
			snap = st.Snapshot()
		}

		if toolEndsTurn(outcomes) && !heldOpen(resp.Content) {
			finalAnswer = true
			break
		}

		// Mid-turn mode switch: the agent may have called change_mode during the
		// dispatch above, which emitted a mode_switch event now reflected in the
		// snapshot. If the active mode actually changed, re-derive the tool
		// surface + guard from the FULL list so the NEXT iteration of THIS turn
		// runs under the new mode. Guarded by the mode actually changing, so a
		// turn with no switch is byte-for-byte unchanged. (The system prompt is
		// intentionally left as-is here - the change_mode result already handed
		// the agent the new mode's instructions, and the next turn re-injects the
		// mode prompt cleanly; rebuilding it mid-loop would risk double-appending
		// the behavior/context blocks.)
		// With tool_focus.add_used: at_compaction the list stays as it is for the whole turn: a found tool is called through
		// execute_tool, and the provider's cache of the conversation is not lost at the next step.
		if promotesFoundTools(app, agent) {
			tools, promoted = promoteFound(tools, reachable, resp.ToolCalls, outcomes, promoted)
		}
		if snap.ActiveMode != "" && snap.ActiveMode != appliedMode {
			if nt, ng, okm := e.modePartition(app, in, modeAgentID, snap.ActiveMode, fullTools); okm {
				tools = nt
				modeGate = ng
				appliedMode = snap.ActiveMode
				e.Logger.Info("runtime: mode switched mid-turn",
					slog.String("session_id", in.SessionID),
					slog.String("app_id", in.AppID),
					slog.String("mode", snap.ActiveMode))
			}
		}
	}

	if !finalAnswer {
		note := fmt.Sprintf("[Turn stopped after %d tool steps without finishing — the task may be incomplete. Send another message to continue. (An app can raise agents[].max_tool_iterations.)]", maxIter)
		if strings.TrimSpace(lastContent) != "" {
			note = lastContent + "\n\n" + note
		}
		tr.StepID = fmt.Sprintf("%s:s%d", tr.ID, maxIter)
		if seq, perr := e.persistAssistantStep(ctx, tr, in, &llm.ChatResponse{Content: note}); perr == nil {
			lastSeq = seq
		}
		lastContent = note
		e.Logger.Warn("runtime: turn hit tool-iteration limit",
			slog.String("session_id", in.SessionID),
			slog.String("app_id", in.AppID),
			slog.Int("max_iter", maxIter))
	}

	if err := tr.TransitionTo(ctx, turn.PhasePersisting); err != nil {
		return nil, hooks.Payload{}, fmt.Errorf("runtime: phase persisting: %w", err)
	}

	e.Logger.Info("runtime: turn complete",
		slog.String("turn_id", tr.ID),
		slog.String("app_id", in.AppID),
		slog.String("session_id", in.SessionID),
		slog.String("model", lastModel),
		slog.Int("tokens_in", turnUsage.PromptTokens),
		slog.Int("tokens_out", turnUsage.CompletionTokens),
		slog.Int("cache_read", turnUsage.CacheReadTokens),
		slog.Uint64("seq", lastSeq),
	)
	e.emitTokenUsage(ctx, in, tr.ID, turnUsage, usage)
	e.settleContext(in.SessionID)
	if e.PrepareSummary != nil {
		e.PrepareSummary(in.SessionID, llm.UserJWTFromContext(ctx))
	}
	endMetrics := e.computeHookMetrics(snap, agent, lastContent, toolCallsUsed)
	return &TurnResult{Seq: lastSeq, Content: lastContent}, endMetrics, nil
}

func (e *Engine) touchContext(sessionID string) {
	if e.ContextTouch != nil {
		e.ContextTouch(sessionID)
	}
}

func (e *Engine) settleContext(sessionID string) {
	if e.ContextSettle != nil {
		e.ContextSettle(sessionID)
		return
	}
	e.touchContext(sessionID)
}

func (e *Engine) PreWarmSession(sessionID, appID string) {
	if e.Apps == nil || e.Context == nil || e.ContextRecordParts == nil {
		return
	}
	app, err := e.Apps.Get(context.Background(), appID)
	if err != nil || app == nil || app.Definition == nil || len(app.Definition.Agents) == 0 {
		return
	}
	agent := &app.Definition.Agents[0]
	if app.Definition.Runtime != nil && app.Definition.Runtime.EntryAgent != "" {
		for i := range app.Definition.Agents {
			if app.Definition.Agents[i].ID == app.Definition.Runtime.EntryAgent {
				agent = &app.Definition.Agents[i]
				break
			}
		}
	}
	res, err := e.Context.BuildFor(context.Background(), ContextRequest{
		App:     app,
		Agent:   agent,
		AppName: app.Definition.App.Name,
	})
	if err != nil || res.SystemPrompt == "" {
		return
	}
	brain := agent.Brain
	if e.Sessions != nil {
		if st, serr := e.Sessions.State(sessionID); serr == nil && st != nil {
			snap := st.Snapshot()
			if m := snap.ModelOverrides[agent.ID]; m != "" {
				brain.Model = m
			} else {
				for _, v := range snap.ModelOverrides {
					if v != "" {
						brain.Model = v
						break
					}
				}
			}
		}
	}
	e.rememberParts(sessionID, brain, res.SystemPrompt, res.Tools)
	e.recordContextParts(sessionID, res.Tools, res.SystemPrompt)
}

type promptBlocks []string

func (p *promptBlocks) add(block string) {
	if block != "" {
		*p = append(*p, block)
	}
}

func (p promptBlocks) text() string {
	return strings.Join(p, "\n\n")
}

func (e *Engine) recordContextParts(sessionID string, tools []llm.ToolSpec, system ...string) {
	if e.ContextRecordParts == nil {
		return
	}
	var sys []string
	for _, text := range system {
		if text != "" {
			sys = append(sys, text)
		}
	}
	e.ContextRecordParts(sessionID, sys, tools)
}

// learnModelWindow records, for this session, the context window a provider
// stated when it refused a request as too long: a model the gateway does not
// list (or with no gateway at all) then gets compacted to fit like any other.
func (e *Engine) learnModelWindow(ctx context.Context, in TurnInput, agent *schema.Agent, model string, window int) {
	if e.Sessions == nil {
		return
	}
	if model == "" {
		model = agent.Brain.Model
	}
	if _, err := e.Sessions.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventModelChanged,
		SessionID: in.SessionID,
		AppID:     in.AppID,
		UserID:    in.UserID,
		Meta:      &sessionstore.MetaPayload{Model: model, AgentID: agent.ID, MaxContextTokens: window, WindowOnly: true},
	}); err != nil && e.Logger != nil {
		e.Logger.Warn("runtime: recording the model's context window failed", "session_id", in.SessionID, "err", err.Error())
	}
}

func (e *Engine) resolvedModelWindow(snap sessionstore.SessionSnapshot, brain schema.Brain) int {
	gw := 0
	if e.ModelWindowLookup != nil {
		gw = e.ModelWindowLookup(brain.Model)
	}
	brainMax := 0
	if brain.Context != nil {
		brainMax = brain.Context.MaxTokens
	}
	return contextsvc.PickWindow(brain.Model, snap.EntryModelWindow, gw, brainMax, e.runtimeMaxTokens(snap.AppID))
}

func (e *Engine) freshContextView(sessionID string, snap sessionstore.SessionSnapshot, brain schema.Brain) contextsvc.ContextView {
	resolveGW := func() int {
		if e.ModelWindowLookup != nil {
			if gw := e.ModelWindowLookup(brain.Model); gw > 0 {
				return gw
			}
		}
		return 0
	}
	gw := resolveGW()
	if e.ContextLookup != nil {
		if cv, ok := e.ContextLookup(sessionID); ok && cv.Used > 0 {
			expected := contextsvc.ViewFromSnapshotWithRuntimeAndGateway(snap, brain, e.runtimeMaxTokens(snap.AppID), gw)
			if cv.Limit == expected.Limit && cv.WindowKnown == expected.WindowKnown {
				return cv
			}
		}
	}
	return contextsvc.ViewFromSnapshotWithRuntimeAndGateway(snap, brain, e.runtimeMaxTokens(snap.AppID), gw)
}

func (e *Engine) runtimeMaxTokens(appID string) int {
	if e.Apps == nil || appID == "" {
		return 0
	}
	rt, err := e.Apps.Get(context.Background(), appID)
	if err != nil || rt == nil || rt.Definition == nil || rt.Definition.Runtime == nil || rt.Definition.Runtime.Context == nil {
		return 0
	}
	return rt.Definition.Runtime.Context.MaxTokens
}

// msgTokenCap is the most tokens one message may hold in the model's window, 0 when the window is unknown.
func (e *Engine) msgTokenCap(sessionID string, snap sessionstore.SessionSnapshot, brain schema.Brain) int {
	cv := e.freshContextView(sessionID, snap, brain)
	if cv.Limit > 0 {
		if budget := cv.Limit - cv.System - cv.Tools - 256; budget > 256 {
			return budget
		}
	}
	return 0
}

// defaultMaxOutputTokens is the per-request output ceiling sent when neither the
// app's brain nor the gateway define one (notably every GLM/Kimi on Cloudflare,
// whose catalog rows carry no max_output). Without an explicit value the provider
// falls back to its own low default and truncates long tool-call arguments at a
// fixed point. 64k covers any single turn and is safe for the large-context
// models this default applies to.
const defaultMaxOutputTokens = 64000

func compactionCutoff(snap sessionstore.SessionSnapshot) uint64 {
	if snap.ContextCompaction == nil {
		return 0
	}
	return snap.ContextCompaction.CutoffSeq
}

const maxContextPressure = 3

func obsUnderPressure(p contextcompact.ObsParams, pressure int) contextcompact.ObsParams {
	if pressure <= 0 {
		return p
	}
	if pressure > maxContextPressure {
		pressure = maxContextPressure
	}
	p.KeepRecent = min(p.KeepRecent, maxContextPressure-pressure)
	p.MinChars = min(p.MinChars, 1000)
	p.HeadChars = min(p.HeadChars, 800>>(pressure-1))
	p.TailChars = min(p.TailChars, 300>>(pressure-1))
	// Under pressure the context must shrink now: no batching, no waiting for a pause.
	p.ClearBatch = 1
	p.IdleGap = 0
	return p
}

func (e *Engine) buildLLMMessages(ctx context.Context, conv *adapter.Converter, snap sessionstore.SessionSnapshot, systemPrompt, sessionID string, brain schema.Brain, pressure int) []llm.ChatMessage {
	return e.convertView(ctx, conv, snap, systemPrompt, sessionID, brain, e.viewMessages(snap, brain, pressure))
}

func (e *Engine) viewMessages(snap sessionstore.SessionSnapshot, brain schema.Brain, pressure int) []sessionstore.Message {
	viewMsgs := snap.Messages
	if cc := snap.ContextCompaction; cc != nil && cc.CutoffSeq > 0 {
		recap, _ := contextcompact.EffectiveSummary(snap)
		viewMsgs = contextcompact.ApplyViewPinned(snap.Messages, cc.CutoffSeq, recap, cc.PinnedSeqs)
	}
	if e.MicroCompactView {
		viewMsgs = contextcompact.MicroCompact(viewMsgs, obsUnderPressure(contextcompact.ObsParamsOf(brain.Context), pressure))
	}
	if brain.Vision != nil && !*brain.Vision {
		return viewMsgs
	}
	return keepRecentImages(viewMsgs, brain.MaxImagesPerTurn, attachments.Names(snap), strings.TrimSpace(snap.Workdir) != "")
}

func (e *Engine) convertView(ctx context.Context, conv *adapter.Converter, snap sessionstore.SessionSnapshot, systemPrompt, sessionID string, brain schema.Brain, viewMsgs []sessionstore.Message) []llm.ChatMessage {
	msgs := conv.Convert(ctx, viewMsgs)
	applyImagePolicy(msgs, brain)
	snipOversizedMessages(msgs, maxMessageBytes, e.msgTokenCap(sessionID, snap, brain), brain.Model)
	if systemPrompt != "" {
		msgs = append([]llm.ChatMessage{{Role: "system", Content: systemPrompt}}, msgs...)
	}
	return msgs
}

// applyImagePolicy enforces the three declared image knobs on Brain, none of
// which anything read before this: vision (strip images entirely for a
// model that can't see), max_images_per_turn (cap image count across THIS
// request - not a true per-turn count, since that needs turn boundaries this
// function doesn't have, but the common case of 0-1 new images per turn
// makes the two equivalent in practice), and image_detail (OpenAI's
// low/high/auto fidelity hint, forwarded per-image - see
// internal/infrastructure/llm/bifrost/content_blocks.go). Vision defaults to true when
// unset: this ran as "always send images" for every app until now, and an
// untouched checkbox must not silently start stripping them.
func applyImagePolicy(msgs []llm.ChatMessage, brain schema.Brain) {
	visionOK := brain.Vision == nil || *brain.Vision
	maxImages := brain.MaxImagesPerTurn
	detail := string(brain.ImageDetail)
	if visionOK && maxImages <= 0 && detail == "" {
		return
	}
	// From the end: the cap keeps the newest images, the one just sent first.
	kept := 0
	for mi := len(msgs) - 1; mi >= 0; mi-- {
		if len(msgs[mi].Parts) == 0 {
			continue
		}
		parts := msgs[mi].Parts
		drop := make([]bool, len(parts))
		for pi := len(parts) - 1; pi >= 0; pi-- {
			if parts[pi].Type != llm.ContentTypeImage {
				continue
			}
			if !visionOK || (maxImages > 0 && kept >= maxImages) {
				drop[pi] = true
				continue
			}
			kept++
			if detail != "" && parts[pi].Detail == "" {
				parts[pi].Detail = detail
			}
		}
		out := parts[:0]
		for pi, p := range parts {
			if !drop[pi] {
				out = append(out, p)
			}
		}
		msgs[mi].Parts = out
	}
}

type autoCompactPolicy struct {
	on        bool
	threshold float64
	keep      int
	strategy  string
}

func resolveAutoCompact(rt *schema.RuntimeBlock, mainCtx, brainCtx *schema.ContextConfig) autoCompactPolicy {
	p := autoCompactPolicy{on: true, strategy: contextcompact.StrategySummarize}
	var rc *schema.ContextConfig
	if rt != nil {
		rc = rt.Context
	}
	for _, cc := range []*schema.ContextConfig{rc, mainCtx, brainCtx} {
		if cc == nil {
			continue
		}
		if cc.AutoCompact != nil {
			p.on = *cc.AutoCompact
		}
		if cc.CompressionTrigger > 0 {
			p.threshold = cc.CompressionTrigger
		}
		if cc.KeepRecent > 0 {
			p.keep = cc.KeepRecent
		}
		if cc.Strategy != "" {
			p.strategy = string(cc.Strategy)
		}
	}
	if p.threshold == 0 {
		p.threshold = contextsvc.DefaultCompactionThreshold
	}
	return p
}

func compactionTriggerPoint(limit int, threshold float64) int {
	return contextsvc.CompactionTriggerPoint(limit, threshold)
}

var compactionOffWarned sync.Map

// warnCompactionOff says, once per app and model, that auto-compaction is on but cannot run: a context then grows until
// the provider refuses it, and nothing else would tell the operator why.
func (e *Engine) warnCompactionOff(appID, model, reason string) {
	if _, seen := compactionOffWarned.LoadOrStore(appID+"\x00"+model, true); seen {
		return
	}
	e.Logger.Error("runtime: auto-compaction is on but cannot run; contexts grow until the provider refuses them",
		"app_id", appID, "model", model, "reason", reason)
}

func (e *Engine) guardContextPressure(
	ctx context.Context, in TurnInput, agent *schema.Agent,
	snap *sessionstore.SessionSnapshot, pol autoCompactPolicy, keep *int, pressure *int, measured, stated int,
) bool {
	if !pol.on || pol.threshold <= 0 {
		return false
	}
	if e.Compactor == nil {
		e.warnCompactionOff(in.AppID, agent.Brain.Model, "no compactor is wired into the engine")
		return false
	}
	cv := e.freshContextView(in.SessionID, *snap, agent.Brain)
	if stated > 0 && (!cv.WindowKnown || cv.Limit <= 0 || promptCeiling(stated, agent.Brain) < cv.Limit) {
		cv.Limit, cv.WindowKnown = promptCeiling(stated, agent.Brain), true
	}
	if cv.Limit <= 0 || !cv.WindowKnown {
		e.warnCompactionOff(in.AppID, agent.Brain.Model, "the model's context window is unknown: the gateway's catalog does not list it and the agent declares no brain.context.max_tokens")
		return false
	}
	used := measured
	if used <= 0 {
		used = cv.Used
	}
	trigger := compactionTriggerPoint(cv.Limit, pol.threshold)
	if used < trigger {
		return false
	}
	// No user-message replay: the compactor caps the cutoff at the last user
	// message, so the current turn's instruction is never dropped from the view.
	// The turn resumes on the reduced context with NOTHING newly persisted — the
	// only thing the client sees is the compaction metadata marker, never a
	// spurious empty user bubble.
	k := contextcompact.KeepRecentOrDefault(*keep)
	cutoffBefore := compactionCutoff(*snap)
	cctx := contextcompact.WithCause(contextcompact.WithHotPath(ctx),
		contextcompact.Cause{Reason: contextcompact.CauseThreshold, Measured: used, Trigger: trigger, Limit: cv.Limit})
	if cerr := e.Compactor.CompactSession(cctx, in.SessionID, pol.strategy, k); cerr != nil {
		e.Logger.Warn("runtime: per-round context guard compaction failed (non-fatal)",
			slog.String("session_id", in.SessionID), slog.String("err", cerr.Error()))
		return false
	}
	if e.Sessions != nil {
		if st, serr := e.Sessions.State(in.SessionID); serr == nil && st != nil {
			*snap = st.Snapshot()
		}
	}
	if compactionCutoff(*snap) == cutoffBefore {
		if *pressure < maxContextPressure {
			*pressure++
		}
		e.Logger.Info("runtime: per-round context guard found nothing to compact; tool results of this turn are condensed harder",
			slog.String("session_id", in.SessionID),
			slog.Int("used", used), slog.Int("limit", cv.Limit),
			slog.Int("pressure", *pressure))
		return true
	}

	if nk := k / 2; nk >= 2 {
		*keep = nk
	} else {
		*keep = 2
	}
	e.touchContext(in.SessionID)
	e.Logger.Info("runtime: per-round context guard compacted",
		slog.String("session_id", in.SessionID),
		slog.Int("used", used), slog.Int("limit", cv.Limit),
		slog.Int("kept", k))
	return true
}

func (e *Engine) emitTokenUsage(ctx context.Context, in TurnInput, turnID string, usage, lastCall llm.Usage) {
	if usage.PromptTokens <= 0 && usage.CompletionTokens <= 0 {
		return
	}
	if e.Sessions == nil {
		return
	}
	_, err := e.Sessions.AppendDurable(ctx, sessionstore.Event{
		Type:          sessionstore.EventTokenUsage,
		SessionID:     in.SessionID,
		AppID:         in.AppID,
		UserID:        in.UserID,
		CorrelationID: turnID,
		Cost: &sessionstore.CostPayload{
			TokensIn:         int64(usage.PromptTokens),
			TokensOut:        int64(usage.CompletionTokens),
			ReasoningTokens:  int64(usage.ReasoningTokens),
			CacheReadTokens:  int64(usage.CacheReadTokens),
			CacheWriteTokens: int64(usage.CacheWriteTokens),
			ContextTokens:    int64(lastCall.PromptTokens + lastCall.CompletionTokens),
		},
	})
	if err != nil {
		e.Logger.Warn("runtime: persist token usage failed (non-fatal)",
			slog.String("session_id", in.SessionID),
			slog.String("err", err.Error()))
	}
}

func (e *Engine) persistAssistantStep(
	ctx context.Context, tr *turn.Turn, in TurnInput, resp *llm.ChatResponse,
) (uint64, error) {
	ev := sessionstore.Event{
		Type:          sessionstore.EventAssistantMessage,
		SessionID:     in.SessionID,
		AppID:         in.AppID,
		UserID:        in.UserID,
		CorrelationID: tr.Corr(),
		StepID:        tr.StepID,
		Message: &sessionstore.MessagePayload{
			Role:               "assistant",
			Content:            resp.Content,
			Parts:              e.buildAssistantParts(ctx, resp),
			Reasoning:          resp.ReasoningContent,
			ReasoningStartedAt: resp.ReasoningStartedAt,
			ReasoningEndedAt:   resp.ReasoningEndedAt,
		},
	}
	seq, err := e.Sessions.AppendDurable(ctx, ev)
	if err != nil {
		return 0, fmt.Errorf("runtime: persist assistant message: %w", err)
	}
	e.touchContext(in.SessionID)
	return seq, nil
}

func (e *Engine) emitTurnError(ctx context.Context, in TurnInput, tr *turn.Turn, cause error) {
	info := errclass.ForAudience(errclass.Classify(cause), in.UserID)
	retry := info.Retry
	ev := sessionstore.Event{
		Type:          sessionstore.EventError,
		SessionID:     in.SessionID,
		AppID:         in.AppID,
		UserID:        in.UserID,
		CorrelationID: tr.ID,
		Error: &sessionstore.ErrorPayload{
			Error:    info.Error,
			Message:  info.Error,
			Code:     info.Code,
			Category: info.Category,
			Detail:   info.Detail,
			Retry:    &retry,
			Source:   "turn",
		},
	}
	if _, err := e.Sessions.AppendDurable(ctx, ev); err != nil && e.Logger != nil {
		e.Logger.Warn("runtime: emit turn error event failed",
			slog.String("turn_id", tr.ID), slog.String("err", err.Error()))
	}
}

// 9 retries after the first attempt = 10 total attempts.
var MaxTurnRetries = 9

var TurnRetryBackoffCap = 30 * time.Second

func turnRetryBackoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	d := time.Second << (n - 1)
	if d > TurnRetryBackoffCap {
		d = TurnRetryBackoffCap
	}
	return d
}

func transientRetryable(err error, r *llm.ChatResponse) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if r != nil && strings.TrimSpace(r.Content) != "" {
		return false
	}
	return errclass.Classify(err).Retry
}

func (e *Engine) emitTurnRetry(in TurnInput, tr *turn.Turn, cause error, attempt int, delay time.Duration) {
	info := errclass.ForAudience(errclass.Classify(cause), in.UserID)
	if e.Logger != nil {
		e.Logger.Info("runtime: turn_retry",
			slog.String("turn_id", tr.ID), slog.Int("attempt", attempt+1),
			slog.Int("max", MaxTurnRetries+1), slog.Duration("next_delay", delay),
			slog.String("cause", cause.Error()))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ev := sessionstore.Event{
		Type:          sessionstore.EventTurnRetry,
		SessionID:     in.SessionID,
		AppID:         in.AppID,
		UserID:        in.UserID,
		CorrelationID: tr.Corr(),
		Retry: &sessionstore.RetryPayload{
			Attempt:   attempt + 1,
			Max:       MaxTurnRetries + 1,
			Message:   info.Error,
			Code:      info.Code,
			Category:  info.Category,
			RetryInMs: int(delay / time.Millisecond),
			AtUnixMs:  time.Now().UnixMilli(),
		},
	}
	if _, err := e.Sessions.AppendDurable(ctx, ev); err != nil && e.Logger != nil {
		e.Logger.Warn("runtime: emit turn_retry event failed",
			slog.String("turn_id", tr.ID), slog.String("err", err.Error()))
	}
}

func (e *Engine) modelOverrideFor(sessionID, agentID string, selfOverrides map[string]string) string {
	if i := strings.Index(sessionID, "::agent::"); i >= 0 {
		if st, err := e.Sessions.State(sessionID[:i]); err == nil && st != nil {
			return st.Snapshot().ModelOverrides[agentID]
		}
		return ""
	}
	return selfOverrides[agentID]
}

func (e *Engine) providerOverrideFor(sessionID, agentID string, selfOverrides map[string]string) string {
	if i := strings.Index(sessionID, "::agent::"); i >= 0 {
		if st, err := e.Sessions.State(sessionID[:i]); err == nil && st != nil {
			return st.Snapshot().ProviderOverrides[agentID]
		}
		return ""
	}
	return selfOverrides[agentID]
}

func (e *Engine) outputOverrideFor(sessionID, agentID string, selfOverrides map[string]int) int {
	if i := strings.Index(sessionID, "::agent::"); i >= 0 {
		if st, err := e.Sessions.State(sessionID[:i]); err == nil && st != nil {
			return st.Snapshot().OutputTokenOverrides[agentID]
		}
		return 0
	}
	return selfOverrides[agentID]
}

// resolveReasoningEffort: a live session override (set via the chat UI's
// per-turn reasoning picker) always wins; brainDefault (Brain.ReasoningEffort,
// declared in the app's own YAML) is only what a fresh session starts with.
func (e *Engine) resolveReasoningEffort(sessionID, agentID, brainDefault string) string {
	if eff := e.reasoningEffortFor(sessionID, agentID); eff != "" {
		return eff
	}
	return brainDefault
}

func (e *Engine) reasoningEffortFor(sessionID, agentID string) string {
	root := sessionID
	if i := strings.Index(sessionID, "::agent::"); i >= 0 {
		root = sessionID[:i]
	}
	if st, err := e.Sessions.State(root); err == nil && st != nil {
		snap := st.Snapshot()
		if ov := snap.EffortOverrides[agentID]; ov != "" {
			return ov
		}
		return snap.ReasoningEffort
	}
	return ""
}

func interruptMarker(cause error) string {
	reason := "generation was cut off before finishing"
	switch {
	case errors.Is(cause, context.Canceled):
		reason = "generation was stopped here on request"
	case errors.Is(cause, context.DeadlineExceeded):
		reason = "generation timed out before finishing"
	default:
		switch errclass.Classify(cause).Category {
		case "network":
			reason = "the connection to the model provider dropped mid-generation"
		case "rate_limit":
			reason = "the model provider rate-limited the request mid-generation"
		case "provider":
			reason = "the model provider returned an error mid-generation"
		}
	}
	// Wrap in a runtime directive: the model still reads it (to continue where it
	// was cut off), but the chat UI hides it like every other <tide-directive>.
	return "\n\n" + wrapRuntimeDirective("interrupted", "info",
		"Response interrupted before completion — "+reason+". Continue from this point if the task is unfinished.")
}

func (e *Engine) persistInterruptedAssistant(tr *turn.Turn, in TurnInput, content string) {
	saveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ev := sessionstore.Event{
		Type:          sessionstore.EventAssistantMessage,
		SessionID:     in.SessionID,
		AppID:         in.AppID,
		UserID:        in.UserID,
		CorrelationID: tr.Corr(),
		StepID:        tr.StepID,
		Message: &sessionstore.MessagePayload{
			Role:    "assistant",
			Content: content,
			Parts:   []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: content}},
		},
	}
	if _, err := e.Sessions.AppendDurable(saveCtx, ev); err != nil && e.Logger != nil {
		e.Logger.Warn("runtime: persist interrupted partial failed",
			slog.String("turn_id", tr.ID), slog.String("err", err.Error()))
	}
}

func canonicalizeToolCallNames(calls []llm.ChatToolCall, offered []llm.ToolSpec) {
	known := make([]string, 0, len(offered))
	alias := make(map[string]string, len(offered))
	singleWire := make(map[string]string, len(offered))
	addSingleWire := func(fqn string) {
		dot := strings.IndexByte(fqn, '.')
		if dot < 0 {
			return
		}
		w := fqn[:dot] + "_" + fqn[dot+1:]
		if prev, seen := singleWire[w]; seen && prev != fqn {
			singleWire[w] = ""
		} else {
			singleWire[w] = fqn
		}
	}
	for _, t := range offered {
		if t.Canonical != "" {
			alias[t.Name] = t.Canonical
			known = append(known, t.Canonical)
			addSingleWire(t.Canonical)
			continue
		}
		fqn := toolname.Canonicalize(t.Name)
		known = append(known, fqn)
		addSingleWire(fqn)
	}
	resolve := func(raw string) string {
		if canon, ok := alias[raw]; ok {
			return canon
		}
		name := toolname.ResolveAlias(toolname.Canonicalize(raw))
		name = toolname.QualifyBareName(name, known)
		if !strings.Contains(name, ".") {
			if fqn := singleWire[name]; fqn != "" {
				name = fqn
			}
		}
		// an offered tool's action under the prefix of execute_tool (« context_builder.current_page »): models in focused
		// mode mix the two. It reaches the tool when one alone has that action; otherwise the name is left as it came.
		for _, prefix := range []string{"context_builder.", "context_builder_"} {
			if action, ok := strings.CutPrefix(name, prefix); ok && !slices.Contains(known, name) {
				if q := toolname.QualifyBareName(action, known); q != action {
					name = q
				}
				break
			}
		}
		return name
	}
	for i := range calls {
		calls[i].Name = resolve(calls[i].Name)
		switch calls[i].Name {
		case "context_builder.run_parallel":
			for _, v := range calls[i].Arguments {
				items, _ := v.([]any)
				for _, it := range items {
					obj, ok := it.(map[string]any)
					if !ok {
						continue
					}
					for _, k := range []string{"tool", "name", "action", "tool_name"} {
						if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
							obj[k] = resolve(s)
							break
						}
					}
				}
			}
		case "context_builder.execute_tool":
			if s, ok := calls[i].Arguments["name"].(string); ok && s != "" {
				calls[i].Arguments["name"] = resolve(s)
			}
		}
	}
}

func buildMiddlewareContext(agent *schema.Agent, in TurnInput, turn int, systemPrompt string, msgs []llm.ChatMessage) *ports.MiddlewareContext {
	agentID := ""
	if agent != nil {
		agentID = agent.ID
	}
	pm := make([]ports.LLMMessage, len(msgs))
	for i := range msgs {
		pm[i] = ports.LLMMessage{Role: msgs[i].Role, Content: msgs[i].Content}
	}
	return &ports.MiddlewareContext{
		AgentID: agentID, SessionID: in.SessionID, UserID: in.UserID,
		Turn: turn, SystemPrompt: systemPrompt, Messages: pm, Metadata: map[string]any{},
	}
}

func applyMiddlewareContext(msgs []llm.ChatMessage, mctx *ports.MiddlewareContext, systemPrompt string) {
	n := len(msgs)
	if len(mctx.Messages) < n {
		n = len(mctx.Messages)
	}
	for i := 0; i < n; i++ {
		msgs[i].Content = mctx.Messages[i].Content
	}
	if systemPrompt != "" && len(msgs) > 0 && msgs[0].Role == "system" {
		msgs[0].Content = mctx.SystemPrompt
	}
}

func toPortsToolCalls(calls []llm.ChatToolCall) []ports.LLMToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]ports.LLMToolCall, len(calls))
	for i := range calls {
		args := ""
		if calls[i].Arguments != nil {
			if b, err := json.Marshal(calls[i].Arguments); err == nil {
				args = string(b)
			}
		}
		out[i] = ports.LLMToolCall{ID: calls[i].ID, Name: calls[i].Name, Arguments: args}
	}
	return out
}

func (e *Engine) persistToolCallEvents(
	ctx context.Context, tr *turn.Turn, in TurnInput, calls []llm.ChatToolCall,
) {
	if len(calls) == 0 {
		return
	}
	evs := make([]sessionstore.Event, len(calls))
	for i, tc := range calls {
		evs[i] = sessionstore.Event{
			Type:          sessionstore.EventToolCall,
			SessionID:     in.SessionID,
			AppID:         in.AppID,
			UserID:        in.UserID,
			CorrelationID: tr.Corr(),
			StepID:        tr.StepID,
			Tool: &sessionstore.ToolPayload{
				CallID:    tc.ID,
				Name:      tc.Name,
				Arguments: maps.Clone(tc.Arguments),
				Status:    "pending",
			},
		}
	}
	if batcher, ok := e.Sessions.(durableBatcher); ok {
		if _, err := batcher.AppendDurableBatch(ctx, evs); err != nil {
			e.Logger.Warn("runtime: persist tool_call events batch failed",
				slog.Int("count", len(calls)),
				slog.String("err", err.Error()))
		}
		return
	}
	for i := range evs {
		if _, err := e.Sessions.AppendDurable(ctx, evs[i]); err != nil {
			e.Logger.Warn("runtime: persist tool_call event failed",
				slog.String("call_id", calls[i].ID),
				slog.String("err", err.Error()))
		}
	}
}

func stripIntentArg(args map[string]any) map[string]any {
	if _, ok := args["intent"]; !ok {
		return args
	}
	clone := maps.Clone(args)
	delete(clone, "intent")
	return clone
}

func (e *Engine) dispatchToolsParallel(
	ctx context.Context, tr *turn.Turn, in TurnInput,
	app *appmgr.RuntimeApp, agent *schema.Agent,
	calls []llm.ChatToolCall, metrics hooks.Payload, gate *modeGuard,
) []ToolOutcome {
	ctx = withModeGuard(ctx, gate)
	if e.PathPolicies != nil {
		if pp, ok := e.PathPolicies.PathPolicyFor(in.AppID, in.SessionID); ok {
			ctx = workdir.WithPathPolicy(ctx, pp)
		}
	}
	outcomes := make([]ToolOutcome, len(calls))
	batch := toolBatchOf(ctx)
	batch.track(ctx, outcomes)
	var wg sync.WaitGroup
	wg.Add(len(calls))
	for i, tc := range calls {
		go func(i int, tc llm.ChatToolCall) {
			defer safego.Recover("runtime.dispatchToolsParallel")
			defer wg.Done()
			defer batch.finished(i)
			start := time.Now()
			defer func() {
				if r := recover(); r != nil {
					outcomes[i] = ToolOutcome{
						Status:     "errored",
						Error:      "tool=" + tc.Name + ": " + safego.Report("engine.tool:"+tc.Name, r),
						DurationMs: time.Since(start).Milliseconds(),
					}
				}
			}()

			repeatKey := repeatKeyOf(tc)
			if repeatKey != "" && tr.SameResults(repeatKey) >= repeatLimit {
				outcomes[i] = ToolOutcome{Status: "errored", Error: repeatedCallError(tr.SameResults(repeatKey))}
				e.finishToolCall(ctx, in, tr, agent, tc, outcomes, i, metrics, start)
				return
			}

			if gate != nil {
				if _, ok := gate.allowed[tc.Name]; !ok {
					outcomes[i] = ToolOutcome{
						Status: "errored",
						Error:  gate.blockedError(tc.Name),
					}
					e.finishToolCall(ctx, in, tr, agent, tc, outcomes, i, metrics, start)
					return
				}
			}

			// The gate rewrites path arguments to their enforced absolute form.
			// That is for the module, not for the record: the transcript keeps
			// what the agent actually wrote, or it learns the machine's layout
			// by reading its own calls back.
			dispatchArgs := cloneArgs(tc.Arguments)
			if blocked := e.enforceGate(ctx, in.SessionID, in.AppID, in.UserID, tr.Corr(), app, agent, tc.Name, tc.ID, dispatchArgs, tr, &in); blocked != nil {
				outcomes[i] = *blocked
				e.finishToolCall(ctx, in, tr, agent, tc, outcomes, i, metrics, start)
				return
			}

			agentID := ""
			if agent != nil {
				agentID = agent.ID
			}
			// dispatchArgs, not tc.Arguments: transform_params mutates the map it
			// is handed, and the module runs on this one. Handing it the original
			// makes every tool_start rewrite a silent no-op. The transcript is
			// safe either way — persistToolCallEvents already recorded what the
			// agent wrote, before any of this.
			gateRes := e.fireHookGate(ctx, in.AppID, agent, schema.HookEventToolStart, withTurnState(hooks.Payload{
				AppID: in.AppID, SessionID: in.SessionID, UserID: in.UserID,
				TurnID: tr.ID, ToolName: tc.Name, ToolArgs: dispatchArgs,
			}, metrics))
			if gateRes != nil && !gateRes.Allow {
				outcomes[i] = ToolOutcome{
					Status:     "errored",
					Error:      "blocked by hook gate: " + gateRes.Reason,
					DurationMs: time.Since(start).Milliseconds(),
				}
				return
			}
			dctx := ctx
			var toolCancel context.CancelFunc
			var stopTicker chan struct{}
			if isLongRunningTool(tc.Name) {
				stopTicker = make(chan struct{})
				safego.Go("runtime.keepaliveTicker", func() { keepaliveTicker(ctx, stopTicker) })
			} else if e.ToolTimeout > 0 {
				dctx, toolCancel = WithToolTimeout(ctx, e.ToolTimeout)
			}
			args := dispatchArgs
			if app.InjectIntent() {
				args = stripIntentArg(dispatchArgs)
			}
			outcomes[i] = e.dispatcher().Dispatch(dctx, ToolInvocation{
				CallID:     tc.ID,
				Name:       tc.Name,
				Args:       args,
				AppID:      in.AppID,
				AgentID:    agentID,
				AgentRunID: agentRunID(in.AgentRunID, agentID),
				UserID:     in.UserID,
				SessionID:  in.SessionID,
				UserJWT:    in.UserJWT,

				ClientContext: in.ClientContext,
				TraceParent:   traceid.TraceParent(in.SessionID, tr.ID, in.TraceParent),
			})
			if stopTicker != nil {
				close(stopTicker)
			}
			if toolCancel != nil {
				timedOut := outOfTime(dctx)
				toolCancel()
				if timedOut && outcomes[i].Status != "errored" {
					outcomes[i] = ToolOutcome{
						Status: "errored",
						Error: fmt.Sprintf(
							"tool %q exceeded the %s per-call time limit and was cancelled; narrow the operation (smaller scope / fewer files) or run it via background_run",
							tc.Name, e.ToolTimeout),
						DurationMs: time.Since(start).Milliseconds(),
					}
				}
			}
			if repeatKey != "" {
				tr.NoteResult(repeatKey, resultFingerprint(outcomes[i]))
			}
			e.finishToolCall(ctx, in, tr, agent, tc, outcomes, i, metrics, start)
		}(i, tc)
	}
	wg.Wait()
	return outcomes
}

// finishToolCall fires tool_end and records its side effects, for both a
// normally-dispatched call AND a call rejected by a pre-dispatch guard
// (behavior block, capability allow-list, workdir policy). Those guards used
// to outcomes[i]+return directly, which meant they never reached this code -
// a tool_failed-conditioned hook (a notify-on-failure recipe, a security
// audit log) could never see that whole class of failures, only ones that
// made it past every guard into the dispatcher. Extracted so both paths stay
// identical instead of drifting.
func (e *Engine) finishToolCall(
	ctx context.Context, in TurnInput, tr *turn.Turn, agent *schema.Agent,
	tc llm.ChatToolCall, outcomes []ToolOutcome, i int, metrics hooks.Payload, start time.Time,
) {
	if outcomes[i].DurationMs == 0 {
		outcomes[i].DurationMs = time.Since(start).Milliseconds()
	}
	if outcomes[i].Status == "" {
		if outcomes[i].Error != "" {
			outcomes[i].Status = "errored"
		} else {
			outcomes[i].Status = "completed"
		}
	}
	if outcomes[i].Status == "errored" && e.Logger != nil {
		e.Logger.Warn("runtime: tool failed",
			"app_id", in.AppID, "session_id", in.SessionID, "user_id", in.UserID, "agent", agentIDOf(agent),
			"tool", tc.Name, "err", logSafeError(outcomes[i].Error), "duration_ms", outcomes[i].DurationMs,
			"arg_keys", argKeys(tc.Arguments))
	}
	resultMap := outcomeToResult(outcomes[i])
	// ErrorType mirrors ToolError: before this, error_type conditions only
	// ever matched on the turn-level HookEventError payload - a hook wired to
	// tool_end (e.g. all_of(tool_failed, error_type: timeout), a natural
	// pattern for "notify only on timeouts") could never fire, since this
	// field was always empty here. Same text as ToolError, just exposed
	// under the field name error_type conditions actually read.
	res := e.fireHook(ctx, in.AppID, agent, schema.HookEventToolEnd, withTurnState(hooks.Payload{
		AppID: in.AppID, SessionID: in.SessionID, UserID: in.UserID,
		TurnID: tr.ID, ToolName: tc.Name, ToolArgs: tc.Arguments,
		ToolStatus: outcomes[i].Status, ToolError: outcomes[i].Error,
		ErrorType:  outcomes[i].Error,
		ToolResult: resultMap,
	}, metrics))
	if res.Modified {
		applyResultMutation(&outcomes[i], resultMap)
	}
	if len(res.Injects) > 0 {
		e.applyInjections(ctx, in, tr, res.Injects)
	}
	if fact := AutoFact(tc.Name, tc.Arguments, outcomes[i].Status); fact != "" && e.Sessions != nil {
		_, _ = e.Sessions.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventMemoryFactAdded,
			SessionID: in.SessionID,
			AppID:     in.AppID,
			UserID:    in.UserID,
			Memory:    &sessionstore.MemoryPayload{Fact: fact},
		})
	}
}

func (e *Engine) emitSecurityDecision(
	ctx context.Context,
	sessionID, appID, userID, correlationID string,
	agent *schema.Agent, module, action string,
	params map[string]any, d policy.Decision,
) {
	gate := string(d.Gate)
	if gate == "system_module_bypass" || gate == "meta_tool_bypass" {
		return
	}
	agentIDStr := ""
	if agent != nil {
		agentIDStr = agent.ID
	}
	riskLevel := ""
	if e.PolicyEvaluator != nil {
		if dp, ok := e.PolicyEvaluator.(*DefaultPolicyEvaluator); ok && dp.Lookup != nil {
			if spec := dp.Lookup.LookupToolSpec(appID, userID, module, action); spec != nil {
				riskLevel = string(spec.RiskLevel)
			}
		}
	}
	ev := sessionstore.Event{
		Type:          sessionstore.EventSecurityDecision,
		SessionID:     sessionID,
		AppID:         appID,
		UserID:        userID,
		CorrelationID: correlationID,
		Security: &sessionstore.SecurityDecisionPayload{
			AppID:          appID,
			AgentID:        agentIDStr,
			SessionID:      sessionID,
			UserID:         userID,
			Module:         module,
			Action:         action,
			RiskLevel:      riskLevel,
			ParamsRedacted: policy.RedactParams(params, nil),
			Decision:       d.Kind.String(),
			Gate:           gate,
			Reason:         d.Reason,
			Caller:         policy.CallerLLM.String(),
		},
	}
	if _, err := e.Sessions.AppendDurable(ctx, ev); err != nil {
		e.Logger.Warn("runtime: failed to emit security_decision audit row",
			slog.String("module", module),
			slog.String("action", action),
			slog.String("decision", d.Kind.String()),
			slog.String("err", err.Error()))
	}
}

// userMessageWaits reports whether the user already wrote a message this turn has not read, in an app where a message
// answers an approval. Opening a card then would hold the message back behind a decision the user has moved past.
func (e *Engine) userMessageWaits(app *appmgr.RuntimeApp, sessionID string) bool {
	if app == nil || !app.Definition.MessageAnswersApproval() || e.Sessions == nil {
		return false
	}
	st, err := e.Sessions.State(sessionID)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	for _, q := range st.Queue {
		if q.Status == "queued" && q.Speaker == "" && q.Author == nil {
			return true
		}
	}
	return false
}

func (e *Engine) awaitApproval(
	ctx context.Context,
	sessionID, appID, userID, correlationID string,
	app *appmgr.RuntimeApp, agent *schema.Agent,
	toolName, callID, module, action string,
	params map[string]any, reason string,
	tr *turn.Turn, in *TurnInput,
) approval.Resolution {
	if e.ApprovalRegistry == nil {
		return approval.Resolution{
			Result: approval.ResultCancelled,
			Reason: "no approval registry wired (SG-5 disabled at runtime)",
		}
	}

	if e.userMessageWaits(app, sessionID) {
		return approval.Resolution{Result: approval.ResultAnswered}
	}

	requestID := uuid.NewString()
	agentIDStr := ""
	if agent != nil {
		agentIDStr = agent.ID
	}
	riskLevel := ""
	if e.PolicyEvaluator != nil {
		if d, ok := e.PolicyEvaluator.(*DefaultPolicyEvaluator); ok && d.Lookup != nil {
			if spec := d.Lookup.LookupToolSpec(appID, userID, module, action); spec != nil {
				riskLevel = string(spec.RiskLevel)
			}
		}
	}

	pending := e.ApprovalRegistry.Arm(requestID)
	toolBatchOf(ctx).awaitingApproval()

	var approvalExtra map[string]any
	if e.ApprovalSummary != nil {
		if summary := e.ApprovalSummary(userID, toolName, params); summary != "" {
			approvalExtra = map[string]any{"summary": summary}
		}
	}
	if info := guardApprovalFrom(ctx); info != nil {
		if approvalExtra == nil {
			approvalExtra = map[string]any{}
		}
		approvalExtra["guard"] = info
	}
	if card := approvalCardFrom(ctx); card != "" {
		if approvalExtra == nil {
			approvalExtra = map[string]any{}
		}
		approvalExtra["card"] = card
	}
	e.settleContext(sessionID)
	_, _ = e.Sessions.AppendDurable(ctx, sessionstore.Event{
		Type:          sessionstore.EventApprovalRequest,
		SessionID:     sessionID,
		AppID:         appID,
		UserID:        userID,
		CorrelationID: correlationID,
		Approval: &sessionstore.ApprovalPayload{
			ID:         requestID,
			Kind:       "tool_call",
			Payload:    approvalExtra,
			Status:     "pending",
			Reason:     reason,
			AgentID:    agentIDStr,
			ToolName:   toolName,
			ToolParams: params,
			RiskLevel:  riskLevel,
			CallID:     callID,
		},
	})

	// A message recorded while the card was being opened did not see it.
	if e.userMessageWaits(app, sessionID) &&
		e.ApprovalRegistry.Resolve(requestID, approval.Resolution{Result: approval.ResultAnswered}) {
		_, _ = e.Sessions.AppendDurable(ctx, sessionstore.Event{
			Type: sessionstore.EventApprovalDenied, SessionID: sessionID, AppID: appID, UserID: userID, CorrelationID: correlationID,
			Approval: &sessionstore.ApprovalPayload{ID: requestID, Status: sessionstore.ApprovalAnswered},
		})
	}

	if tr != nil && in != nil {
		arRes := e.fireHook(ctx, appID, agent, schema.HookEventApprovalRequest, hooks.Payload{
			AppID: appID, SessionID: sessionID, UserID: userID,
			TurnID: correlationID, ToolName: toolName, ToolArgs: params,
		})
		e.applyInjections(ctx, *in, tr, arRes.Injects)
		// A gate hook on approval_request is sync (see isSyncAction), so its
		// decision is already in arRes.Gate by the time we get here. Without
		// this, that decision was computed and then discarded: pending.Wait
		// below never learns about it, so even an explicit allow:true hook
		// can never actually resolve the approval - it just sits until a
		// human acts or the timeout denies it.
		if arRes.Gate != nil {
			result, ev, status := approval.ResultDenied, sessionstore.EventApprovalDenied, "denied"
			if arRes.Gate.Allow {
				result, ev, status = approval.ResultApproved, sessionstore.EventApprovalGranted, "granted"
			}
			if e.ApprovalRegistry.Resolve(requestID, approval.Resolution{
				Result: result, Reason: arRes.Gate.Reason,
			}) {
				_, _ = e.Sessions.AppendDurable(ctx, sessionstore.Event{
					Type: ev, SessionID: sessionID, AppID: appID, UserID: userID, CorrelationID: correlationID,
					Approval: &sessionstore.ApprovalPayload{ID: requestID, Status: status, Reason: arRes.Gate.Reason},
				})
			}
		}
		_ = tr.TransitionTo(ctx, turn.PhaseWaitingApproval)
	}

	timeout := approvalTimeout(app)
	stopTicker := make(chan struct{})
	safego.Go("runtime.keepaliveTicker", func() { keepaliveTicker(ctx, stopTicker) })
	res := pending.Wait(ctx, timeout)
	close(stopTicker)

	var resultEvent sessionstore.EventType
	resultStatus := "denied"
	switch res.Result {
	case approval.ResultApproved:
		resultEvent = sessionstore.EventApprovalGranted
		resultStatus = "granted"
	case approval.ResultApprovedAlways:
		resultEvent = sessionstore.EventApprovalGranted
		resultStatus = "granted"
		sig := toolSignature(module, action, params)
		_, _ = e.Sessions.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventToolAllowed,
			SessionID: sessionID,
			AppID:     appID,
			UserID:    userID,
			Allowed:   &sessionstore.AllowedToolPayload{Signature: sig},
		})
		if e.PathPolicies != nil {
			if pp, ok := e.PathPolicies.PathPolicyFor(appID, sessionID); ok && pp.HasWorkdir() {
				_ = projectsettings.Allow(pp.Root(), sig)
			}
		}
	case approval.ResultDenied:
		resultEvent = sessionstore.EventApprovalDenied
	case approval.ResultTimeout:
		resultEvent = sessionstore.EventApprovalDenied
		resultStatus = "auto_denied"
	case approval.ResultCancelled:
		resultEvent = sessionstore.EventApprovalDenied
		resultStatus = "cancelled"
	}
	if res.Result == approval.ResultCancelled {
		_, _ = e.Sessions.AppendDurable(ctx, sessionstore.Event{
			Type:          resultEvent,
			SessionID:     sessionID,
			AppID:         appID,
			UserID:        userID,
			CorrelationID: correlationID,
			Approval: &sessionstore.ApprovalPayload{
				ID:     requestID,
				Status: resultStatus,
				Reason: res.Reason,
			},
		})
	}

	if tr != nil {
		_ = tr.TransitionTo(ctx, turn.PhaseRunning)
	}

	return res
}

// enforceGate decides whether a call runs: the app's permissions first, then its guard. It returns nil when it does.
func (e *Engine) enforceGate(
	ctx context.Context,
	sessionID, appID, userID, correlationID string,
	app *appmgr.RuntimeApp, agent *schema.Agent,
	toolName, callID string, args map[string]any,
	tr *turn.Turn, in *TurnInput,
) *ToolOutcome {
	blocked, approved := e.enforcePermissions(ctx, sessionID, appID, userID, correlationID, app, agent, toolName, callID, args, tr, in)
	if blocked != nil || guardConfig(app) == nil {
		return blocked
	}
	return e.enforceGuard(ctx, gatedCall{
		sessionID: sessionID, appID: appID, userID: userID, correlationID: correlationID, app: app, agent: agent,
		tool: e.resolveToolName(appID, agentIDOf(agent), userID, toolName), callID: callID, args: args, approved: approved, tr: tr, in: in,
	})
}

// enforcePermissions applies the app's own rules on a call. approved is true when a person has allowed this very call.
func (e *Engine) enforcePermissions(
	ctx context.Context,
	sessionID, appID, userID, correlationID string,
	app *appmgr.RuntimeApp, agent *schema.Agent,
	toolName, callID string, args map[string]any,
	tr *turn.Turn, in *TurnInput,
) (blocked *ToolOutcome, approved bool) {
	agentID := ""
	if agent != nil {
		agentID = agent.ID
	}
	toolName = e.resolveToolName(appID, agentID, userID, toolName)
	if e.SessionToolGuard != nil && sessionID != "" {
		if msg := e.SessionToolGuard(sessionID, toolname.Canonicalize(toolName)); msg != "" {
			return &ToolOutcome{Status: "errored", Error: msg}, false
		}
	}
	if hm, ha := splitToolName(toolName); args != nil {
		if spec := e.toolSpec(appID, userID, hm, ha); spec != nil {
			if healToolArgs(spec, toolName, args) && e.Logger != nil {
				e.Logger.Debug("runtime: healed tool args to match schema", "tool", toolName)
			}
		}
	}
	if g := modeGuardFromCtx(ctx); g.blocks(toolname.Canonicalize(toolName)) {
		return &ToolOutcome{Status: "errored", Error: g.blockedError(toolName)}, false
	}
	if pp, ok := workdir.PathPolicyFromContext(ctx); ok {
		module, action := splitToolName(toolName)
		if keys := e.pathParamNames(appID, userID, module, action); len(keys) > 0 && !strings.HasPrefix(module, "mcp_") {
			if err := workdir.EnforceArgs(pp, args, keys...); err != nil {
				return &ToolOutcome{Status: "errored", Error: "denied by workdir policy: " + err.Error()}, false
			}
		}
	}
	ownerApproved := false
	if e.IdentityGuard != nil && sessionID != "" {
		module, action := splitToolName(toolName)
		switch verdict, reason := e.IdentityGuard(sessionID, module, action, args); verdict {
		case "deny":
			return &ToolOutcome{Status: "errored", Error: "denied by the owner's rules for this agent: " + reason}, false
		case "approve":
			if !e.isToolAllowed(sessionID, module, action, args) && !e.consumeOnce(sessionID, module, action, args) {
				cardCtx, refused := e.serverApprovalCard(ctx, sessionID, appID, userID, agentIDOf(agent), toolName, callID, module, args)
				if refused != nil {
					return refused, false
				}
				res := e.awaitApproval(cardCtx, sessionID, appID, userID, correlationID, app, agent, toolName, callID, module, action, args, reason, tr, in)
				switch res.Result {
				case approval.ResultApproved, approval.ResultApprovedAlways:
					ownerApproved = true
				case approval.ResultDenied:
					return approvalOutcome("declined", DeniedApprovalMessage(res.Reason)), false
				case approval.ResultTimeout:
					return approvalOutcome("pending", ParkedApprovalMessage), false
				case approval.ResultAnswered:
					return approvalOutcome("answered", AnsweredApprovalMessage), false
				default:
					return &ToolOutcome{Status: "errored", Error: "approval cancelled: " + res.Reason}, false
				}
			}
		}
	}
	if e.PolicyEvaluator == nil {
		return nil, ownerApproved
	}
	module, action := splitToolName(toolName)
	d := e.PolicyEvaluator.Evaluate(ctx, EvaluateInput{
		AppID:       appID,
		SessionID:   sessionID,
		UserID:      userID,
		Module:      module,
		Action:      action,
		App:         app,
		Agent:       agent,
		ProjectCaps: ProjectCapsFromContext(ctx),
	})
	e.emitSecurityDecision(ctx, sessionID, appID, userID, correlationID, agent, module, action, args, d)
	switch d.Kind {
	case policy.DecisionDeny:
		return &ToolOutcome{
			Status: "errored",
			Error:  "denied by security policy (" + string(d.Gate) + "): " + d.Reason,
		}, false
	case policy.DecisionNeedsApproval:
		if ownerApproved || e.isToolAllowed(sessionID, module, action, args) || e.consumeOnce(sessionID, module, action, args) {
			return nil, true
		}
		cardCtx, refused := e.serverApprovalCard(ctx, sessionID, appID, userID, agentIDOf(agent), toolName, callID, module, args)
		if refused != nil {
			return refused, false
		}
		res := e.awaitApproval(cardCtx, sessionID, appID, userID, correlationID, app, agent, toolName, callID, module, action, args, d.Reason, tr, in)
		switch res.Result {
		case approval.ResultApproved, approval.ResultApprovedAlways:
			return nil, true
		case approval.ResultDenied:
			return approvalOutcome("declined", DeniedApprovalMessage(res.Reason)), false
		case approval.ResultTimeout:
			return approvalOutcome("pending", ParkedApprovalMessage), false
		case approval.ResultAnswered:
			return approvalOutcome("answered", AnsweredApprovalMessage), false
		case approval.ResultCancelled:
			return &ToolOutcome{Status: "errored", Error: "approval cancelled: " + res.Reason}, false
		}
	}
	return nil, ownerApproved
}

func (e *Engine) ToolIndexFQNs(ctx context.Context, appID, agentID, userID string) []string {
	_, agent := e.resolveAppAgent(ctx, appID, agentID)
	aid := ""
	if agent != nil {
		aid = agent.ID
	}
	if r, ok := e.dispatcher().(interface {
		IndexFQNs(appID, agentID, userID string) []string
	}); ok {
		return r.IndexFQNs(appID, aid, userID)
	}
	return nil
}

func (e *Engine) resolveToolName(appID, agentID, userID, name string) string {
	if r, ok := e.dispatcher().(interface {
		ResolveToolName(appID, agentID, userID, name string) string
	}); ok {
		return r.ResolveToolName(appID, agentID, userID, name)
	}
	return name
}

func cloneArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = v
	}
	return out
}

func (e *Engine) pathParamNames(appID, userID, module, action string) []string {
	if spec := e.toolSpec(appID, userID, module, action); spec != nil {
		return spec.PathParamNames()
	}
	return nil
}

func (e *Engine) toolSpec(appID, userID, module, action string) *tool.Spec {
	if dp, ok := e.PolicyEvaluator.(*DefaultPolicyEvaluator); ok && dp.Lookup != nil {
		return dp.Lookup.LookupToolSpec(appID, userID, module, action)
	}
	return nil
}

func (e *Engine) GateSubTool(ctx context.Context, inv ToolInvocation) *ToolOutcome {
	app, agent := e.resolveAppAgent(ctx, inv.AppID, inv.AgentID)
	return e.enforceGate(ctx, inv.SessionID, inv.AppID, inv.UserID, inv.CallID, app, agent, inv.Name, inv.CallID, inv.Args, nil, nil)
}

// RecoverInterruptedTurn closes the session's turn if a restart cut it short.
func (e *Engine) RecoverInterruptedTurn(ctx context.Context, sessionID string) error {
	if e.Sessions == nil {
		return nil
	}
	st, err := e.Sessions.State(sessionID)
	if err != nil || st == nil {
		return err
	}
	_, err = turn.RecoverInFlight(ctx, st.Snapshot(), e.Sessions)
	return err
}

func (e *Engine) ExecuteToolGated(ctx context.Context, inv ToolInvocation) ToolOutcome {
	if e.PathPolicies != nil {
		if pp, ok := e.PathPolicies.PathPolicyFor(inv.AppID, inv.SessionID); ok {
			ctx = workdir.WithPathPolicy(ctx, pp)
		}
	}

	if _, agent := e.resolveAppAgent(ctx, inv.AppID, inv.AgentID); agent != nil {
		inv.AgentID = agent.ID
	}
	inv.Name = e.resolveToolName(inv.AppID, inv.AgentID, inv.UserID, inv.Name)
	if blocked := e.GateSubTool(ctx, inv); blocked != nil {
		return *blocked
	}
	return e.dispatcher().Dispatch(ctx, inv)
}

func (e *Engine) VoiceContext(ctx context.Context, appID, agentID string) (systemPrompt string, tools []llm.ToolSpec, err error) {
	return e.VoiceContextFor(ctx, appID, agentID, "", "")
}

func (e *Engine) VoiceContextFor(ctx context.Context, appID, agentID, userID, sessionID string) (systemPrompt string, tools []llm.ToolSpec, err error) {
	app, _ := e.resolveAppAgent(ctx, appID, agentID)
	if app == nil || app.Definition == nil || len(app.Definition.Agents) == 0 {
		return "", nil, fmt.Errorf("runtime: voice context: app %q has no agent", appID)
	}
	agent := resolveAgent(app.Definition, agentID)
	if agent == nil {
		return "", nil, fmt.Errorf("runtime: voice context: agent %q not found in app %q", agentID, appID)
	}
	if e.Context == nil {
		sp := agent.SystemPrompt
		if sp == "" {
			sp = agent.Prompt
		}
		return sp, e.tools().ToolsForAgent(agent), nil
	}
	appName, appVersion := "", ""
	if app.Definition != nil {
		appName = app.Definition.App.Name
		appVersion = app.Definition.App.Version
	}
	if appName == "" && app.Meta != nil {
		appName = app.Meta.AppID
	}
	callAppEnabled, askUserWired, useSkillWired, agentMsgWired := false, false, false, false
	if pa, ok := e.Dispatcher.(primitiveAvailability); ok {
		callAppEnabled = pa.CallAppWired()
		askUserWired = pa.AskUserWired()
		useSkillWired = pa.UseSkillWired()
		agentMsgWired = pa.AgentMsgWired()
	}
	res, err := e.Context.BuildFor(ctx, ContextRequest{
		App:                      app,
		Agent:                    agent,
		AppName:                  appName,
		AppVersion:               appVersion,
		UserID:                   userID,
		MemoryEnabled:            appMemoryEnabled(app),
		HistoryEnabled:           e.HistoryRecall,
		AgentEnabled:             appAgentSpawnEnabled(app),
		CallAppEnabled:           callAppEnabled,
		AskUserEnabled:           askUserWired && appGrantsAskUser(app),
		UseSkillEnabled:          useSkillWired && appHasSkills(app, agent),
		AgentMsgEnabled:          agentMsgWired && appGrantsAgentMsg(app),
		RequestConnectionEnabled: askUserWired && appGrantsToolByName(app, "request_connection"),
		RequestSecretEnabled:     askUserWired && appGrantsToolByName(app, "request_secret"),
		ReportProblemEnabled:     appGrantsToolByName(app, "report_problem"),
		ConnectorApps:            e.connectorScopes(sessionID),
		ExtraModules:             e.sessionModules(sessionID),
	})
	if err != nil {
		return "", nil, err
	}
	return e.expandBusinessVars(sessionID, agent, res.SystemPrompt), res.Tools, nil
}

func (e *Engine) resolveAppAgent(ctx context.Context, appID, agentID string) (*appmgr.RuntimeApp, *schema.Agent) {
	if e.Apps == nil {
		return nil, nil
	}
	app, err := e.Apps.Get(ctx, appID)
	if err != nil || app == nil || app.Definition == nil {
		return app, nil
	}

	return app, resolveAgent(app.Definition, agentID)
}

func approvalTimeout(app *appmgr.RuntimeApp) time.Duration {
	const defaultS = 3600
	const minS = 30
	const maxS = 3600
	v := defaultS
	if app != nil && app.Definition != nil && app.Definition.Tools != nil &&
		app.Definition.Tools.Capabilities != nil {
		if t := app.Definition.Tools.Capabilities.ApprovalTimeout; t > 0 {
			v = t
		}
	}
	if v < minS {
		v = minS
	}
	if v > maxS {
		v = maxS
	}
	return time.Duration(v) * time.Second
}

func splitToolName(name string) (module, action string) {
	name = toolname.Canonicalize(name)
	for i := 0; i < len(name); i++ {
		if name[i] == '.' {
			return name[:i], name[i+1:]
		}
	}
	return "", name
}

func (e *Engine) persistToolResults(
	ctx context.Context, tr *turn.Turn, in TurnInput,
	calls []llm.ChatToolCall, outcomes []ToolOutcome, readable bool, saved map[int]bool,
) error {
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	spillWorkdir := e.spillWorkdir(in.SessionID)
	evs := make([]sessionstore.Event, 0, len(calls))
	var ids []string
	for i, tc := range calls {
		if saved[i] {
			continue
		}
		evs = append(evs, toolResultEvent(spillWorkdir, readable, tr, in, tc, outcomes[i]))
		ids = append(ids, tc.ID)
	}
	if len(evs) == 0 {
		return nil
	}

	if len(evs) > 1 {
		if batcher, ok := e.Sessions.(durableBatcher); ok {
			if _, err := batcher.AppendDurableBatch(ctx, evs); err != nil {
				return fmt.Errorf("runtime: persist %d tool_results: %w", len(evs), err)
			}
			e.touchContext(in.SessionID)
			return nil
		}
	}
	for i := range evs {
		if _, err := e.Sessions.AppendDurable(ctx, evs[i]); err != nil {
			return fmt.Errorf("runtime: persist tool_result %q: %w", ids[i], err)
		}
	}
	e.touchContext(in.SessionID)
	return nil
}

// spillWorkdir is the session's workdir: an oversized tool result is spilled to a file there and replaced inline
// with a bounded head and tail plus a pointer, so no single result can swallow the context window (compaction
// never cuts past the current turn).
func (e *Engine) spillWorkdir(sessionID string) string {
	if st, err := e.Sessions.State(sessionID); err == nil && st != nil {
		return strings.TrimSpace(st.Snapshot().Workdir)
	}
	return ""
}

func toolResultEvent(spillWorkdir string, readable bool, tr *turn.Turn, in TurnInput, tc llm.ChatToolCall, out ToolOutcome) sessionstore.Event {
	if newParts, spilled := boundOversizedToolResult(spillWorkdir, tc.ID, tc.Name, out.Parts, readable); spilled {
		out.Parts = newParts
	}
	var output any
	if len(out.Parts) == 0 {
		output = ""
	}
	tp := &sessionstore.ToolPayload{
		CallID:     tc.ID,
		Name:       tc.Name,
		Arguments:  maps.Clone(tc.Arguments),
		Status:     out.Status,
		Parts:      out.Parts,
		Output:     output,
		Error:      out.Error,
		DurationMs: out.DurationMs,
		Metadata:   maps.Clone(out.Metadata),
		Files:      out.Files,
	}
	if d := out.Diff; d != nil {
		tp.Diff = d.Summary
		tp.UnifiedDiff = d.Unified
		tp.PreviousContent = d.PreviousContent
		tp.NewContent = d.NewContent
		if d.Additions > 0 || d.Deletions > 0 {
			if tp.Metadata == nil {
				tp.Metadata = map[string]any{}
			}
			tp.Metadata["additions"] = d.Additions
			tp.Metadata["deletions"] = d.Deletions
		}
	}
	return sessionstore.Event{
		Type:          sessionstore.EventToolResult,
		SessionID:     in.SessionID,
		AppID:         in.AppID,
		UserID:        in.UserID,
		CorrelationID: tr.Corr(),
		StepID:        tr.StepID,
		Tool:          tp,
	}
}

type durableBatcher interface {
	AppendDurableBatch(ctx context.Context, evs []sessionstore.Event) ([]uint64, error)
}

// A model can emit tool calls — often as text markup the normalizer recovered —
// on an app that declares none. Dispatch still runs, so the mode guard, the
// policy, the approvals and the audit trail all see the call; only the wording
// the agent reads back is rewritten, because "tool dispatcher not wired" tells
// it nothing it can act on.
func explainNoToolsDeclared(outcomes []ToolOutcome, calls []llm.ChatToolCall) {
	for i := range outcomes {
		if i >= len(calls) || outcomes[i].Status != "errored" {
			continue
		}
		if !strings.Contains(outcomes[i].Error, "dispatcher not wired") {
			continue
		}
		outcomes[i].Error = fmt.Sprintf(
			"This app has no tools declared. %q is not available. "+
				"Answer in plain text only — do not emit tool calls.",
			calls[i].Name,
		)
	}
}

func (e *Engine) dispatcher() ToolDispatcher {
	if e.Dispatcher == nil {
		return NoopDispatcher{}
	}
	return e.Dispatcher
}

func outcomeToResult(o ToolOutcome) map[string]any {
	if o.Status == "" && len(o.Parts) == 0 && o.Error == "" {
		return nil
	}
	var text string
	for _, p := range o.Parts {
		text += p.Text
	}
	return map[string]any{
		"status": o.Status,
		"error":  o.Error,
		"text":   text,
	}
}

func applyResultMutation(out *ToolOutcome, result map[string]any) {
	if out == nil || result == nil {
		return
	}
	if s, ok := result["status"].(string); ok && s != "" {
		out.Status = s
	}
	if e, ok := result["error"].(string); ok {
		out.Error = e
	}
	if txt, ok := result["text"].(string); ok {
		out.Parts = []sessionstore.MessagePart{
			{Type: sessionstore.PartTypeText, Text: txt},
		}
	}
}

func (e *Engine) computeHookMetrics(snap sessionstore.SessionSnapshot, agent *schema.Agent, llmContent string, toolCallsUsed int) hooks.Payload {
	var turns int
	var lastUser string
	for i := range snap.Messages {
		if snap.Messages[i].Role == "user" {
			turns++
			if snap.Messages[i].Content != "" {
				lastUser = snap.Messages[i].Content
			}
		}
	}
	var cs contextsvc.Snapshot
	if agent != nil {
		cs = contextsvc.Resolve(snap, agent.Brain)
	} else {
		cs = contextsvc.Snapshot{TokensUsed: snap.ContextTokens}
	}
	used, maxTok := cs.TokensUsed, cs.MaxTokens
	if e != nil && agent != nil {
		if cv := e.freshContextView(snap.SessionID, snap, agent.Brain); cv.Limit > 0 {
			used, maxTok = cv.Used, cv.Limit
		}
	}
	openTasks, tasksSummary := openTaskState(snap.Todos)
	return hooks.Payload{
		MessageCount:  len(snap.Messages),
		TurnCount:     turns,
		ToolCallsUsed: toolCallsUsed,
		LLMContent:    llmContent,
		UserMessage:   lastUser,
		TokensUsed:    used,
		MaxTokens:     maxTok,
		OpenTasks:     openTasks,
		TasksSummary:  tasksSummary,
	}
}

func openTaskState(todos []sessionstore.Todo) (int, string) {
	var open []string
	for _, t := range todos {
		switch t.Status {
		case "", "pending", "in_progress":
			status := t.Status
			if status == "" {
				status = "pending"
			}
			id := t.ID
			if id == "" {
				id = "?"
			}
			open = append(open, fmt.Sprintf("%s (%s)", id, status))
		}
	}
	return len(open), strings.Join(open, ", ")
}

func withTurnState(p, m hooks.Payload) hooks.Payload {
	p.MessageCount = m.MessageCount
	p.TurnCount = m.TurnCount
	p.ToolCallsUsed = m.ToolCallsUsed
	p.LLMContent = m.LLMContent
	p.UserMessage = m.UserMessage
	p.TokensUsed = m.TokensUsed
	p.MaxTokens = m.MaxTokens
	p.OpenTasks = m.OpenTasks
	p.TasksSummary = m.TasksSummary
	return p
}

func (e *Engine) applyInjections(ctx context.Context, in TurnInput, tr *turn.Turn, injs []*hooks.MessageInjection) {
	for _, inj := range injs {
		e.applyInjection(ctx, in, tr, inj)
	}
}

func (e *Engine) applyInjection(ctx context.Context, in TurnInput, tr *turn.Turn, inj *hooks.MessageInjection) {
	if inj == nil || inj.Content == "" {
		return
	}
	role := inj.Role
	if role == "" {
		role = "user"
	}
	if role == "system" {
		e.injectSystemDirective(ctx, in, tr.ID, inj.Content, DirectiveHookInject, nil, nil)
		return
	}
	ev := sessionstore.Event{
		Type:          sessionstore.EventUserMessage,
		SessionID:     in.SessionID,
		AppID:         in.AppID,
		UserID:        in.UserID,
		CorrelationID: tr.ID,
		Message: &sessionstore.MessagePayload{
			Role:    role,
			Content: inj.Content,
			Extra:   map[string]any{sessionstore.ExtraSpeaker: sessionstore.SpeakerRuntime},
		},
	}
	if _, err := e.Sessions.AppendDurable(ctx, ev); err != nil {
		e.Logger.Warn("runtime: hook inject_message append failed",
			slog.String("err", err.Error()))
	}
}

func isCancellation(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			return true
		}
	}
	return false
}

func (e *Engine) runFlow(ctx context.Context, app *appmgr.RuntimeApp, in TurnInput) (*TurnResult, error) {
	flowCfg := app.Definition.Flow
	deps := flow.Deps{
		Sessions: e.Sessions,
		RunAgent: func(ctx context.Context, spec flow.AgentSpec) (flow.AgentResult, error) {
			r, err := e.RunSubAgent(ctx, SubAgentSpec{
				AppID:         spec.AppID,
				ParentSession: spec.ParentSession,
				UserID:        spec.UserID,
				UserJWT:       spec.UserJWT,
				AgentID:       spec.AgentID,
				RunID:         spec.RunID,
				Task:          spec.Task,
				MemorySeed:    spec.MemorySeed,
				SkipFlowEntry: true,
			})
			return flow.AgentResult{Status: r.Status, Content: r.Content, Error: r.Error}, err
		},
		RunTool: func(ctx context.Context, inv flow.ToolInvocation) flow.ToolOutcome {
			return e.flowToolHooked(ctx, inv)
		},
		Approvals: e.ApprovalRegistry,
		Logger:    e.Logger,
	}
	flowID := flowCfg.ID
	if flowID == "" {
		flowID = "flow"
	}
	tr, err := turn.New(turn.Options{
		SessionID: in.SessionID, AppID: in.AppID, AgentID: flowID,
		UserID: in.UserID, UserJWT: in.UserJWT,
		Pool: e.Pool, Sink: e.Sessions, IDGen: e.IDGen, Logger: e.Logger,
	})
	if err != nil {
		return nil, fmt.Errorf("runtime: new flow turn: %w", err)
	}
	if err := tr.Start(ctx); err != nil {
		return nil, fmt.Errorf("runtime: start flow turn: %w", err)
	}
	_ = tr.TransitionTo(ctx, turn.PhaseLoading)
	_ = tr.TransitionTo(ctx, turn.PhaseRunning)

	fr := flow.New(flowCfg, deps, e.IDGen)
	runIn := flow.RunInput(in.AppID, in.SessionID, in.UserID, in.UserJWT, tr.ID).
		WithEvent(e.flowEvent(in.SessionID))
	if e.AppSecrets != nil {
		lookup := e.AppSecrets
		appID := in.AppID
		userID := in.UserID
		runIn = runIn.WithSecretLookup(func(key string) (string, bool) {
			if userID != "" {
				return lookup.GetForUser(userID, appID, key)
			}
			return lookup.Get(appID, key)
		})
	}
	res, runErr := fr.Run(ctx, flowCfg, runIn)
	if runErr != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		e.emitTurnError(closeCtx, in, tr, runErr)
		if cErr := tr.Fail(closeCtx, runErr); cErr != nil {
			e.Logger.Warn("runtime: flow turn fail emit error", slog.String("err", cErr.Error()))
		}
		return nil, runErr
	}

	_ = tr.TransitionTo(ctx, turn.PhasePersisting)
	seq, perr := e.persistAssistantStep(ctx, tr, in, &llm.ChatResponse{Content: res.Content})
	if perr != nil {
		e.Logger.Warn("runtime: persist flow result failed", slog.String("err", perr.Error()))
	}
	if err := tr.CloseDone(ctx); err != nil {
		e.Logger.Warn("runtime: flow turn close error", slog.String("err", err.Error()))
	}
	if res.CloseSession && e.Sessions != nil {
		if _, err := e.Sessions.AppendDurable(ctx, sessionstore.Event{
			Type:          sessionstore.EventSessionEnded,
			SessionID:     in.SessionID,
			AppID:         in.AppID,
			UserID:        in.UserID,
			CorrelationID: tr.ID,
		}); err != nil {
			e.Logger.Warn("runtime: flow session-end emit error", slog.String("err", err.Error()))
		}
	}
	return &TurnResult{Seq: seq, Content: res.Content, TurnID: tr.ID}, nil
}

func (e *Engine) flowEvent(sessionID string) map[string]any {
	msg := ""
	var trigger map[string]any
	if st, err := e.Sessions.State(sessionID); err == nil && st != nil {
		snap := st.Snapshot()
		for i := len(snap.Messages) - 1; i >= 0; i-- {
			if snap.Messages[i].Role != "user" {
				continue
			}
			msg = snap.Messages[i].Content
			if msg == "" {
				for _, p := range snap.Messages[i].Parts {
					if p.Type == sessionstore.PartTypeText {
						msg += p.Text
					}
				}
			}
			trigger = snap.Messages[i].TriggerEvent
			break
		}
	}
	if len(trigger) > 0 {
		out := make(map[string]any, len(trigger)+2)
		for k, v := range trigger {
			out[k] = v
		}
		payload, _ := out["payload"].(map[string]any)
		if payload == nil {
			payload = map[string]any{}
			out["payload"] = payload
		}
		if msg != "" {
			if _, ok := payload["message"]; !ok {
				payload["message"] = msg
			}
			if _, ok := out["message"]; !ok {
				out["message"] = msg
			}
			if _, ok := out["text"]; !ok {
				out["text"] = msg
			}
		}
		return out
	}
	return map[string]any{
		"text":    msg,
		"message": msg,
		"payload": map[string]any{"message": msg, "text": msg},
	}
}

func (e *Engine) flowToolHooked(ctx context.Context, inv flow.ToolInvocation) flow.ToolOutcome {
	payload := hooks.Payload{
		AppID: inv.AppID, SessionID: inv.SessionID, UserID: inv.UserID,
		ToolName: inv.Name, ToolArgs: inv.Args,
	}
	if gate := e.fireHookGate(ctx, inv.AppID, nil, schema.HookEventToolStart, payload); gate != nil && !gate.Allow {
		return flow.ToolOutcome{Status: "errored", Error: "blocked by hook gate: " + gate.Reason}
	}

	out := e.ExecuteToolGated(ctx, ToolInvocation{
		CallID:    inv.CallID,
		Name:      inv.Name,
		Args:      inv.Args,
		AppID:     inv.AppID,
		UserID:    inv.UserID,
		SessionID: inv.SessionID,
		UserJWT:   inv.UserJWT,
	})

	resultMap := outcomeToResult(out)
	endPayload := payload
	endPayload.ToolStatus = out.Status
	endPayload.ToolError = out.Error
	endPayload.ErrorType = out.Error
	endPayload.ToolResult = resultMap
	if res := e.fireHook(ctx, inv.AppID, nil, schema.HookEventToolEnd, endPayload); res.Modified {
		applyResultMutation(&out, resultMap)
	}

	return flow.ToolOutcome{Status: out.Status, Parts: out.Parts, Error: out.Error}
}

// unresolvedTemplate reports a `{{…}}` placeholder that never got substituted -
// `{{env.OPENAI_API_KEY}}` with no such variable set resolves to itself. Passing
// that on as an API key is what turned "use your own key" into an unexplained
// `provider API error (status 401)`.
func (e *Engine) reportUnknownFocus(in TurnInput, unknown []string) {
	if len(unknown) > 0 && e.Logger != nil {
		e.Logger.Warn("runtime: the host asked for tools that do not exist",
			slog.String("app_id", in.AppID), slog.String("session_id", in.SessionID), slog.Any("tools", unknown))
	}
}

func extraBody(b schema.Brain) map[string]any {
	extra, _ := b.Config["extra_body"].(map[string]any)
	return extra
}

var appSecretRef = regexp.MustCompile(`^\{\{\s*secret\.([A-Za-z0-9_]+)\s*\}\}$`)

func (e *Engine) appSecretKey(brain schema.Brain, appID, userID string) string {
	if e.AppSecrets == nil || userID == "" {
		return ""
	}
	key := appSecretName(brain)
	if key == "" {
		return ""
	}
	if v, ok := e.AppSecrets.GetForUser(userID, appID, key); ok {
		return v
	}
	return ""
}

func appSecretName(brain schema.Brain) string {
	ref, _ := brain.Config["api_key"].(string)
	if ref == "" {
		if s, ok := brain.Credential.(string); ok {
			ref = s
		} else if m, ok := brain.Credential.(map[string]any); ok {
			ref, _ = m["api_key"].(string)
		}
	}
	if match := appSecretRef.FindStringSubmatch(strings.TrimSpace(ref)); match != nil {
		return match[1]
	}
	return ""
}

func unresolvedTemplate(s string) bool {
	return strings.HasPrefix(s, "{{") && strings.HasSuffix(s, "}}")
}

func extractEmbeddedAuth(b schema.Brain) (apiKey, baseURL string) {
	if s, ok := b.Config["api_key"].(string); ok && s != "" && !unresolvedTemplate(s) {
		apiKey = s
	}
	if apiKey == "" {
		if s, ok := b.Credential.(string); ok && s != "" && !unresolvedTemplate(s) {
			apiKey = s
		} else if m, ok := b.Credential.(map[string]any); ok {
			if s, ok := m["api_key"].(string); ok && s != "" && !unresolvedTemplate(s) {
				apiKey = s
			}
		}
	}
	if s, ok := b.Config["base_url"].(string); ok && s != "" {
		baseURL = s
	}
	return apiKey, baseURL
}

// resolveByokAuth combines an app's own embedded auth (config.api_key,
// config.base_url) with the user's stored credential for that provider. The
// key always comes from the resolved credential when one exists - that's
// centrally managed and rotates independently of any app. The base_url does
// not: an app that declared its own is pointing at a specific endpoint on
// purpose (a second local model server, a dedicated self-hosted deployment),
// and a stored credential for the same provider name must not silently
// redirect it elsewhere. The credential's base_url only fills in when the
// app left it unset.
func (e *Engine) resolveByokAuth(ctx context.Context, brain schema.Brain, appID, userID string) (apiKey, baseURL string, resolved bool) {
	apiKey, baseURL = extractEmbeddedAuth(brain)
	if apiKey == "" {
		apiKey = e.appSecretKey(brain, appID, userID)
	}
	appBaseURL := baseURL
	if e.CredResolver != nil {
		if uk, ub, ok := e.CredResolver.Lookup(ctx, userID, brain.Provider); ok {
			apiKey = uk
			if appBaseURL == "" && ub != "" {
				baseURL = ub
			}
			resolved = true
		}
	}
	return apiKey, baseURL, resolved
}

// fallbackAfterRetries is how many retries a refusing provider gets before the
// turn moves to the fallback brain.
var fallbackAfterRetries = 2

// fallbackWorthy says when a turn moves to the agent's fallback brain: at once
// when the primary cannot be billed, and after a couple of retries when the
// provider keeps refusing (rate limit, overload, outage).
func fallbackWorthy(category string, retries int) bool {
	switch category {
	case "billing":
		return true
	case "rate_limit", "rate_limited", "service_unavailable", "unavailable", "provider", "provider_error":
		return retries >= fallbackAfterRetries && retries < MaxTurnRetries
	}
	return false
}

// applyBrainFallback points req at agent.Brain.Fallback after the primary
// brain failed on a billing/quota error. Only called from the retry loop's
// error branch - never on the success path, and never a second time in the
// same turn (the caller gates on usingFallback), so it adds no cost to the
// common case.
func (e *Engine) applyBrainFallback(ctx context.Context, in TurnInput, tr *turn.Turn, agent *schema.Agent, req *llm.ChatRequest, byok bool, cause error) {
	fb := agent.Brain.Fallback
	if e.Logger != nil {
		e.Logger.Info("runtime: llm_fallback",
			slog.String("turn_id", tr.ID),
			slog.String("primary", agent.Brain.Provider+"/"+agent.Brain.Model),
			slog.String("fallback", fb.Provider+"/"+fb.Model),
			slog.String("cause", cause.Error()))
	}
	req.Provider = fb.Provider
	req.Model = fb.Model
	req.ExtraBody = extraBody(*fb)
	if fb.Backend != "" {
		req.Backend = string(fb.Backend)
	}
	if byok {
		if apiKey, baseURL, _ := e.resolveByokAuth(ctx, *fb, in.AppID, in.UserID); apiKey != "" || baseURL != "" {
			req.APIKey = apiKey
			req.BaseURL = baseURL
		}
	}
}

func (e *Engine) sessionModules(sessionID string) []string {
	if e.SessionModules == nil || sessionID == "" {
		return nil
	}
	return e.SessionModules(sessionID)
}

func (e *Engine) connectorScopes(sessionID string) []string {
	if e.ConnectorScopes == nil || sessionID == "" {
		return nil
	}
	return e.ConnectorScopes(sessionID)
}

// approvalOutcome is the result of an action the person declined or has not decided on yet. The agent reads it as an
// error, so it stops; Metadata["approval"] tells observers it is a person's decision, not a failure of the tool.
func approvalOutcome(decision, message string) *ToolOutcome {
	return &ToolOutcome{Status: "errored", Error: message, Metadata: map[string]any{"approval": decision}}
}

func DeniedApprovalMessage(reason string) string {
	msg := "The person declined this action, so it was not run. Do not retry it and do not try another way to do it. Tell them it was not done and ask what they want instead."
	if reason = strings.TrimSpace(reason); reason != "" {
		msg += " Their reason: " + reason
	}
	return msg
}

// AnsweredApprovalMessage is the result of an action whose card the user left for a message. The message is in the
// conversation right after it, or comes at the next turn when it was already queued.
const AnsweredApprovalMessage = "Not run, and not refused: the user wrote a message instead of deciding on this action. Their message is their answer. If it is in the conversation now, follow it; if not, end your turn without calling this tool again, and it comes next. A message never approves an action: if they still want it, even as they word it now, call the tool again and they approve it on a new card."

const ParkedApprovalMessage = "The user has not answered yet. This request stays pending with no deadline and they can approve it at any time, even tomorrow. Stop here: do not retry it, do not try another way, do not conclude and do not change the task status. You will be resumed in this same session with their decision."
