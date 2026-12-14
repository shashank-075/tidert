package schema

// SchemaVersion is the version of the manifest format this runtime compiles.
// A manifest names it in schema_version; a manifest without it is read as
// this version.
const SchemaVersion = 1

// legacySchemaVersion is the number this same format carried before TideRT's
// first release. It is accepted, with a warning, while manifests move to 1.
const legacySchemaVersion = 2

// LegacySchemaVersion reports whether v is the former number of version 1.
func LegacySchemaVersion(v int) bool { return v == legacySchemaVersion }

type AppDefinition struct {
	SchemaVersion   int                    `yaml:"schema_version,omitempty" json:"schema_version,omitempty"`
	App             AppMeta                `yaml:"app" json:"app"`
	Runtime         *RuntimeBlock          `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	Agents          []Agent                `yaml:"agents,omitempty" json:"agents,omitempty"`
	Tools           *ToolsBlock            `yaml:"tools,omitempty" json:"tools,omitempty"`
	Security        *SecurityBlock         `yaml:"security,omitempty" json:"security,omitempty"`
	UI              *UIBlock               `yaml:"ui,omitempty" json:"ui,omitempty"`
	Dev             *DevBlock              `yaml:"dev,omitempty" json:"dev,omitempty"`
	Flow            *FlowConfig            `yaml:"flow,omitempty" json:"flow,omitempty"`
	Templates       []TemplateBlock        `yaml:"templates,omitempty" json:"templates,omitempty"`
	Requirements    []Requirement          `yaml:"requirements,omitempty" json:"requirements,omitempty"`
	Context         *ContextBlock          `yaml:"context,omitempty" json:"context,omitempty"`
	Documents       []DocumentDecl         `yaml:"documents,omitempty" json:"documents,omitempty"`
	Docs            *DocsBlock             `yaml:"docs,omitempty" json:"docs,omitempty"`
	ModulesTop      map[string]ModuleBlock `yaml:"modules,omitempty" json:"modules,omitempty"`
	CapabilitiesTop *CapabilitiesConfig    `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	Messaging       *MessagingBlock        `yaml:"messaging,omitempty" json:"messaging,omitempty"`
	Channel         *ChannelBlock          `yaml:"channel,omitempty" json:"channel,omitempty"`
	Voice           *VoiceBlock            `yaml:"voice,omitempty" json:"voice,omitempty"`
}

// ChannelBlock marks this app as a CHANNEL: a shared conversation (Slack-style)
// that groups EXISTING installed agents by reference into one thread + one
// shared workdir. It COMPOSES agents, it does not author them (Agents stays
// empty). The router delivers only addressed messages (@handle / @all) into each
// member's own session, which is bound to the shared workdir at launch.
type ChannelBlock struct {
	// Mission is channel context injected into every member's turn.
	Mission string `yaml:"mission,omitempty" json:"mission,omitempty"`
	// Entry is the member handle that receives a message with no @mention.
	Entry string `yaml:"entry,omitempty" json:"entry,omitempty"`
	// MaxRoundsPerMessage caps autonomous agent turns per human message (anti-loop).
	MaxRoundsPerMessage int               `yaml:"max_rounds_per_message,omitempty" json:"max_rounds_per_message,omitempty"`
	Lifecycle           *ChannelLifecycle `yaml:"lifecycle,omitempty" json:"lifecycle,omitempty"`
	Members             []ChannelMember   `yaml:"members,omitempty" json:"members,omitempty"`
	// Rules are the owner's standing instructions for every member; they override a member's habits.
	Rules string `yaml:"rules,omitempty" json:"rules,omitempty"`
	// Folders is the filing plan of the shared working directory.
	Folders []ChannelFolder `yaml:"folders,omitempty" json:"folders,omitempty"`
	// CodeFolder is the subfolder of a project that holds its code, so the
	// project folder itself keeps everything else. Empty = "Code".
	CodeFolder string `yaml:"code_folder,omitempty" json:"code_folder,omitempty"`
}

// ChannelFolder is one folder of a channel's filing plan and what belongs in it.
type ChannelFolder struct {
	Path    string `yaml:"path" json:"path"`
	Purpose string `yaml:"purpose,omitempty" json:"purpose,omitempty"`
}

// ChannelMember references one installed app as a participant of the channel.
type ChannelMember struct {
	Handle   string        `yaml:"handle" json:"handle"`                         // @handle, unique in the channel
	AppID    string        `yaml:"app_id" json:"app_id"`                         // installed app to run
	AgentID  string        `yaml:"agent_id,omitempty" json:"agent_id,omitempty"` // optional; default = the app's entry agent
	Avatar   string        `yaml:"avatar,omitempty" json:"avatar,omitempty"`     // emoji or an image asset/url
	Role     string        `yaml:"role,omitempty" json:"role,omitempty"`         // role instructions injected into this member's turn
	Model    string        `yaml:"model,omitempty" json:"model,omitempty"`       // optional model for this member; default = the app's brain
	Mode     string        `yaml:"mode,omitempty" json:"mode,omitempty"`         // optional mode this member's turns run in; default = the app's default mode
	Identity string        `yaml:"identity,omitempty" json:"identity,omitempty"`
	Budget   *MemberBudget `yaml:"budget,omitempty" json:"budget,omitempty"`
	Rules    string        `yaml:"rules,omitempty" json:"rules,omitempty"` // the owner's instructions for this member only
}

type MemberBudget struct {
	USD          float64  `yaml:"usd" json:"usd"`
	Days         int      `yaml:"days,omitempty" json:"days,omitempty"`
	AlertPercent int      `yaml:"alert_percent,omitempty" json:"alert_percent,omitempty"`
	OnLimit      string   `yaml:"on_limit,omitempty" json:"on_limit,omitempty"`
	AppliesTo    []string `yaml:"applies_to,omitempty" json:"applies_to,omitempty"`
}

const (
	BudgetDefaultDays  = 30
	BudgetMaxDays      = 90
	BudgetDefaultAlert = 80
	BudgetPauseNew     = "pause_new"
	BudgetNotifyOnly   = "notify_only"
	BudgetForTasks     = "tasks"
	BudgetForReviews   = "reviews"
	BudgetForMessages  = "messages"
)

var (
	BudgetActions    = []string{BudgetPauseNew, BudgetNotifyOnly}
	BudgetActivities = []string{BudgetForTasks, BudgetForReviews, BudgetForMessages}
)

func (b *MemberBudget) Normalized() MemberBudget {
	out := MemberBudget{Days: BudgetDefaultDays, AlertPercent: BudgetDefaultAlert, OnLimit: BudgetPauseNew, AppliesTo: []string{BudgetForTasks, BudgetForReviews}}
	if b == nil {
		return out
	}
	out.USD = b.USD
	if b.Days > 0 {
		out.Days = min(b.Days, BudgetMaxDays)
	}
	if b.AlertPercent > 0 {
		out.AlertPercent = min(b.AlertPercent, 100)
	}
	if b.OnLimit != "" {
		out.OnLimit = b.OnLimit
	}
	if b.AppliesTo != nil {
		out.AppliesTo = b.AppliesTo
	}
	return out
}

func (b MemberBudget) Covers(activity string) bool {
	for _, a := range b.AppliesTo {
		if a == activity {
			return true
		}
	}
	return false
}

// ChannelLifecycle: whether the channel owner allows editing membership at runtime.
type ChannelLifecycle struct {
	CanAddMembers    bool `yaml:"can_add_members,omitempty" json:"can_add_members,omitempty"`
	CanRemoveMembers bool `yaml:"can_remove_members,omitempty" json:"can_remove_members,omitempty"`
}

// MessagingBlock governs inter-agent messaging (ask_agent / reply). Optional.
// AllowedTargets restricts which apps this app may message: empty/absent means
// any app in the SAME workspace (the workspace boundary is always enforced
// regardless); when set, only the listed app ids may be addressed.
type MessagingBlock struct {
	AllowedTargets []string `yaml:"allowed_targets,omitempty" json:"allowed_targets,omitempty"`
}

type TemplateBlock struct {
	ID           string `yaml:"id" json:"id"`
	Name         string `yaml:"name" json:"name"`
	Description  string `yaml:"description,omitempty" json:"description,omitempty"`
	SeedDir      string `yaml:"seed_dir" json:"seed_dir"`
	SystemPrompt string `yaml:"system_prompt" json:"system_prompt"`
	// Default marks the template auto-seeded into a fresh workdir when the user
	// starts a session WITHOUT explicitly picking a template. For apps built
	// around a single scaffold (e.g. a site the agent edits), this makes the
	// project always present on the first turn — no picker click. Only the first
	// default template is used; it seeds only while the workdir is still empty.
	Default bool `yaml:"default,omitempty" json:"default,omitempty"`
}
