package schema

type UIBlock struct {
	Theme          map[string]string     `yaml:"theme,omitempty" json:"theme,omitempty"`
	Features       map[string]bool       `yaml:"features,omitempty" json:"features,omitempty"`
	Workspace      *WorkspaceBlock       `yaml:"workspace,omitempty" json:"workspace,omitempty"`
	SlashCommands  []SlashCommand        `yaml:"slash_commands,omitempty" json:"slash_commands,omitempty"`
	QuickPrompts   []QuickPrompt         `yaml:"quick_prompts,omitempty" json:"quick_prompts,omitempty"`
	Greeting       string                `yaml:"greeting,omitempty" json:"greeting,omitempty"`
	Composer       *ChatComposerBlock    `yaml:"composer,omitempty" json:"composer,omitempty"`
	Density        Density               `yaml:"density,omitempty" json:"density,omitempty"`
	Thinking       *ChatThinkingBlock    `yaml:"thinking,omitempty" json:"thinking,omitempty"`
	ToolCalls      *ChatToolCallsBlock   `yaml:"tool_calls,omitempty" json:"tool_calls,omitempty"`
	Visual         *ChatVisualBlock      `yaml:"visual,omitempty" json:"visual,omitempty"`
	Widgets        *WidgetsConfig        `yaml:"widgets,omitempty" json:"widgets,omitempty"`
	Slots          *SlotsConfig          `yaml:"slots,omitempty" json:"slots,omitempty"`
	Activity       *ActivityPanelBlock   `yaml:"activity,omitempty" json:"activity,omitempty"`
	ToolRenderers  *ToolRenderersConfig  `yaml:"tool_renderers,omitempty" json:"tool_renderers,omitempty"`
	MessageActions *MessageActionsConfig `yaml:"message_actions,omitempty" json:"message_actions,omitempty"`
	ContextRing    *ContextRingBlock     `yaml:"context_ring,omitempty" json:"context_ring,omitempty"`
	AgentRendering *AgentRenderingBlock  `yaml:"agent_rendering,omitempty" json:"agent_rendering,omitempty"`
	ClientTools    []ClientTool          `yaml:"client_tools,omitempty" json:"client_tools,omitempty"`
}

// ClientTool is a tool the agent calls and the app's own web interface runs
// (add to cart, open a page, read what is on screen). With Display, the call
// returns at once and the app only renders its arguments (generative UI).
type ClientTool struct {
	Name        string         `yaml:"name" json:"name"`
	Description string         `yaml:"description" json:"description"`
	Parameters  map[string]any `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	Display     bool           `yaml:"display,omitempty" json:"display,omitempty"`
	// Timeout, in seconds, for the app's answer (not for Display). Default 60.
	Timeout int `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// AgentRenderingBlock is the app-level default for the Cursor-style
// "agent" chat rendering (response pinned at top, thinking/tool-calls/
// approvals stream in a live activity zone below). A per-user client
// preference (chat-render-mode.ts) can still override this per app; this
// is only the starting point a fresh session gets.
type AgentRenderingBlock struct {
	// Enabled turns agent rendering on for this app. Defaults false -
	// classic top-to-bottom rendering unless explicitly turned on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// CollapseAfterTurn folds the activity zone into a compact "Thought
	// for Xs - N steps" summary once the turn ends. Only relevant when
	// Enabled is true. Defaults true.
	CollapseAfterTurn *bool `yaml:"collapse_after_turn,omitempty" json:"collapse_after_turn,omitempty"`
}

type ContextRingBlock struct {
	// Enabled is the ring's own on/off switch - self-contained, like
	// ToolRenderersConfig/MessageActionsConfig, rather than split across
	// this block and a separate ui.features.context_ring flag.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Detail controls whether clicking the ring opens the context detail
	// panel. false leaves a passive gauge - percentage only, no click.
	Detail *bool `yaml:"detail,omitempty" json:"detail,omitempty"`
	// AllowModelChange controls whether the model name/settings control
	// inside the (open) detail panel can open the model-picker dialog.
	// Defaults false on the client (deny unless explicitly turned on) -
	// an "Allow X" toggle that permits X while unchecked would be lying
	// about what it does. Only relevant when Detail is true.
	AllowModelChange *bool `yaml:"allow_model_change,omitempty" json:"allow_model_change,omitempty"`
}

// ToolRendererEntry names an ui.widgets.inline pane to swap in for a
// tool-call chip. Ref, not the widget tree itself: renderers stay reusable.
type ToolRendererEntry struct {
	Ref string `yaml:"ref" json:"ref"`
}

type ToolRenderersConfig struct {
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Exact tool FQN (e.g. "web.search") -> renderer.
	ByName map[string]ToolRendererEntry `yaml:"by_name,omitempty" json:"by_name,omitempty"`
	// Regex over the tool FQN -> renderer.
	ByPattern       map[string]ToolRendererEntry `yaml:"by_pattern,omitempty" json:"by_pattern,omitempty"`
	FallbackOnError *bool                        `yaml:"fallback_on_error,omitempty" json:"fallback_on_error,omitempty"`
}

type MessageActionsMatch struct {
	Role         string `yaml:"role,omitempty" json:"role,omitempty"`
	ToolUsed     string `yaml:"tool_used,omitempty" json:"tool_used,omitempty"`
	ToolPattern  string `yaml:"tool_pattern,omitempty" json:"tool_pattern,omitempty"`
	ContentRegex string `yaml:"content_regex,omitempty" json:"content_regex,omitempty"`
	HasToolCalls *bool  `yaml:"has_tool_calls,omitempty" json:"has_tool_calls,omitempty"`
}

type MessageActionsRule struct {
	Match MessageActionsMatch `yaml:"match,omitempty" json:"match,omitempty"`
	Ref   string              `yaml:"ref" json:"ref"`
}

type MessageActionsConfig struct {
	Enabled         bool                 `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Rules           []MessageActionsRule `yaml:"rules,omitempty" json:"rules,omitempty"`
	FallbackOnError *bool                `yaml:"fallback_on_error,omitempty" json:"fallback_on_error,omitempty"`
}

type SlashCommand struct {
	Command     string         `yaml:"command" json:"command"`
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	Template    string         `yaml:"template,omitempty" json:"template,omitempty"`
	Action      map[string]any `yaml:"action,omitempty" json:"action,omitempty"`
}

type WorkspaceBlock struct {
	RenderMode          RenderMode          `yaml:"render_mode,omitempty" json:"render_mode,omitempty"`
	EntryFile           string              `yaml:"entry_file,omitempty" json:"entry_file,omitempty"`
	Title               string              `yaml:"title,omitempty" json:"title,omitempty"`
	Position            Position            `yaml:"position,omitempty" json:"position,omitempty"`
	WidthPct            int                 `yaml:"width_pct,omitempty" json:"width_pct,omitempty"`
	AutoOpenOnFirstTool *bool               `yaml:"auto_open_on_first_tool,omitempty" json:"auto_open_on_first_tool,omitempty"`
	DefaultOpen         bool                `yaml:"default_open,omitempty" json:"default_open,omitempty"`
	PreviewChrome       *PreviewChromeBlock `yaml:"preview_chrome,omitempty" json:"preview_chrome,omitempty"`
	DefaultView         WorkspaceView       `yaml:"default_view,omitempty" json:"default_view,omitempty"`
	HiddenViews         []WorkspaceView     `yaml:"hidden_views,omitempty" json:"hidden_views,omitempty"`
	// ShownViews explicitly turns on the "code", "changes", "preview", and
	// "project" (Deploy/Database/SEO) tabs, which are otherwise hidden by
	// default like every other opt-in ui: surface. (Activity/Documents have
	// their own gates - real content or ui.activity.enabled - and ignore this
	// list.)
	ShownViews    []WorkspaceView `yaml:"shown_views,omitempty" json:"shown_views,omitempty"`
	SourceControl string          `yaml:"source_control,omitempty" json:"source_control,omitempty"`
	// DiffStatsBar shows the small "+ins -del" pill above the composer,
	// summarizing pending workspace changes with a jump-to-Code affordance.
	// Hidden by default like every other opt-in ui: surface, and only ever
	// shown if the app also has the Code view reachable (shown_views).
	DiffStatsBar bool `yaml:"diff_stats_bar,omitempty" json:"diff_stats_bar,omitempty"`
}

type PreviewChromeBlock struct {
	Enabled        *bool      `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Refresh        *bool      `yaml:"refresh,omitempty" json:"refresh,omitempty"`
	OpenInNewTab   *bool      `yaml:"open_in_new_tab,omitempty" json:"open_in_new_tab,omitempty"`
	ViewportToggle bool       `yaml:"viewport_toggle,omitempty" json:"viewport_toggle,omitempty"`
	URLBar         URLBarMode `yaml:"url_bar,omitempty" json:"url_bar,omitempty"`
}

type ChatThinkingBlock struct {
	Visible          *bool `yaml:"visible,omitempty" json:"visible,omitempty"`
	CollapsedDefault *bool `yaml:"collapsed_default,omitempty" json:"collapsed_default,omitempty"`
}

type ChatToolCallsBlock struct {
	ShowSilent    *bool                `yaml:"show_silent,omitempty" json:"show_silent,omitempty"`
	InjectIntent  *bool                `yaml:"inject_intent,omitempty" json:"inject_intent,omitempty"`
	HideDetails   *bool                `yaml:"hide_details,omitempty" json:"hide_details,omitempty"`
	StrictMode    *bool                `yaml:"strict_mode,omitempty" json:"strict_mode,omitempty"`
	IntentPhrases *IntentPhrasesConfig `yaml:"intent_phrases,omitempty" json:"intent_phrases,omitempty"`
}

type IntentPhrasesConfig struct {
	Source IntentPhrasesSource        `yaml:"source,omitempty" json:"source,omitempty"`
	LLM    *IntentPhrasesLLMConfig    `yaml:"llm,omitempty" json:"llm,omitempty"`
	Static *IntentPhrasesStaticConfig `yaml:"static,omitempty" json:"static,omitempty"`
}

type IntentPhrasesLLMConfig struct {
	GatewayModel   string  `yaml:"gateway_model,omitempty" json:"gateway_model,omitempty"`
	MaxPhrases     int     `yaml:"max_phrases,omitempty" json:"max_phrases,omitempty"`
	MinPhrases     int     `yaml:"min_phrases,omitempty" json:"min_phrases,omitempty"`
	TimeoutSeconds float64 `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`
	Prompt         string  `yaml:"prompt,omitempty" json:"prompt,omitempty"`
}

type IntentPhrasesStaticConfig struct {
	Phases map[string][]string `yaml:"phases,omitempty" json:"phases,omitempty"`
}

type ChatComposerBlock struct {
	FileUpload          *bool `yaml:"file_upload,omitempty" json:"file_upload,omitempty"`
	Voice               *bool `yaml:"voice,omitempty" json:"voice,omitempty"`
	SlashCommands       *bool `yaml:"slash_commands,omitempty" json:"slash_commands,omitempty"`
	QuickPromptsVisible *bool `yaml:"quick_prompts_visible,omitempty" json:"quick_prompts_visible,omitempty"`
}

type ChatVisualBlock struct {
	Accent string `yaml:"accent,omitempty" json:"accent,omitempty"`
	// FontScale multiplies the chat text scale for this app's chat only
	// (the thinking block keeps its own size). 1.0 (unset) is the normal
	// reading size - the client clamps to [0.85, 1.4].
	FontScale *float64 `yaml:"font_scale,omitempty" json:"font_scale,omitempty"`
}

type ActivityPanelBlock struct {
	Enabled         *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Title           string `yaml:"title,omitempty" json:"title,omitempty"`
	ShowRunning     *bool  `yaml:"show_running,omitempty" json:"show_running,omitempty"`
	ShowRecent      *bool  `yaml:"show_recent,omitempty" json:"show_recent,omitempty"`
	ShowStats       *bool  `yaml:"show_stats,omitempty" json:"show_stats,omitempty"`
	ShowBgTasks     *bool  `yaml:"show_bg_tasks,omitempty" json:"show_bg_tasks,omitempty"`
	MaxRecent       int    `yaml:"max_recent,omitempty" json:"max_recent,omitempty"`
	AutoOpenOnSpawn bool   `yaml:"auto_open_on_spawn,omitempty" json:"auto_open_on_spawn,omitempty"`
}

type SlotsConfig struct {
	Header       *SlotEntry `yaml:"header,omitempty" json:"header,omitempty"`
	SidebarLeft  *SlotEntry `yaml:"sidebar_left,omitempty" json:"sidebar_left,omitempty"`
	SidebarRight *SlotEntry `yaml:"sidebar_right,omitempty" json:"sidebar_right,omitempty"`
	FooterLeft   *SlotEntry `yaml:"footer_left,omitempty" json:"footer_left,omitempty"`
	FooterRight  *SlotEntry `yaml:"footer_right,omitempty" json:"footer_right,omitempty"`
}

type SlotEntry struct {
	Kind string `yaml:"kind,omitempty" json:"kind,omitempty"`
	Ref  string `yaml:"ref,omitempty" json:"ref,omitempty"`
}

type WidgetsConfig struct {
	Version       int                       `yaml:"version,omitempty" json:"version,omitempty"`
	ChatSide      map[string]any            `yaml:"chat_side,omitempty" json:"chat_side,omitempty"`
	WorkspaceTabs []map[string]any          `yaml:"workspace_tabs,omitempty" json:"workspace_tabs,omitempty"`
	Modals        map[string]map[string]any `yaml:"modals,omitempty" json:"modals,omitempty"`
	Inline        map[string]map[string]any `yaml:"inline,omitempty" json:"inline,omitempty"`
}
