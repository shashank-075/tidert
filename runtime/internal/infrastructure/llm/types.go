package llm

import "time"

type ChatRequest struct {
	BYOK     bool   `json:"byok,omitempty"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	APIKey   string `json:"api_key,omitempty"`
	UserJWT  string `json:"user_jwt,omitempty"`
	BaseURL  string `json:"base_url,omitempty"`
	// Backend declares the wire dialect to speak when Provider alone can't
	// tell bifrost (see bifrost.ResolveProvider/applyProviderProtocol) -
	// "openai_compat" (default), "anthropic", or "github_copilot".
	Backend         string         `json:"backend,omitempty"`
	Messages        []ChatMessage  `json:"messages"`
	Tools           []ToolSpec     `json:"tools,omitempty"`
	ExtraBody       map[string]any `json:"extra_body,omitempty"`
	Stream          bool           `json:"stream,omitempty"`
	Temperature     *float64       `json:"temperature,omitempty"`
	MaxTokens       *int           `json:"max_tokens,omitempty"`
	TopP            *float64       `json:"top_p,omitempty"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	Timeout         time.Duration  `json:"timeout,omitempty"`
	CorrelationID   string         `json:"correlation_id,omitempty"`
	TraceParent     string         `json:"trace_parent,omitempty"`
	AppID           string         `json:"app_id,omitempty"`
	AppOrigin       string         `json:"app_origin,omitempty"`
	SessionID       string         `json:"session_id,omitempty"`
	UserID          string         `json:"user_id,omitempty"`
	AgentID         string         `json:"agent_id,omitempty"`
	AgentRole       string         `json:"agent_role,omitempty"`
	OneShot         bool           `json:"one_shot,omitempty"`
	Attribution     bool           `json:"attribution,omitempty"`
}

type ChatMessage struct {
	Role             string         `json:"role"`
	Content          string         `json:"content,omitempty"`
	Parts            []ContentPart  `json:"parts,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	ToolCalls        []ChatToolCall `json:"tool_calls,omitempty"`
	Name             string         `json:"name,omitempty"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	CacheControl     *CacheControl  `json:"cache_control,omitempty"`
}

type CacheControl struct {
	Type string `json:"type"`
}

type ContentPart struct {
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	Mime      string `json:"mime,omitempty"`
	Data      []byte `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
	Name      string `json:"name,omitempty"`
	Thumbnail string `json:"thumbnail,omitempty"`
	// Detail is OpenAI's per-image vision fidelity hint (low/high/auto) - see
	// internal/infrastructure/llm/bifrost/content_blocks.go, which forwards it to bifrost's
	// own ChatInputImage.Detail (that field already existed there; TideRT
	// never populated it).
	Detail       string        `json:"detail,omitempty"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`
}

const (
	ContentTypeText  = "text"
	ContentTypeImage = "image"
	ContentTypeAudio = "audio"
	ContentTypeVideo = "video"
	ContentTypeFile  = "file"
)

type ChatToolCall struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

type ChatToolCallDelta struct {
	Index     int    `json:"index"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	ArgsChars int    `json:"args_chars,omitempty"`
	Args      string `json:"args,omitempty"`
}

const ArgsArrayKey = "__args_array"

type ToolSpec struct {
	Name         string         `json:"name"`
	Description  string         `json:"description,omitempty"`
	Parameters   map[string]any `json:"parameters,omitempty"`
	CacheControl *CacheControl  `json:"cache_control,omitempty"`
	Canonical    string         `json:"-"`
}

type ChatResponse struct {
	Content            string         `json:"content,omitempty"`
	ToolCalls          []ChatToolCall `json:"tool_calls,omitempty"`
	FinishReason       string         `json:"finish_reason,omitempty"`
	Model              string         `json:"model,omitempty"`
	Usage              Usage          `json:"usage"`
	ReasoningStartedAt int64          `json:"reasoning_started_at,omitempty"`
	ReasoningEndedAt   int64          `json:"reasoning_ended_at,omitempty"`
	ReasoningContent   string         `json:"reasoning_content,omitempty"`
	OutputMedia        []ContentPart  `json:"output_media,omitempty"`
}

// VideoRequest is the BYOK video-generation RPC's request shape - a
// deliberately separate, compact type rather than reusing ChatRequest
// (which carries a full Messages/Tools chat shape this doesn't need). See
// Service.GenerateVideo in service.go and bifrost.Service.VideoGeneration.
type VideoRequest struct {
	Provider      string        `json:"provider"`
	Model         string        `json:"model"`
	Prompt        string        `json:"prompt"`
	BYOK          bool          `json:"byok,omitempty"`
	APIKey        string        `json:"api_key,omitempty"`
	BaseURL       string        `json:"base_url,omitempty"`
	UserJWT       string        `json:"user_jwt,omitempty"`
	Timeout       time.Duration `json:"timeout,omitempty"`
	CorrelationID string        `json:"correlation_id,omitempty"`
	AppID         string        `json:"app_id,omitempty"`
	AppOrigin     string        `json:"app_origin,omitempty"`
	SessionID     string        `json:"session_id,omitempty"`
	UserID        string        `json:"user_id,omitempty"`
	AgentID       string        `json:"agent_id,omitempty"`
	AgentRole     string        `json:"agent_role,omitempty"`
}

// VideoResponse is the BYOK video-generation RPC's response shape (see
// Service.GenerateVideo in service.go and bifrost.Service.VideoGeneration).
type VideoResponse struct {
	Media []ContentPart `json:"media,omitempty"`
}

type ChatChunk struct {
	Delta          string              `json:"delta,omitempty"`
	ToolCalls      []ChatToolCall      `json:"tool_calls,omitempty"`
	FinishReason   string              `json:"finish_reason,omitempty"`
	Usage          *Usage              `json:"usage,omitempty"`
	Error          string              `json:"error,omitempty"`
	ReasoningDelta string              `json:"reasoning_delta,omitempty"`
	ToolCallDeltas []ChatToolCallDelta `json:"tool_call_deltas,omitempty"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	ReasoningTokens  int `json:"reasoning_tokens,omitempty"`
	TotalTokens      int `json:"total_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

// Plus is the usage of two calls together: a turn's cost is the sum of every model call it made.
func (u Usage) Plus(o Usage) Usage {
	return Usage{
		PromptTokens:     u.PromptTokens + o.PromptTokens,
		CompletionTokens: u.CompletionTokens + o.CompletionTokens,
		ReasoningTokens:  u.ReasoningTokens + o.ReasoningTokens,
		TotalTokens:      u.TotalTokens + o.TotalTokens,
		CacheReadTokens:  u.CacheReadTokens + o.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens + o.CacheWriteTokens,
	}
}

type EmbedRequest struct {
	BYOK     bool          `json:"byok,omitempty"`
	Provider string        `json:"provider"`
	Model    string        `json:"model"`
	APIKey   string        `json:"api_key,omitempty"`
	UserJWT  string        `json:"user_jwt,omitempty"`
	BaseURL  string        `json:"base_url,omitempty"`
	Input    []string      `json:"input"`
	Timeout  time.Duration `json:"timeout,omitempty"`
}

type EmbedResponse struct {
	Embeddings [][]float64 `json:"embeddings"`
	Model      string      `json:"model"`
	Usage      Usage       `json:"usage"`
}

type ListProvidersResponse struct {
	Providers []ProviderInfo `json:"providers"`
}

type ProviderInfo struct {
	Name         string   `json:"name"`
	Modalities   []string `json:"modalities"`
	GatewayReady bool     `json:"gateway_ready"`
}
