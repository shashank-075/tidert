package runtime

import (
	"context"

	"github.com/tidert/tidert/harness/internal/runtime/context/injection"
	"github.com/tidert/tidert/harness/internal/runtime/context/prompt"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

type ContextBuilder interface {
	BuildFor(ctx context.Context, in ContextRequest) (ContextResult, error)
}

type ContextRequest struct {
	App   *appmgr.RuntimeApp
	Agent *schema.Agent

	AppName    string
	AppVersion string
	UserID     string

	Focus injection.FocusRequest

	// UsedTools are the tools this conversation already ran, most recent first (usedTools). A focused agent gets
	// them back in its list on every later turn, within the focus budget, instead of searching for them again.
	UsedTools []string

	MemoryEnabled bool

	HistoryEnabled bool

	AgentEnabled bool

	CallAppEnabled  bool
	AskUserEnabled  bool
	UseSkillEnabled bool
	AgentMsgEnabled bool
	// RequestConnectionEnabled: the app grants context_builder.request_connection
	// by name (agents that build other agents).
	RequestConnectionEnabled bool
	RequestSecretEnabled     bool
	ReportProblemEnabled     bool

	Memory *prompt.WorkingMemoryView

	// ConnectorApps are extra app ids whose associated connector tools are merged
	// after the session app's own (a channel member session gets its channel's).
	ConnectorApps []string

	ExtraModules []string
}

type ContextResult struct {
	Tools        []llm.ToolSpec
	SystemPrompt string
	Mode         string

	Reachable    []llm.ToolSpec
	UnknownFocus []string
}
