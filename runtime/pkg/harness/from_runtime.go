package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/hooks"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

func NewAgentRunID(logicalID string) string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	suffix := hex.EncodeToString(b[:])
	if logicalID == "" {
		return "agent#" + suffix
	}
	if i := strings.IndexByte(logicalID, '#'); i >= 0 {
		logicalID = logicalID[:i]
	}
	return logicalID + "#" + suffix
}

type BackgroundNotifier interface {
	DrainNotifications(sessionID string) []BackgroundNotification
}

type BackgroundNotification interface {
	Message() string
}

type PathPolicySource interface {
	PathPolicyFor(appID, sessionID string) (workdir.PathPolicy, bool)
}

type Runner interface {
	Run(ctx context.Context, in TurnInput) (*TurnResult, error)
}

type OneShotInvoker interface {
	InvokeOneShot(ctx context.Context, req OneShotInvokeRequest) (*OneShotInvokeResult, error)
}

type HistoryRecall struct {
	Transcript  func(sessionID string) ([]sessionstore.Message, error)
	MaxHits     int
	SnippetSize int
	ReadChars   int
}

type RecallHit struct {
	Session string
	Seq     uint64
	Part    int
	Time    int64
	Role    string
	Text    string
	Score   float64
}

type Recall struct {
	Search   func(sessionID, query string, k int) ([]RecallHit, bool)
	MaxHits  int
	Share    float64
	MaxBytes int
	OnTools  bool
	ToolMax  int
	QueryMax int
}

type EmergencyCompactor interface {
	CompactSession(ctx context.Context, sessionID, strategy string, keepLast int) error
}

type PromptCounter interface {
	CountTexts(ctx context.Context, sessionID, provider, model string, texts []string) ([]int, error)
}

type CredentialResolver interface {
	Lookup(ctx context.Context, userID, provider string) (apiKey, baseURL string, ok bool)
}

type AppSecretLookup interface {
	Get(appID, key string) (string, bool)
	// GetForUser resolves a secret scoped to THIS user — the running turn's
	// {{secret.X}} must use the turn's own user, never an app-level lookup that
	// could return another user's credential.
	GetForUser(userID, appID, key string) (string, bool)
}

type MediaGenerator interface {
	GenerateImage(ctx context.Context, model, prompt, bearer string) ([]llm.ContentPart, error)
	GenerateVideo(ctx context.Context, model, prompt, bearer string) ([]llm.ContentPart, error)
}

type TurnInput struct {
	AppID     string
	SessionID string
	UserJWT   string
	UserID    string
	Mode      string

	Skill string

	Template string

	AgentID string

	AgentRunID string

	SubAgent bool

	SkipFlowEntry bool

	ClientMessageID string
	Message         string
	// Speaker is the message's sessionstore.ExtraSpeaker; empty for the user's own words.
	Speaker string

	AttachmentCount int

	MessageSeq uint64

	// ClientContext is what the HOST APP that embeds this agent declared about the
	// current visitor/page/app-state (see ctxinject "client_context"). Per-turn,
	// transient, never persisted. Nil for every non-embed turn, so it costs
	// nothing there.
	ClientContext map[string]any
	TraceParent   string

	Focus FocusRequest
}

type TurnResult struct {
	Seq     uint64
	Content string
	TurnID  string
}

type HookSource interface {
	ForApp(appID string) *hooks.Engine
	ForAgent(appID, agentID string) []schema.Hook
}

var ErrTurnSafetyCutoff = errors.New("turn safety cutoff exceeded (no progress)")

type turnKeepaliveKey struct{}

func WithTurnKeepalive(ctx context.Context, fn func()) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, turnKeepaliveKey{}, fn)
}

func PingTurnKeepalive(ctx context.Context) {
	if fn, ok := ctx.Value(turnKeepaliveKey{}).(func()); ok && fn != nil {
		fn()
	}
}

const DefaultOneShotTimeout = 15 * time.Minute

var (
	ErrOneShotAppNotFound          = errors.New("one_shot: target app not found")
	ErrOneShotNotOneShotMode       = errors.New("one_shot: target app is not runtime.mode: one_shot")
	ErrOneShotInputRequired        = errors.New("one_shot: input is required")
	ErrOneShotInputInvalid         = errors.New("one_shot: input does not match runtime.input contract")
	ErrOneShotInputUnsupported     = errors.New("one_shot: runtime.input.type is not carryable over this string-only transport")
	ErrOneShotOutputSchemaMismatch = errors.New("one_shot: output does not match runtime.output.schema_def")
	ErrOneShotDepthExceeded        = errors.New("one_shot: max chain depth exceeded")
)

type OneShotInvokeRequest struct {
	CallerAppID string
	TargetAppID string
	UserID      string
	UserJWT     string
	Input       string
	Timeout     time.Duration
}

type OneShotInvokeResult struct {
	Content string
	JSON    any
}

type ToolSpecLookup interface {
	// LookupToolSpec returns the spec of a tool as this app sees it for this user.
	LookupToolSpec(appID, userID, module, action string) *tool.Spec
}

type SubAgentSpec struct {
	AppID         string
	ParentSession string
	UserID        string

	UserJWT string

	ClientContext map[string]any
	TraceParent   string

	AgentID string
	RunID   string

	Task       string
	MemorySeed string

	Depth int

	InheritContext bool

	SkipFlowEntry bool
}

type AgentResult struct {
	RunID      string `json:"run_id"`
	AgentID    string `json:"agent_id"`
	Session    string `json:"session"`
	Status     string `json:"status"`
	Content    string `json:"content"`
	Error      string `json:"error,omitempty"`
	TokensIn   int64  `json:"tokens_in"`
	TokensOut  int64  `json:"tokens_out"`
	DurationMs int64  `json:"duration_ms"`
}

type SkillContent struct {
	Command     string
	Description string
	Content     string
	// Absolute directory the skill's files live in (scripts, templates, assets),
	// so the agent can reference them by full path from the document workdir.
	Dir string
}

type Recorder interface {
	AddLLMCall(promptTokens, completionTokens int)
	AddToolCall(toolName string)
}

type recorderKey struct{}

func WithRecorder(ctx context.Context, r Recorder) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, recorderKey{}, r)
}

func RecorderFromContext(ctx context.Context) Recorder {
	r, _ := ctx.Value(recorderKey{}).(Recorder)
	return r
}

type ToolDispatcher interface {
	Dispatch(ctx context.Context, call ToolInvocation) ToolOutcome
}

type ToolInvocation struct {
	CallID    string
	Name      string
	Args      map[string]any
	AppID     string
	AgentID   string
	UserID    string
	SessionID string

	AgentRunID string

	UserJWT string

	ClientContext map[string]any
	TraceParent   string
}

type ToolOutcome struct {
	Status     string
	Parts      []sessionstore.MessagePart
	Error      string
	DurationMs int64
	Diff       *tool.DiffView
	Metadata   map[string]any
	// Files are what the tool gives to the user. The model does not read them.
	Files []sessionstore.BlobRef
}

type BlobLoader interface {
	LoadBlob(ctx context.Context, hash string) ([]byte, error)
}
