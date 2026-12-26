package models

import (
	"time"

	"github.com/google/uuid"
)

type App struct {
	AppID       string `gorm:"size:128;primaryKey"`
	Name        string `gorm:"size:256"`
	Version     string `gorm:"size:64"`
	Description string `gorm:"type:text"`

	Category  string `gorm:"size:64;index"`
	Author    string `gorm:"size:128"`
	ShortName string `gorm:"size:64"`
	Icon      string `gorm:"size:256"`
	Color     string `gorm:"size:16"`

	DisplayName string `gorm:"size:64"`

	// I18n carries the app.yaml `i18n` block verbatim as JSON (per-locale
	// name/short_name/description overrides). Empty for apps that declare none —
	// the frontend then uses Name/Description as today. Additive, never read by
	// the daemon itself.
	I18n string `gorm:"type:text"`

	Enabled bool `gorm:"not null"`

	BYOK bool `gorm:"not null;default:false"`

	BYOKUserSet bool `gorm:"column:byok_user_set;not null;default:false"`

	// Visibility gates catalogue privacy. Default production = legacy behaviour.
	// debug installs are runnable by OwnerUserID only and hidden from other users' lists.
	Visibility string `gorm:"size:32;not null;default:production;index"`

	// Hidden keeps the app out of the user-facing catalog (home / agents list)
	// while it stays runnable when opened directly (internal agents like
	// an assistant reached only from inside another app). Sourced from
	// app.yaml `app.hidden`.
	Hidden bool `gorm:"not null;default:false"`

	// RemovedAt marks an app its owner removed: it stays disabled and out of
	// every list, but nothing is erased (bundle, sessions and files are kept
	// for audit). Nil = not removed.
	RemovedAt *time.Time `gorm:"index"`

	// OwnerUserID is the installing user for Craft installs and test installs. Empty for
	// classic builtins / anonymous installs. Kept on promote so ?mine=1 can list
	// "apps I started" without a second table.
	OwnerUserID string `gorm:"size:128;index"`

	// LegacyPublic grandfathers a production app that was already installed
	// before per-owner visibility shipped - it stays visible to everyone,
	// same as before, instead of suddenly becoming private to OwnerUserID.
	// Backfilled once in db/migrate.go; never set true for new installs.
	LegacyPublic bool `gorm:"not null;default:false"`

	// TeamID shares this app with every active member of that team, in
	// addition to OwnerUserID. Empty = private to the owner. At most one
	// team per app; see Team/TeamMember below.
	TeamID string `gorm:"size:64;index"`

	// PublisherUserID is immutable after the first insert, unlike OwnerUserID.
	PublisherUserID string `gorm:"size:128;index"`

	// Origin tags how the install was created: "" (legacy), studio, craft, builtin, hub.
	// Forward-compat for listing Craft projects without a schema break later.
	Origin string `gorm:"size:32;index"`

	// Source is the URI the app was installed from ("hub://publisher/package",
	// "builtin://chat", a local path). Without it an upgrade has nowhere to
	// fetch from: the client cannot know where an app came from, so it could
	// only guess, and every upgrade failed on an empty source.
	Source string `gorm:"size:512"`

	// LatestKnownVersion is the last version the background version-check
	// job saw published at the app's Source. Empty until the first check
	// succeeds, or if the app isn't hub-sourced. Never fetched inline on
	// GET /api/apps - that endpoint just reads this cached column.
	LatestKnownVersion string `gorm:"size:64"`
	// LatestCheckedAt is when LatestKnownVersion was last refreshed. Nil
	// until the first check runs.
	LatestCheckedAt *time.Time

	InstalledAt time.Time
	UpdatedAt   time.Time
}

func (App) TableName() string { return "apps" }

type AppInstall struct {
	ID              uint   `gorm:"primaryKey"`
	AppID           string `gorm:"size:128;not null;uniqueIndex:idx_appinstall_app_user,priority:1"`
	UserID          string `gorm:"size:128;not null;uniqueIndex:idx_appinstall_app_user,priority:2"`
	Status          string `gorm:"size:32;not null;default:active"`
	Source          string `gorm:"size:32"`
	ManifestVersion string `gorm:"size:64"`
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (AppInstall) TableName() string { return "app_installs" }

type Team struct {
	ID          string `gorm:"size:64;primaryKey"`
	Name        string `gorm:"size:128;not null"`
	OwnerUserID string `gorm:"size:128;not null;index"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Team) TableName() string { return "teams" }

type TeamMember struct {
	ID     uint   `gorm:"primaryKey"`
	TeamID string `gorm:"size:64;not null;uniqueIndex:idx_teammember_team_user,priority:1"`
	// Its own index too: every request reads a user's teams by user_id alone, which the pair index cannot serve.
	UserID string `gorm:"size:128;not null;uniqueIndex:idx_teammember_team_user,priority:2;index:idx_teammember_user"`
	// Role: owner | member.
	Role string `gorm:"size:32;not null;default:member"`
	// Status: active | invited. Every member is inserted active today
	// (no invite/accept flow yet); kept as a real column so that flow can
	// land later without a migration.
	Status    string `gorm:"size:32;not null;default:active"`
	InvitedBy string `gorm:"size:128"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (TeamMember) TableName() string { return "team_members" }

type Credential struct {
	ID        uuid.UUID `gorm:"type:char(36);primaryKey"`
	UserID    string    `gorm:"size:128;not null;uniqueIndex:idx_cred_user_provider,priority:1"`
	Provider  string    `gorm:"size:128;not null;uniqueIndex:idx_cred_user_provider,priority:2"`
	Fields    []byte    `gorm:"type:text"`
	CreatedAt time.Time
	UpdatedAt time.Time

	// RenewingUntil is set, in Unix seconds, by the one instance that renews the token.
	RenewingUntil int64 `gorm:"not null;default:0"`
}

func (Credential) TableName() string { return "credentials" }

type UserCredential struct {
	ID           string `gorm:"size:64;primaryKey"`
	UserID       string `gorm:"size:128;not null;index:idx_ucred_user_provider,priority:1"`
	ProviderName string `gorm:"size:128;not null;index:idx_ucred_user_provider,priority:2"`
	ProviderType string `gorm:"size:32;not null"`
	Name         string `gorm:"size:64;not null"`
	Label        string `gorm:"size:64;not null"`
	Sealed       string `gorm:"type:text"`
	DisplayMeta  []byte `gorm:"type:text"`
	Status       string `gorm:"size:32;not null"`

	ExpiresAt       *time.Time
	LastValidatedAt *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (UserCredential) TableName() string { return "user_credentials" }

type UserModuleConfig struct {
	ID        string `gorm:"size:64;primaryKey"`
	UserID    string `gorm:"size:128;not null;uniqueIndex:idx_umodcfg_user_app_module,priority:1"`
	AppID     string `gorm:"size:128;not null;uniqueIndex:idx_umodcfg_user_app_module,priority:2"`
	ModuleID  string `gorm:"size:128;not null;uniqueIndex:idx_umodcfg_user_app_module,priority:3"`
	Sealed    string `gorm:"type:text"`
	UpdatedAt time.Time
}

func (UserModuleConfig) TableName() string { return "user_module_config" }

type UserAppSecret struct {
	ID        uint   `gorm:"primaryKey"`
	UserID    string `gorm:"size:128;not null;uniqueIndex:idx_uappsec_user_app_key,priority:1"`
	AppID     string `gorm:"size:128;not null;uniqueIndex:idx_uappsec_user_app_key,priority:2"`
	Key       string `gorm:"size:128;not null;uniqueIndex:idx_uappsec_user_app_key,priority:3"`
	Sealed    string `gorm:"type:text"`
	UpdatedAt time.Time
}

// MessageFeedback is a user's 👍/👎 on a single assistant response. One row per
// (user, app, session, message): re-rating upserts, un-rating deletes the row.
// AppID is indexed on its own so per-agent feedback aggregates cheaply.
type MessageFeedback struct {
	ID        uint   `gorm:"primaryKey"`
	UserID    string `gorm:"size:128;not null;uniqueIndex:idx_msgfb_user_session_msg,priority:1"`
	SessionID string `gorm:"size:128;not null;uniqueIndex:idx_msgfb_user_session_msg,priority:2"`
	MessageID string `gorm:"size:128;not null;uniqueIndex:idx_msgfb_user_session_msg,priority:3"`
	AppID     string `gorm:"size:128;not null;index"`
	Rating    string `gorm:"size:8;not null"` // "up" | "down"
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (UserAppSecret) TableName() string { return "user_app_secret" }

type UserAppModelDefault struct {
	ID               uint   `gorm:"primaryKey"`
	UserID           string `gorm:"size:128;not null;uniqueIndex:idx_uamd_user_app_agent,priority:1"`
	AppID            string `gorm:"size:128;not null;uniqueIndex:idx_uamd_user_app_agent,priority:2"`
	AgentID          string `gorm:"size:128;not null;uniqueIndex:idx_uamd_user_app_agent,priority:3"`
	Model            string `gorm:"size:256;not null"`
	MaxContextTokens int
	MaxOutputTokens  int
	UpdatedAt        time.Time
}

func (UserAppModelDefault) TableName() string { return "user_app_model_default" }

type OAuthState struct {
	State        string    `gorm:"size:128;primaryKey"`
	UserID       string    `gorm:"size:128;not null;index"`
	AppID        string    `gorm:"size:128;not null"`
	Provider     string    `gorm:"size:128;not null"`
	ServerID     string    `gorm:"size:128;not null"`
	Verifier     []byte    `gorm:"type:text"`
	Nonce        string    `gorm:"size:128"`
	RedirectURI  string    `gorm:"size:512"`
	ClientID     string    `gorm:"size:256"`
	ClientSecret []byte    `gorm:"type:text"`
	ReturnTo     string    `gorm:"size:2048"`
	ExpiresAt    time.Time `gorm:"index"`
	CreatedAt    time.Time
}

func (OAuthState) TableName() string { return "oauth_state" }

type OAuthClient struct {
	Issuer          string `gorm:"size:512;primaryKey"`
	ClientID        string `gorm:"size:512;not null"`
	ClientSecret    []byte `gorm:"type:text"`
	RegistrationURI string `gorm:"size:512"`
	Metadata        []byte `gorm:"type:text"`
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (OAuthClient) TableName() string { return "oauth_clients" }

type AuditLog struct {
	ID        uint64    `gorm:"primaryKey;autoIncrement"`
	Timestamp time.Time `gorm:"index"`
	UserID    string    `gorm:"size:128;index"`
	Action    string    `gorm:"size:128;not null"`
	Module    string    `gorm:"size:128"`
	Result    string    `gorm:"size:32;not null"`
	Metadata  []byte    `gorm:"type:text"`
}

func (AuditLog) TableName() string { return "audit_log" }

type ModuleState struct {
	ID         uint64 `gorm:"primaryKey;autoIncrement"`
	ModuleID   string `gorm:"size:128;not null;uniqueIndex:idx_modstate_module_app,priority:1"`
	AppID      string `gorm:"size:128;not null;uniqueIndex:idx_modstate_module_app,priority:2"`
	State      string `gorm:"size:32;not null"`
	Config     []byte `gorm:"type:text"`
	LastUpdate time.Time
}

func (ModuleState) TableName() string { return "module_state" }

type UserSkill struct {
	ID           string `gorm:"size:64;primaryKey"`
	UserID       string `gorm:"size:128;not null;uniqueIndex:idx_uskill_user_app_name,priority:1"`
	AppID        string `gorm:"size:128;not null;uniqueIndex:idx_uskill_user_app_name,priority:2"`
	Name         string `gorm:"size:64;not null;uniqueIndex:idx_uskill_user_app_name,priority:3"`
	Description  string `gorm:"size:300;not null;default:''"`
	Instructions string `gorm:"type:text;not null"`
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (UserSkill) TableName() string { return "user_skills" }

type UserSnippet struct {
	ID        string   `gorm:"size:64;primaryKey"`
	UserID    string   `gorm:"size:128;not null;index:idx_usnip_user_app,priority:1"`
	AppID     string   `gorm:"size:128;not null;index:idx_usnip_user_app,priority:2"`
	Title     string   `gorm:"size:200;not null"`
	Body      string   `gorm:"type:text;not null"`
	Emoji     string   `gorm:"size:16;not null;default:''"`
	Tags      []string `gorm:"serializer:json"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (UserSnippet) TableName() string { return "user_snippets" }

type ManagedMCPServer struct {
	ID          string            `gorm:"size:64;primaryKey"`
	UserID      string            `gorm:"size:128;not null;uniqueIndex:idx_mcpsrv_user_server,priority:1"`
	ServerID    string            `gorm:"size:128;not null;uniqueIndex:idx_mcpsrv_user_server,priority:2"`
	DisplayName string            `gorm:"size:200;not null;default:''"`
	Source      string            `gorm:"size:32;not null;default:''"`
	Transport   string            `gorm:"size:32;not null;default:'stdio'"`
	Command     string            `gorm:"size:512"`
	Args        []string          `gorm:"serializer:json"`
	URL         string            `gorm:"size:1024"`
	Env         map[string]string `gorm:"serializer:json"`
	Secrets     []byte            `gorm:"type:text"`
	AuthType    string            `gorm:"size:32;not null;default:''"`
	Package     string            `gorm:"size:256"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (ManagedMCPServer) TableName() string { return "managed_mcp_servers" }

// KnowledgeBase: OwnerScope is a prefixed scope ("team:<id>" | "user:<id>") and
// is the only thing that resolves the vector namespace (Silo per scope).
type KnowledgeBase struct {
	ID         string `gorm:"size:64;primaryKey"`
	Name       string `gorm:"size:200;not null"`
	OwnerScope string `gorm:"size:160;not null;index"`
	EmbedModel string `gorm:"size:128;not null;default:''"`
	Dim        int    `gorm:"not null;default:0"`
	Backend    string `gorm:"size:32;not null;default:'qdrant'"`
	CreatedBy  string `gorm:"size:128;not null"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (KnowledgeBase) TableName() string { return "knowledge_bases" }

// AgentDirective is a dated part of an agent's role in one business: "for the
// next 7 days, take every trial request on WhatsApp". It joins the agent's
// system prompt between StartsAt and EndsAt, ahead of everything else. An empty
// IdentityID means the whole team of that owner.
type AgentDirective struct {
	ID         string     `gorm:"size:64;primaryKey"`
	OwnerScope string     `gorm:"size:160;not null;index:idx_agent_directive_owner,priority:1"`
	IdentityID string     `gorm:"size:64;not null;default:'';index:idx_agent_directive_owner,priority:2"`
	Title      string     `gorm:"size:200;not null"`
	Text       string     `gorm:"type:text;not null"`
	StartsAt   time.Time  `gorm:"not null"`
	EndsAt     *time.Time `gorm:"index"`
	CreatedBy  string     `gorm:"size:128;not null;default:''"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
	RemovedAt  *time.Time `gorm:"index"`
}

func (AgentDirective) TableName() string { return "agent_directives" }

type AgentIdentity struct {
	ID         string `gorm:"size:64;primaryKey"`
	OwnerScope string `gorm:"size:160;not null;uniqueIndex:idx_agent_identity_handle,priority:1"`
	Handle     string `gorm:"size:64;not null;uniqueIndex:idx_agent_identity_handle,priority:2"`
	Name       string `gorm:"size:200;not null"`
	Title      string `gorm:"size:200;not null;default:''"`
	Avatar     string `gorm:"size:1000;not null;default:''"`
	Bio        string `gorm:"type:text"`
	Brief      string `gorm:"type:text"`
	Mission    string `gorm:"type:text"`
	JobAnswers string `gorm:"type:text"`
	Guard      string `gorm:"type:text"`
	AppID      string `gorm:"size:128;not null;index"`
	AgentID    string `gorm:"size:128;not null;default:''"`
	Model      string `gorm:"size:128;not null;default:''"`
	Mode       string `gorm:"size:64;not null;default:''"`
	IsDefault  bool   `gorm:"not null;default:false;index"`
	CreatedBy  string `gorm:"size:128;not null"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
	ArchivedAt *time.Time `gorm:"index"`
}

func (AgentIdentity) TableName() string { return "agent_identities" }

type CompanyProfile struct {
	OwnerScope string `gorm:"size:160;primaryKey"`
	Answers    string `gorm:"type:text"`
	UpdatedBy  string `gorm:"size:128;not null;default:''"`
	UpdatedAt  time.Time
}

func (CompanyProfile) TableName() string { return "company_profiles" }

type UserPreference struct {
	UserID    string `gorm:"size:128;primaryKey"`
	Timezone  string `gorm:"size:64;not null;default:''"`
	Manual    bool   `gorm:"not null;default:false"`
	Locale    string `gorm:"size:16;not null;default:''"`
	UpdatedAt time.Time
}

func (UserPreference) TableName() string { return "user_preferences" }

type SessionIdentity struct {
	SessionID  string `gorm:"size:128;primaryKey"`
	UserID     string `gorm:"size:128;not null;index"`
	AppID      string `gorm:"size:128;not null"`
	IdentityID string `gorm:"size:64;not null;index"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (SessionIdentity) TableName() string { return "session_identities" }

type MessageQuote struct {
	ID        uint      `gorm:"primaryKey;autoIncrement"`
	SessionID string    `gorm:"size:128;not null;index"`
	UserID    string    `gorm:"size:128;not null"`
	Quotes    string    `gorm:"type:text"`
	CreatedAt time.Time `gorm:"index"`
}

func (MessageQuote) TableName() string { return "message_quotes" }

// KBGrant attaches a KB to an agent (app) — evaluated only after the caller is
// confirmed in the KB's OwnerScope.
type KBGrant struct {
	ID        uint   `gorm:"primaryKey;autoIncrement"`
	KBID      string `gorm:"size:64;not null;uniqueIndex:idx_kbgrant_kb_app,priority:1"`
	AppID     string `gorm:"size:128;not null;uniqueIndex:idx_kbgrant_kb_app,priority:2"`
	Mode      string `gorm:"size:16;not null;default:'read'"` // read | read_write
	GrantedBy string `gorm:"size:128;not null"`
	CreatedAt time.Time
}

func (KBGrant) TableName() string { return "kb_grants" }

// KBDocument: the management/lineage record for a document in a KB (chunks live
// in the vector store).
type KBDocument struct {
	ID         string `gorm:"size:64;primaryKey"`
	KBID       string `gorm:"size:64;not null;index"`
	Name       string `gorm:"size:400;not null"`
	Folder     string `gorm:"size:400;not null;default:'/'"`
	SourceType string `gorm:"size:32;not null;default:'file'"` // file | folder | website | db
	URL        string `gorm:"size:2048;not null;default:''"`   // crawl root, for SourceType=website
	SourcePath string `gorm:"size:1024;not null;default:''"`   // kept staged file, for SourceType=file (re-index)
	Opts       string `gorm:"type:text"`                       // JSON {files,render_js} website crawl opts (no secrets), for re-index
	AuthEnc    string `gorm:"type:text"`                       // sealed (encrypted) auth headers JSON for a private website, for re-index
	Pages      string `gorm:"type:text"`                       // JSON [{url,chunks}] for website sources (delete map)
	Hash       string `gorm:"size:64;not null;default:''"`
	Status     string `gorm:"size:16;not null;default:'indexing'"` // indexing | ready | failed
	Error      string `gorm:"type:text"`
	Chunks     int    `gorm:"not null;default:0"`
	Bytes      int64  `gorm:"not null;default:0"`
	AddedBy    string `gorm:"size:128;not null"`
	// Scheduled re-crawl (website sources only). Schedule is an interval the
	// owner picks ("off"|"daily"|"weekly"|"monthly"); NextRun is when the
	// background scheduler next re-crawls; Plan snapshots the owner's plan so the
	// background job can resolve quota caps WITHOUT an HTTP request — used-bytes
	// is always recomputed live, so a scheduled crawl can never exceed quota.
	Schedule  string    `gorm:"size:16;not null;default:''"`
	NextRun   time.Time `gorm:"index"`
	Plan      string    `gorm:"size:24;not null;default:''"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (KBDocument) TableName() string { return "kb_documents" }

// AgentMsgCorrelation is a pending inter-agent request: an agent asked another
// agent's session a question and awaits a reply. The row lets reply(message_id)
// route the answer back to the asker's session. Principal is the asker's owner
// (the workspace boundary): a reply is refused unless it comes from the same
// principal, so an inter-agent conversation can never cross workspaces. Rows are
// one-shot (deleted once the reply is delivered). Additive; nothing reads this
// table until the agent-messaging tools are wired.
type AgentMsgCorrelation struct {
	MessageID     string `gorm:"size:64;primaryKey"`
	Principal     string `gorm:"size:128;not null;index"`
	OriginApp     string `gorm:"size:128;not null"`
	OriginAgent   string `gorm:"size:128"`
	OriginSession string `gorm:"size:128;not null"`
	// TargetSession is the session the question was delivered to (or launched).
	// Lets a turn-ended hook match an ended target session back to its pending
	// ask, so a failure can be auto-reported to the origin even if the target
	// never called reply. Indexed for that lookup.
	TargetSession string `gorm:"size:128;index"`
	TargetApp     string `gorm:"size:128"`
	Hops          int    `gorm:"not null;default:0"`
	CreatedAt     time.Time
}

func (AgentMsgCorrelation) TableName() string { return "agent_msg_correlations" }

type WhatsAppLine struct {
	ID            string `gorm:"size:64;primaryKey"`
	UserID        string `gorm:"size:128;not null;index"`
	AppID         string `gorm:"size:128;not null"`
	Identity      string `gorm:"size:64;not null;default:''"`
	PhoneNumberID string `gorm:"size:64;not null;index"`
	Number        string `gorm:"size:32;not null;default:''"`
	Name          string `gorm:"size:160;not null;default:''"`
	VerifyToken   string `gorm:"size:96;not null"`
	Via           string `gorm:"size:16;not null;default:''"`
	ExternalID    string `gorm:"size:64;not null;default:'';index"`
	Problem       string `gorm:"size:32;not null;default:''"`
	ProblemDetail string `gorm:"size:600;not null;default:''"`
	Enabled       bool   `gorm:"not null;default:true"`
	ProblemAt     *time.Time
	CreatedAt     time.Time
}

func (WhatsAppLine) TableName() string { return "whatsapp_lines" }

type WhatsAppThread struct {
	ID           string `gorm:"size:64;primaryKey"`
	LineID       string `gorm:"size:64;not null;index"`
	UserID       string `gorm:"size:128;not null;index"`
	Customer     string `gorm:"size:32;not null;index"`
	Name         string `gorm:"size:160;not null;default:''"`
	SessionID    string `gorm:"size:128;not null;index"`
	SentUpTo     int    `gorm:"not null;default:0"`
	Conversation string `gorm:"size:128;not null;default:''"`
	LastInbound  time.Time
	CreatedAt    time.Time
}

func (WhatsAppThread) TableName() string { return "whatsapp_threads" }

type MetaPage struct {
	ID           string `gorm:"size:64;primaryKey"`
	UserID       string `gorm:"size:128;not null;index"`
	AppID        string `gorm:"size:128;not null"`
	Identity     string `gorm:"size:64;not null;default:''"`
	PageID       string `gorm:"size:64;not null;index"`
	PageName     string `gorm:"size:200;not null;default:''"`
	InstagramID  string `gorm:"size:64;not null;default:'';index"`
	InstagramTag string `gorm:"size:120;not null;default:''"`
	VerifyToken  string `gorm:"size:96;not null"`
	Via          string `gorm:"size:16;not null;default:''"`
	ExternalID   string `gorm:"size:64;not null;default:'';index"`
	Comments     bool   `gorm:"not null;default:true"`
	Enabled      bool   `gorm:"not null;default:true"`
	CreatedAt    time.Time
}

func (MetaPage) TableName() string { return "meta_pages" }

type MetaThread struct {
	ID             string `gorm:"size:64;primaryKey"`
	PageID         string `gorm:"size:64;not null;index"`
	UserID         string `gorm:"size:128;not null;index"`
	Platform       string `gorm:"size:16;not null"`
	Customer       string `gorm:"size:64;not null;index"`
	Name           string `gorm:"size:160;not null;default:''"`
	SessionID      string `gorm:"size:128;not null;index"`
	SentUpTo       int    `gorm:"not null;default:0"`
	PendingComment string `gorm:"size:96;not null;default:''"`
	PendingPost    string `gorm:"size:128;not null;default:''"`
	Conversation   string `gorm:"size:128;not null;default:''"`
	LastInbound    time.Time
	CreatedAt      time.Time
}

func (MetaThread) TableName() string { return "meta_threads" }

type WhatsAppSeen struct {
	MessageID string `gorm:"size:128;primaryKey"`
	CreatedAt time.Time
}

func (WhatsAppSeen) TableName() string { return "whatsapp_seen" }

// WhatsAppInbox keeps a customer's message from the moment it is delivered until it is in their conversation:
// a restart in between (a deploy, a crash) replays it at boot instead of losing it. MessageID is the message's
// key in the conversation ("wa:<id>", "fb:<id>"); Kind says how it came ("wa" from Meta).
type WhatsAppInbox struct {
	MessageID string `gorm:"size:160;primaryKey"`
	Kind      string `gorm:"size:16;not null;default:wa"`
	LineID    string `gorm:"size:128;not null;index"`
	Raw       string `gorm:"type:text;not null"`
	CreatedAt time.Time
	DoneAt    *time.Time `gorm:"index"`
}

func (WhatsAppInbox) TableName() string { return "whatsapp_inbox" }

type TelegramLine struct {
	ID          string `gorm:"size:64;primaryKey"`
	UserID      string `gorm:"size:128;not null;index"`
	AppID       string `gorm:"size:128;not null"`
	Identity    string `gorm:"size:64;not null;default:''"`
	BotID       string `gorm:"size:32;not null;index"`
	Username    string `gorm:"size:64;not null;default:''"`
	Name        string `gorm:"size:160;not null;default:''"`
	SecretToken string `gorm:"size:96;not null"`
	Enabled     bool   `gorm:"not null;default:true"`
	CreatedAt   time.Time
}

func (TelegramLine) TableName() string { return "telegram_lines" }

type TelegramThread struct {
	ID          string `gorm:"size:64;primaryKey"`
	LineID      string `gorm:"size:64;not null;index"`
	UserID      string `gorm:"size:128;not null;index"`
	ChatID      string `gorm:"size:32;not null;index"`
	Name        string `gorm:"size:160;not null;default:''"`
	SessionID   string `gorm:"size:128;not null;index"`
	SentUpTo    int    `gorm:"not null;default:0"`
	LastInbound time.Time
	CreatedAt   time.Time
}

func (TelegramThread) TableName() string { return "telegram_threads" }

type Customer struct {
	ID            string `gorm:"size:64;primaryKey"`
	UserID        string `gorm:"size:128;not null;uniqueIndex:idx_customer_key"`
	Key           string `gorm:"column:customer_key;size:160;not null;uniqueIndex:idx_customer_key"`
	Name          string `gorm:"size:160;not null;default:''"`
	AppID         string `gorm:"size:128;not null;default:''"`
	SessionID     string `gorm:"size:128;not null;index"`
	LastChannel   string `gorm:"size:16;not null;default:''"`
	LastContactAt time.Time
	ForgottenAt   *time.Time
	CreatedAt     time.Time
}

func (Customer) TableName() string { return "customers" }

type OutboundMailDay struct {
	IdentityID string `gorm:"size:64;primaryKey"`
	Day        string `gorm:"size:10;primaryKey"`
	Count      int    `gorm:"not null;default:0"`
}

func (OutboundMailDay) TableName() string { return "outbound_mail_days" }

type OutboundActionDay struct {
	Owner  string `gorm:"size:160;primaryKey"`
	Action string `gorm:"size:64;primaryKey"`
	Day    string `gorm:"size:10;primaryKey"`
	Count  int    `gorm:"not null;default:0"`
}

func (OutboundActionDay) TableName() string { return "outbound_action_days" }

type BudgetSession struct {
	SessionID  string    `gorm:"size:128;primaryKey"`
	Principal  string    `gorm:"size:128;not null;index"`
	ChannelApp string    `gorm:"size:128;not null"`
	Handle     string    `gorm:"size:128;not null"`
	CreatedAt  time.Time `gorm:"index"`
}

func (BudgetSession) TableName() string { return "budget_sessions" }

type ChannelMemberSession struct {
	ChannelSession string `gorm:"size:128;primaryKey"`
	Handle         string `gorm:"size:128;primaryKey"`
	Principal      string `gorm:"size:128;not null;index"`
	MemberApp      string `gorm:"size:128;not null"`
	MemberAgent    string `gorm:"size:128"`
	MemberSession  string `gorm:"size:128;not null;index"`
	// LastPostedSeq is the last member-session seq already mirrored into the
	// channel thread, so a member reply is posted to the room exactly once.
	LastPostedSeq uint64 `gorm:"not null;default:0"`
	PassedSeq     uint64 `gorm:"not null;default:0"`
	PassReason    string `gorm:"size:500;not null;default:''"`
	// PendingHops is the remaining round budget for this member's current turn;
	// its reply only re-routes further @mentions while > 1 (anti-loop).
	PendingHops int `gorm:"not null;default:0"`
	// AppliedModel is the channel-defined model last applied to the member
	// session, so a later change (or a reset to the app default) is applied
	// once and a model chosen outside the channel is never overwritten.
	AppliedModel  string     `gorm:"size:256;not null;default:''"`
	AwaitingSince *time.Time `gorm:"index"`
	RulesSeen     string     `gorm:"size:64;not null;default:''"`
	// DeliveredAt is when this conversation last handed the member a message.
	// A member session can serve the channel and a thread opened on its own
	// message; its reply goes back to the conversation that spoke to it last.
	DeliveredAt *time.Time `gorm:"index"`
	CreatedAt   time.Time
}

func (ChannelMemberSession) TableName() string { return "channel_member_sessions" }

// PublicProject is a project published to end users: TideRT as the backend of
// the creator's own interface. End users never become TideRT accounts.
type PublicProject struct {
	ID         string `gorm:"size:64;primaryKey"`
	OwnerScope string `gorm:"size:160;not null;index"`
	Name       string `gorm:"size:200;not null"`
	Enabled    bool   `gorm:"not null;default:false"`
	Agents     string `gorm:"type:text"` // JSON []appID exposed to end users
	Origins    string `gorm:"type:text"` // JSON []origin allowed (CORS + realtime)
	Settings   string `gorm:"type:text"` // JSON project rules (guests, sign-ups, quotas)
	CreatedBy  string `gorm:"size:128;not null"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

func (PublicProject) TableName() string { return "public_projects" }

// PublicProjectKey is a pk_ (public, in the frontend) or sk_ (secret, server
// side) key of a project. Only its SHA-256 is stored; the raw key is shown once.
type PublicProjectKey struct {
	ID        string `gorm:"size:64;primaryKey"`
	ProjectID string `gorm:"size:64;not null;index"`
	Kind      string `gorm:"size:8;not null"`  // pk | sk
	Prefix    string `gorm:"size:24;not null"` // first chars, to recognise it in the console
	Hash      string `gorm:"size:64;not null;uniqueIndex"`
	CreatedAt time.Time
	RevokedAt *time.Time
}

func (PublicProjectKey) TableName() string { return "public_project_keys" }

// PublicEndUser is one user of a published project. ExternalID is the id in the
// creator's own auth (token mode), the managed account id, or a device id (guest).
type PublicEndUser struct {
	ID         string `gorm:"size:64;primaryKey"`
	ProjectID  string `gorm:"size:64;not null;uniqueIndex:idx_public_end_user_ext"`
	ExternalID string `gorm:"size:200;not null;uniqueIndex:idx_public_end_user_ext"`
	Kind       string `gorm:"size:16;not null"` // managed | token | guest
	Email      string `gorm:"size:320;not null;default:''"`
	Name       string `gorm:"size:200;not null;default:''"`
	Picture    string `gorm:"size:1000;not null;default:''"`
	// Provider: how a managed account last signed in (email, google…).
	Provider string `gorm:"size:32;not null;default:''"`
	// Claims: labels the app's own code set on the account (JSON object).
	Claims   string `gorm:"type:text"`
	Disabled bool   `gorm:"not null;default:false"`
	// TokenGen: bumped to end every token already given to this user at once.
	TokenGen int `gorm:"not null;default:0"`
	// PlanKey: the creator's plan this user is on ('' = the project's default);
	// PlanUntil ends it (back to the default); LimitsOverride replaces limits of
	// the plan for this user alone (JSON [{counter, amount, period}]).
	PlanKey        string `gorm:"size:40;not null;default:''"`
	PlanUntil      *time.Time
	LimitsOverride string `gorm:"type:text"`
	// BilledTo is the id of the user of the project whose usage this user's counts as ('' = their own).
	BilledTo   string `gorm:"size:64;not null;default:''"`
	CreatedAt  time.Time
	LastSeenAt *time.Time
}

func (PublicEndUser) TableName() string { return "public_end_users" }

// PublicPlan is a plan a creator defines for the end users of a project: its
// limits and its features (free keys the app's own code reads).
type PublicPlan struct {
	ID        string `gorm:"size:64;primaryKey"`
	ProjectID string `gorm:"size:64;not null;uniqueIndex:idx_public_plan_key"`
	Key       string `gorm:"size:40;not null;uniqueIndex:idx_public_plan_key"`
	Name      string `gorm:"size:80;not null"`
	IsDefault bool   `gorm:"not null;default:false"`
	Position  int    `gorm:"not null;default:0"`
	Limits    string `gorm:"type:text"` // JSON [{counter, amount, period}]
	Features  string `gorm:"type:text"` // JSON {key: bool|number|string}
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (PublicPlan) TableName() string { return "public_plans" }

// PublicUsage counts what an end user (EndUserID ” = the whole project) used
// of a counter in one calendar window ('2026-10-10', '2026-W41', '2026-10', 'all').
type PublicUsage struct {
	ProjectID string  `gorm:"size:64;primaryKey"`
	EndUserID string  `gorm:"size:64;primaryKey"`
	Counter   string  `gorm:"size:40;primaryKey"`
	Bucket    string  `gorm:"size:16;primaryKey"`
	Used      float64 `gorm:"not null;default:0"`
	UpdatedAt time.Time
}

func (PublicUsage) TableName() string { return "public_usage" }

// PublicSignInCode is a one-time secret of a project's sign-in: a code sent by
// e-mail (Target "email:<address>") or a redirect ticket (Target "ticket").
// Only its HMAC is stored.
type PublicUploadGrant struct {
	Owner     string    `gorm:"size:255;primaryKey"`
	Hash      string    `gorm:"size:64;primaryKey"`
	GrantedAt time.Time `gorm:"not null;index"`
}

type PublicSignInCode struct {
	ID        string    `gorm:"size:64;primaryKey"`
	ProjectID string    `gorm:"size:64;not null;index:idx_public_signin_target"`
	Target    string    `gorm:"size:340;not null;index:idx_public_signin_target"`
	Hash      string    `gorm:"size:64;not null;index"`
	EndUserID string    `gorm:"size:64;not null;default:''"`
	Attempts  int       `gorm:"not null;default:0"`
	ExpiresAt time.Time `gorm:"index"`
	CreatedAt time.Time
}

func (PublicSignInCode) TableName() string { return "public_sign_in_codes" }

// PublicEndUserSession keeps a signed-in end user signed in: a refresh token
// (only its hash), rotated on every use.
type PublicEndUserSession struct {
	ID         string `gorm:"size:64;primaryKey"`
	ProjectID  string `gorm:"size:64;not null;index"`
	EndUserID  string `gorm:"size:64;not null;index"`
	Hash       string `gorm:"size:64;not null;uniqueIndex"`
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

func (PublicEndUserSession) TableName() string { return "public_end_user_sessions" }
