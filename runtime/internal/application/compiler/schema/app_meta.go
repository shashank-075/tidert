package schema

type AppMeta struct {
	AppID       string   `yaml:"app_id" json:"app_id"`
	Name        string   `yaml:"name" json:"name"`
	ShortName   string   `yaml:"short_name,omitempty" json:"short_name,omitempty"`
	Version     string   `yaml:"version,omitempty" json:"version,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Author      string   `yaml:"author,omitempty" json:"author,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	Icon        string   `yaml:"icon,omitempty" json:"icon,omitempty"`
	Color       string   `yaml:"color,omitempty" json:"color,omitempty"`
	Category    Category `yaml:"category,omitempty" json:"category,omitempty"`
	// Hidden keeps the app out of the user-facing catalog (home, agents list),
	// while it stays fully usable when opened directly (e.g. an internal agent
	// like an assistant only reached from inside another app).
	Hidden          bool              `yaml:"hidden,omitempty" json:"hidden,omitempty"`
	QuickPrompts    []QuickPrompt     `yaml:"quick_prompts,omitempty" json:"quick_prompts,omitempty"`
	Attachments     Attachments       `yaml:"attachments,omitempty" json:"attachments,omitempty"`
	AttachmentsMode AttachmentsMode   `yaml:"attachments_mode,omitempty" json:"attachments_mode,omitempty"`
	Features        map[string]bool   `yaml:"features,omitempty" json:"features,omitempty"`
	Theme           map[string]string `yaml:"theme,omitempty" json:"theme,omitempty"`
	Mode            string            `yaml:"mode,omitempty" json:"mode,omitempty"`
	// I18n: per-locale overrides for the user-facing catalog fields. Each locale
	// redefines only the fields it wants; anything missing falls back to the
	// default (top-level) value. Resolved on the frontend (which knows the active
	// locale); the daemon just carries the map through. A reusable primitive for
	// any app, builtin or user-authored — never app-specific.
	I18n     map[string]AppMetaI18n `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Identity *AppIdentity           `yaml:"identity,omitempty" json:"identity,omitempty"`
}

type AppIdentity struct {
	Name     string                     `yaml:"name,omitempty" json:"name,omitempty"`
	Handle   string                     `yaml:"handle,omitempty" json:"handle,omitempty"`
	Title    string                     `yaml:"title,omitempty" json:"title,omitempty"`
	Tagline  string                     `yaml:"tagline,omitempty" json:"tagline,omitempty"`
	Greeting string                     `yaml:"greeting,omitempty" json:"greeting,omitempty"`
	Avatar   string                     `yaml:"avatar,omitempty" json:"avatar,omitempty"`
	Bio      string                     `yaml:"bio,omitempty" json:"bio,omitempty"`
	Skills   []string                   `yaml:"skills,omitempty" json:"skills,omitempty"`
	Tools    []IdentityTool             `yaml:"tools,omitempty" json:"tools,omitempty"`
	JobSheet []JobQuestion              `yaml:"job_sheet,omitempty" json:"job_sheet,omitempty"`
	I18n     map[string]AppIdentityI18n `yaml:"i18n,omitempty" json:"i18n,omitempty"`
}

type JobQuestion struct {
	ID          string      `yaml:"id" json:"id"`
	Label       string      `yaml:"label" json:"label"`
	Help        string      `yaml:"help,omitempty" json:"help,omitempty"`
	Type        string      `yaml:"type,omitempty" json:"type,omitempty"`
	Placeholder string      `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
	Options     []JobOption `yaml:"options,omitempty" json:"options,omitempty"`
	Default     any         `yaml:"default,omitempty" json:"default,omitempty"`
	Required    bool        `yaml:"required,omitempty" json:"required,omitempty"`
	Shared      bool        `yaml:"shared,omitempty" json:"shared,omitempty"`
}

type JobOption struct {
	Value string `yaml:"value" json:"value"`
	Label string `yaml:"label" json:"label"`
}

type IdentityTool struct {
	ID  string `yaml:"id" json:"id"`
	Why string `yaml:"why,omitempty" json:"why,omitempty"`
}

// AppMetaI18n holds localized overrides for one locale. Catalog fields
// (name/short_name/description) plus in-app chrome (greeting, quick_prompts).
// Each field is optional; anything omitted falls back to the default.
type AppMetaI18n struct {
	Name         string        `yaml:"name,omitempty" json:"name,omitempty"`
	ShortName    string        `yaml:"short_name,omitempty" json:"short_name,omitempty"`
	Description  string        `yaml:"description,omitempty" json:"description,omitempty"`
	Greeting     string        `yaml:"greeting,omitempty" json:"greeting,omitempty"`
	QuickPrompts []QuickPrompt `yaml:"quick_prompts,omitempty" json:"quick_prompts,omitempty"`
}

type AppIdentityI18n struct {
	Title    string         `yaml:"title,omitempty" json:"title,omitempty"`
	Tagline  string         `yaml:"tagline,omitempty" json:"tagline,omitempty"`
	Greeting string         `yaml:"greeting,omitempty" json:"greeting,omitempty"`
	Bio      string         `yaml:"bio,omitempty" json:"bio,omitempty"`
	Skills   []string       `yaml:"skills,omitempty" json:"skills,omitempty"`
	Tools    []IdentityTool `yaml:"tools,omitempty" json:"tools,omitempty"`
	JobSheet []JobQuestion  `yaml:"job_sheet,omitempty" json:"job_sheet,omitempty"`
}

type QuickPrompt struct {
	Label   string `yaml:"label" json:"label"`
	Message string `yaml:"message" json:"message"`
	Icon    string `yaml:"icon,omitempty" json:"icon,omitempty"`
}
