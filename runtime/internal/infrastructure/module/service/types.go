package service

import (
	"context"
	"encoding/json"

	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

type InvokeRequest struct {
	ModuleID string `json:"module_id"`

	ToolName string `json:"tool_name"`

	Params json.RawMessage `json:"params,omitempty"`

	RequestID string `json:"request_id,omitempty"`

	DeadlineMs int64 `json:"deadline_ms,omitempty"`

	AppID     string `json:"app_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`

	AppDir string `json:"app_dir,omitempty"`

	Config json.RawMessage `json:"config,omitempty"`

	AuthContext *AuthContext `json:"auth,omitempty"`

	CallID        string         `json:"call_id,omitempty"`
	ClientContext map[string]any `json:"client_context,omitempty"`
	ApprovalCard  bool           `json:"approval_card,omitempty"`
	ScreenCall    bool           `json:"screen_call,omitempty"`

	Input *pkgmodule.ToolInput `json:"input,omitempty"`
}

type AuthContext struct {
	Token        string `json:"token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	EnvTokenVar  string `json:"env_token_var,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	Provider     string `json:"provider,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	Visitor      string `json:"visitor,omitempty"`
}

type AuthChallenge struct {
	Provider string `json:"provider"`
	ServerID string `json:"server_id"`
	AuthURL  string `json:"auth_url"`
	State    string `json:"state"`
}

type AuthResolver interface {
	ResolveAuth(ctx context.Context, userID, appID, moduleID, toolName string) (*AuthContext, *AuthChallenge, error)
}

type InvokeResponse struct {
	Result tool.Result `json:"result"`

	// Parts are the images and other media of the result, which tool.Result leaves out of its JSON.
	Parts []ResultPart `json:"parts,omitempty"`

	RequestID string `json:"request_id,omitempty"`

	DurationMs int64 `json:"duration_ms,omitempty"`
}

type ManifestsRequest struct{}

type ManifestsResponse struct {
	Modules []domainmodule.Manifest `json:"modules"`

	WorkerID string `json:"worker_id,omitempty"`
}

type ToolsRequest struct {
	ModuleID string          `json:"module_id"`
	AppID    string          `json:"app_id,omitempty"`
	AgentID  string          `json:"agent_id,omitempty"`
	UserID   string          `json:"user_id,omitempty"`
	Config   json.RawMessage `json:"config,omitempty"`

	AuthContext *AuthContext `json:"auth,omitempty"`
	// ListingAuth is the caller's credential for each of the app's servers.
	ListingAuth map[string]*AuthContext `json:"listing_auth,omitempty"`
}

type ToolsResponse struct {
	ModuleID string      `json:"module_id"`
	Tools    []tool.Spec `json:"tools"`
	WorkerID string      `json:"worker_id,omitempty"`
}

type ResultPart struct {
	tool.OutputPart
	Data []byte `json:"data,omitempty"`
}

// NewInvokeResponse carries a result with its media.
func NewInvokeResponse(res tool.Result) *InvokeResponse {
	out := &InvokeResponse{Result: res}
	for _, p := range res.OutputParts {
		out.Parts = append(out.Parts, ResultPart{OutputPart: p, Data: p.Bytes})
	}
	return out
}

// ToolResult is the result as the module gave it.
func (r *InvokeResponse) ToolResult() tool.Result {
	res := r.Result
	if len(res.OutputParts) > 0 {
		return res
	}
	for _, p := range r.Parts {
		p.Bytes = p.Data
		res.OutputParts = append(res.OutputParts, p.OutputPart)
	}
	return res
}
