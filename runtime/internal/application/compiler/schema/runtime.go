package schema

type RuntimeBlock struct {
	Mode                     Mode                 `yaml:"mode,omitempty" json:"mode,omitempty"`
	EntryAgent               string               `yaml:"entry_agent,omitempty" json:"entry_agent,omitempty"`
	MaxTurns                 int                  `yaml:"max_turns,omitempty" json:"max_turns,omitempty"`
	Timeout                  float64              `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	WorkdirMode              WorkdirMode          `yaml:"workdir_mode,omitempty" json:"workdir_mode,omitempty"`
	Workdir                  string               `yaml:"workdir,omitempty" json:"workdir,omitempty"`
	Modes                    map[string]ModeDef   `yaml:"modes,omitempty" json:"modes,omitempty"`
	Input                    *InputConfig         `yaml:"input,omitempty" json:"input,omitempty"`
	Output                   *OutputConfig        `yaml:"output,omitempty" json:"output,omitempty"`
	Triggers                 []TriggerConfig      `yaml:"triggers,omitempty" json:"triggers,omitempty"`
	SessionMode              SessionMode          `yaml:"session_mode,omitempty" json:"session_mode,omitempty"`
	MaxSessionsPerUser       int                  `yaml:"max_sessions_per_user,omitempty" json:"max_sessions_per_user,omitempty"`
	MaxConcurrentActivations int                  `yaml:"max_concurrent_activations,omitempty" json:"max_concurrent_activations,omitempty"`
	PayloadSchema            *PayloadSchemaConfig `yaml:"payload_schema,omitempty" json:"payload_schema,omitempty"`
	Pipeline                 []PipelineStep       `yaml:"pipeline,omitempty" json:"pipeline,omitempty"`
	Context                  *ContextConfig       `yaml:"context,omitempty" json:"context,omitempty"`
	DirectModules            []string             `yaml:"direct_modules,omitempty" json:"direct_modules,omitempty"`
	ToolInjection            ToolInjection        `yaml:"tool_injection,omitempty" json:"tool_injection,omitempty"`
	ToolFocus                *ToolFocus           `yaml:"tool_focus,omitempty" json:"tool_focus,omitempty"`
	Hooks                    []Hook               `yaml:"hooks,omitempty" json:"hooks,omitempty"`
	MaxStopRetries           *int                 `yaml:"max_stop_retries,omitempty" json:"max_stop_retries,omitempty"`
	Watchers                 bool                 `yaml:"watchers,omitempty" json:"watchers,omitempty"`
	DefaultChannel           string               `yaml:"default_channel,omitempty" json:"default_channel,omitempty"`
	ModelFollowsApp          bool                 `yaml:"model_follows_app,omitempty" json:"model_follows_app,omitempty"`
	SessionTitles            *bool                `yaml:"session_titles,omitempty" json:"session_titles,omitempty"`
	Middleware               []MiddlewareEntry    `yaml:"middleware,omitempty" json:"middleware,omitempty"`
	Workbench                *bool                `yaml:"workbench,omitempty" json:"workbench,omitempty"`
	WorkbenchMaxChars        int                  `yaml:"workbench_max_chars,omitempty" json:"workbench_max_chars,omitempty"`
	WorkbenchReflection      *bool                `yaml:"workbench_reflection,omitempty" json:"workbench_reflection,omitempty"`
	WorkbenchErrorMemory     *bool                `yaml:"workbench_error_memory,omitempty" json:"workbench_error_memory,omitempty"`
	Flow                     *FlowConfig          `yaml:"flow,omitempty" json:"flow,omitempty"`
	MidTurnMessages          MidTurnMode          `yaml:"mid_turn_messages,omitempty" json:"mid_turn_messages,omitempty"`
	DefaultMode              string               `yaml:"default_mode,omitempty" json:"default_mode,omitempty"`
	// AgentCanSwitchMode: when true (and the app declares `modes`), the agent is
	// given a `change_mode` tool so it can move between modes itself during a
	// turn, instead of the user being the only one who can switch. Off by
	// default - a mode switch changes the whole turn (which tools are allowed,
	// the prompt), so it stays opt-in per app.
	AgentCanSwitchMode bool          `yaml:"agent_can_switch_mode,omitempty" json:"agent_can_switch_mode,omitempty"`
	ModesOrder         []string      `yaml:"-" json:"modes_order,omitempty"`
	Locked             *LockedConfig `yaml:"locked,omitempty" json:"locked,omitempty"`

	SubAgents *SubAgentsConfig `yaml:"sub_agents,omitempty" json:"sub_agents,omitempty"`
}

type SubAgentsConfig struct {
	MaxDepth     *int    `yaml:"max_depth,omitempty" json:"max_depth,omitempty"`
	MaxParallel  int     `yaml:"max_parallel,omitempty" json:"max_parallel,omitempty"`
	MaxRuns      int     `yaml:"max_runs,omitempty" json:"max_runs,omitempty"`
	RunTimeout   float64 `yaml:"run_timeout,omitempty" json:"run_timeout,omitempty"`
	RunMaxTokens int64   `yaml:"run_max_tokens,omitempty" json:"run_max_tokens,omitempty"`
}

type ToolFocus struct {
	Core   []string `yaml:"core,omitempty" json:"core,omitempty"`
	Budget int      `yaml:"budget,omitempty" json:"budget,omitempty"`
	// AddUsed says when a tool the agent found or ran joins the model's tool list: immediately (the default: at the
	// next step), or at_compaction. Each change of the list makes the provider read the whole prompt again, uncached;
	// until then the agent calls the tool through execute_tool.
	AddUsed ToolFocusAddUsed `yaml:"add_used,omitempty" json:"add_used,omitempty"`
	// MaxIdleSearches is how many searches in a row, in one turn, may lead to no call of a tool they found. Past it,
	// search_tools tells the agent that no tool does the job. 0, the default, sets no limit.
	MaxIdleSearches int `yaml:"max_idle_searches,omitempty" json:"max_idle_searches,omitempty"`
}

// MaxIdleSearchesOf is the agent's setting, else the app's; 0 means no limit.
func MaxIdleSearchesOf(rt *RuntimeBlock, agent *Agent) int {
	if agent != nil && agent.ToolFocus != nil && agent.ToolFocus.MaxIdleSearches > 0 {
		return agent.ToolFocus.MaxIdleSearches
	}
	if rt != nil && rt.ToolFocus != nil {
		return rt.ToolFocus.MaxIdleSearches
	}
	return 0
}

// ToolFocusAddUsed is when a tool the conversation ran joins the model's tool list.
type ToolFocusAddUsed string

const (
	AddUsedImmediately  ToolFocusAddUsed = "immediately"
	AddUsedAtCompaction ToolFocusAddUsed = "at_compaction"
)

// AllToolFocusAddUsed lists the values of tool_focus.add_used.
var AllToolFocusAddUsed = []ToolFocusAddUsed{AddUsedImmediately, AddUsedAtCompaction}

// AddUsedOf is the agent's setting, else the app's, else immediately.
func AddUsedOf(rt *RuntimeBlock, agent *Agent) ToolFocusAddUsed {
	if agent != nil && agent.ToolFocus != nil && agent.ToolFocus.AddUsed != "" {
		return agent.ToolFocus.AddUsed
	}
	if rt != nil && rt.ToolFocus != nil && rt.ToolFocus.AddUsed != "" {
		return rt.ToolFocus.AddUsed
	}
	return AddUsedImmediately
}

type LockedConfig struct {
	BYOK         *bool `yaml:"byok,omitempty" json:"byok,omitempty"`
	BYOKEditable *bool `yaml:"byok_editable,omitempty" json:"byok_editable,omitempty"`
}

type ModeDef struct {
	Label        string              `yaml:"label,omitempty" json:"label,omitempty"`
	Description  string              `yaml:"description,omitempty" json:"description,omitempty"`
	Icon         string              `yaml:"icon,omitempty" json:"icon,omitempty"`
	Accent       string              `yaml:"accent,omitempty" json:"accent,omitempty"`
	MaxTurns     *int                `yaml:"max_turns,omitempty" json:"max_turns,omitempty"`
	Timeout      *float64            `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	SystemPrompt string              `yaml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	ToolGrants   []CapabilityGrant   `yaml:"tool_grants,omitempty" json:"tool_grants,omitempty"`
	I18n         map[string]ModeI18n `yaml:"i18n,omitempty" json:"i18n,omitempty"`
}

type ModeI18n struct {
	Label       string `yaml:"label,omitempty" json:"label,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

type InputConfig struct {
	Type        InputType `yaml:"type,omitempty" json:"type,omitempty"`
	Accept      []string  `yaml:"accept,omitempty" json:"accept,omitempty"`
	MaxSize     string    `yaml:"max_size,omitempty" json:"max_size,omitempty"`
	Description string    `yaml:"description,omitempty" json:"description,omitempty"`
	Required    *bool     `yaml:"required,omitempty" json:"required,omitempty"`
}

type OutputConfig struct {
	Type        OutputType     `yaml:"type,omitempty" json:"type,omitempty"`
	Format      string         `yaml:"format,omitempty" json:"format,omitempty"`
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	SchemaDef   map[string]any `yaml:"schema_def,omitempty" json:"schema_def,omitempty"`
}

type TriggerConfig struct {
	ID         string      `yaml:"id" json:"id"`
	Type       TriggerType `yaml:"type" json:"type"`
	Schedule   string      `yaml:"schedule,omitempty" json:"schedule,omitempty"`
	Paths      []string    `yaml:"paths,omitempty" json:"paths,omitempty"`
	Path       string      `yaml:"path,omitempty" json:"path,omitempty"`
	Method     HTTPMethod  `yaml:"method,omitempty" json:"method,omitempty"`
	Port       int         `yaml:"port,omitempty" json:"port,omitempty"`
	Message    string      `yaml:"message,omitempty" json:"message,omitempty"`
	Routing    Routing     `yaml:"routing,omitempty" json:"routing,omitempty"`
	RoutingKey string      `yaml:"routing_key,omitempty" json:"routing_key,omitempty"`
}

type PipelineStep struct {
	App      string `yaml:"app" json:"app"`
	Input    string `yaml:"input,omitempty" json:"input,omitempty"`
	OutputAs string `yaml:"output_as,omitempty" json:"output_as,omitempty"`
	Optional bool   `yaml:"optional,omitempty" json:"optional,omitempty"`
}

type PayloadSchemaConfig struct {
	Prompt   map[string]any       `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Metadata []PayloadFieldConfig `yaml:"metadata,omitempty" json:"metadata,omitempty"`
}

type PayloadFieldConfig struct {
	Name        string           `yaml:"name" json:"name"`
	Label       string           `yaml:"label,omitempty" json:"label,omitempty"`
	Type        PayloadFieldType `yaml:"type,omitempty" json:"type,omitempty"`
	Required    bool             `yaml:"required,omitempty" json:"required,omitempty"`
	Default     any              `yaml:"default,omitempty" json:"default,omitempty"`
	Description string           `yaml:"description,omitempty" json:"description,omitempty"`
	Placeholder string           `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
	Options     []string         `yaml:"options,omitempty" json:"options,omitempty"`
	Min         *float64         `yaml:"min,omitempty" json:"min,omitempty"`
	Max         *float64         `yaml:"max,omitempty" json:"max,omitempty"`
}

type ContextConfig struct {
	MaxTokens          int             `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
	OutputReserved     int             `yaml:"output_reserved,omitempty" json:"output_reserved,omitempty"`
	Strategy           ContextStrategy `yaml:"strategy,omitempty" json:"strategy,omitempty"`
	KeepRecent         int             `yaml:"keep_recent,omitempty" json:"keep_recent,omitempty"`
	CompressionTrigger float64         `yaml:"compression_trigger,omitempty" json:"compression_trigger,omitempty"`
	SummaryMaxTokens   int             `yaml:"summary_max_tokens,omitempty" json:"summary_max_tokens,omitempty"`
	AutoCompact        *bool           `yaml:"auto_compact,omitempty" json:"auto_compact,omitempty"`
	SummaryBrain       *Brain          `yaml:"summary_brain,omitempty" json:"summary_brain,omitempty"`

	// Observation masking — trims verbose OLD tool results in the LLM view (never
	// the durable history), keeping the agent's reasoning + the tool-call
	// structure intact. Zero-value fields fall back to the daemon defaults.
	// ObsKeepRecent: how many of the most recent tool results are kept in full.
	// ObsMinChars: only results at least this long get condensed.
	// ObsHeadChars / ObsTailChars: kept head + tail of a condensed result.
	// ObsClearBatch: results condensed together (default: ObsKeepRecent), so the
	// provider's prompt cache is rewritten once per batch, not on every result.
	// ObsIdleMinutes: condense only behind a pause this long, when the provider's
	// cache has expired. It replaces ObsClearBatch.
	ObsKeepRecent  int `yaml:"obs_keep_recent,omitempty" json:"obs_keep_recent,omitempty"`
	ObsMinChars    int `yaml:"obs_min_chars,omitempty" json:"obs_min_chars,omitempty"`
	ObsHeadChars   int `yaml:"obs_head_chars,omitempty" json:"obs_head_chars,omitempty"`
	ObsTailChars   int `yaml:"obs_tail_chars,omitempty" json:"obs_tail_chars,omitempty"`
	ObsClearBatch  int `yaml:"obs_clear_batch,omitempty" json:"obs_clear_batch,omitempty"`
	ObsIdleMinutes int `yaml:"obs_idle_minutes,omitempty" json:"obs_idle_minutes,omitempty"`
	// ObsOldResults says what stays of a condensed result: its start and end
	// (excerpt, the default), or one line that tells the agent to call the tool
	// again (note).
	ObsOldResults ObsOldResults `yaml:"obs_old_results,omitempty" json:"obs_old_results,omitempty"`

	// CompactionTarget is the fraction of the window compaction aims to shrink
	// the total context down to (default 0.30). On a small window where the
	// fixed system+tools already exceed the target, compaction can't reach it —
	// it then keeps only a minimal budget (the last exchange) and reduces as
	// much as it can. 0 falls back to the daemon default.
	CompactionTarget float64 `yaml:"compaction_target,omitempty" json:"compaction_target,omitempty"`

	Memory ContextMemory `yaml:"memory,omitempty" json:"memory,omitempty"`
}

// ObsOldResults is what stays of an old tool result in the model's view.
type ObsOldResults string

const (
	ObsOldResultsExcerpt ObsOldResults = "excerpt"
	ObsOldResultsNote    ObsOldResults = "note"
)

// AllObsOldResults lists the values of context.obs_old_results.
var AllObsOldResults = []ObsOldResults{ObsOldResultsExcerpt, ObsOldResultsNote}

type ContextMemory string

const (
	ContextMemorySession ContextMemory = "session"
	ContextMemoryShared  ContextMemory = "shared"
)

type MiddlewareEntry struct {
	Name    string         `yaml:"name" json:"name"`
	Enabled *bool          `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Config  map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}
