package schema

import (
	"encoding/json"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

type McpModuleConfig struct {
	Workspace  string           `yaml:"workspace,omitempty" json:"workspace,omitempty"`
	Servers    any              `yaml:"servers,omitempty" json:"servers,omitempty"`
	Cache      MCPCacheConfig   `yaml:"cache,omitempty" json:"cache,omitempty"`
	Middleware []map[string]any `yaml:"middleware,omitempty" json:"middleware,omitempty"`
}

type MCPServerConfig struct {
	Transport      MCPTransport      `yaml:"transport,omitempty" json:"transport,omitempty"`
	Command        string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args           []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env            map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	URL            string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers        map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Timeout        float64           `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	BufferSize     int               `yaml:"buffer_size,omitempty" json:"buffer_size,omitempty"`
	Auth           *MCPAuthConfig    `yaml:"auth,omitempty" json:"auth,omitempty"`
	Examples       map[string]any    `yaml:"examples,omitempty" json:"examples,omitempty"`
	RateLimitRPM   int               `yaml:"rate_limit_rpm,omitempty" json:"rate_limit_rpm,omitempty"`
	Via            string            `yaml:"via,omitempty" json:"via,omitempty"`
	SmitheryKey    string            `yaml:"smithery_key,omitempty" json:"smithery_key,omitempty"`
	SmitheryNS     string            `yaml:"smithery_namespace,omitempty" json:"smithery_namespace,omitempty"`
	SmitherySlug   string            `yaml:"smithery_slug,omitempty" json:"smithery_slug,omitempty"`
	Middleware     []map[string]any  `yaml:"middleware,omitempty" json:"middleware,omitempty"`
	CacheTTL       float64           `yaml:"cache_ttl,omitempty" json:"cache_ttl,omitempty"`
	CacheableTools []string          `yaml:"cacheable_tools,omitempty" json:"cacheable_tools,omitempty"`
	ForwardContext bool              `yaml:"forward_context,omitempty" json:"forward_context,omitempty"`
	ApprovalCard   bool              `yaml:"approval_card,omitempty" json:"approval_card,omitempty"`
	Screens        bool              `yaml:"screens,omitempty" json:"screens,omitempty"`
	EndsTurn       bool              `yaml:"ends_turn,omitempty" json:"ends_turn,omitempty"`
	Extra          map[string]any    `yaml:",inline" json:"-"`
}

// jsonFieldNames collects a struct type's top-level JSON field names from
// its tags, to tell a decoded map's "known typed field" keys apart from
// whatever landed in an inline Extra map. Reflection-based on purpose: a
// hand-maintained key list silently drifts the day someone adds a field and
// forgets to update it - this can't drift, it reads the same tags encoding/
// json itself reads.
func jsonFieldNames(t reflect.Type) map[string]bool {
	out := make(map[string]bool, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name != "" {
			out[name] = true
		}
	}
	return out
}

// MCPServerConfig.Extra/MCPServerSandbox.Extra carry the SAME json:"-" bug
// HookCondition/HookAction had: the .frc compiled-artifact cache round-trips
// AppDefinition through encoding/json (internal/application/compiler/codegen), and
// json:"-" means that round-trip silently drops every field this struct
// doesn't know about by name. Extra is exactly where MCP server auth tokens
// and shorthand env/header substitutions live (internal/infrastructure/modules/mcp/
// registry.go's tokenishValue, envVarToShorthands lookups, substituteHeaders'
// {key} templating) - a real installed app would lose them on every restart
// once loaded from its cached .frc, not just at compile time. Same fix
// shape: merge Extra into the same JSON object as the typed fields on
// marshal, split it back out (whatever the typed fields' own tags don't
// claim) on unmarshal.
func (c MCPServerConfig) MarshalJSON() ([]byte, error) {
	type alias MCPServerConfig
	return marshalWithExtra(alias(c), c.Extra)
}

func (c *MCPServerConfig) UnmarshalJSON(data []byte) error {
	type alias MCPServerConfig
	var a alias
	if err := unmarshalWithExtra(data, &a, &a.Extra); err != nil {
		return err
	}
	*c = MCPServerConfig(a)
	return nil
}

func marshalWithExtra(v any, extra map[string]any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(extra) == 0 {
		return b, nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, v := range extra {
		if _, exists := m[k]; !exists {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

func unmarshalWithExtra(data []byte, typed any, extraOut *map[string]any) error {
	if err := json.Unmarshal(data, typed); err != nil {
		return err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	known := jsonFieldNames(reflect.TypeOf(typed).Elem())
	extra := make(map[string]any)
	for k, v := range raw {
		if !known[k] {
			extra[k] = v
		}
	}
	if len(extra) > 0 {
		*extraOut = extra
	}
	return nil
}

type MCPCacheConfig struct {
	TTL     int   `yaml:"ttl,omitempty" json:"ttl,omitempty"`
	MaxSize int   `yaml:"max_size,omitempty" json:"max_size,omitempty"`
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

type MCPAuthConfig struct {
	Type            string         `yaml:"type,omitempty" json:"type,omitempty"`
	Provider        string         `yaml:"provider,omitempty" json:"provider,omitempty"`
	ClientID        string         `yaml:"client_id,omitempty" json:"client_id,omitempty"`
	ClientSecret    string         `yaml:"client_secret,omitempty" json:"client_secret,omitempty"`
	Scopes          []string       `yaml:"scopes,omitempty" json:"scopes,omitempty"`
	RedirectURI     string         `yaml:"redirect_uri,omitempty" json:"redirect_uri,omitempty"`
	AuthorizeURL    string         `yaml:"authorize_url,omitempty" json:"authorize_url,omitempty"`
	TokenURL        string         `yaml:"token_url,omitempty" json:"token_url,omitempty"`
	RevokeURL       string         `yaml:"revoke_url,omitempty" json:"revoke_url,omitempty"`
	PKCE            *bool          `yaml:"pkce,omitempty" json:"pkce,omitempty"`
	TokenAuthMethod string         `yaml:"token_auth_method,omitempty" json:"token_auth_method,omitempty"`
	ExtraParams     map[string]any `yaml:"extra_params,omitempty" json:"extra_params,omitempty"`
	EnvTokenVar     string         `yaml:"env_token_var,omitempty" json:"env_token_var,omitempty"`
	Resource        string         `yaml:"resource,omitempty" json:"resource,omitempty"`
}

// How a server gets the user's token.
const (
	// MCPAuthOAuth2: the user signs in to the server's provider.
	MCPAuthOAuth2 = "oauth2"
	// MCPAuthHostToken: a host application's backend deposits its user's
	// token, kept for this app and this server only.
	MCPAuthHostToken = "host_token"
)

// PerUser says whether the server is called with each user's own token.
func (c *MCPAuthConfig) PerUser() bool {
	return c != nil && (c.Type == MCPAuthOAuth2 || c.Type == MCPAuthHostToken)
}

func NormalizeServers(raw any) (map[string]MCPServerConfig, []string) {
	out := map[string]MCPServerConfig{}
	bad := []string{}
	add := func(id string, v any) {
		if emptyServerValue(v) {
			out[id] = MCPServerConfig{}
			return
		}
		m, ok := v.(map[string]any)
		if !ok {
			bad = append(bad, id)
			return
		}
		c, err := decodeServer(m)
		if err != nil {
			bad = append(bad, id)
			return
		}
		out[id] = c
	}
	switch s := raw.(type) {
	case []any:
		for _, it := range s {
			switch e := it.(type) {
			case string:
				if e != "" {
					add(e, nil)
				}
			case map[string]any:
				for k, v := range e {
					add(k, v)
				}
			default:
				bad = append(bad, "")
			}
		}
	case map[string]any:
		for k, v := range s {
			add(k, v)
		}
	}
	return out, bad
}

func emptyServerValue(v any) bool {
	if v == nil {
		return true
	}
	if m, ok := v.(map[string]any); ok {
		return len(m) == 0
	}
	return false
}

func decodeServer(m map[string]any) (MCPServerConfig, error) {
	b, err := yaml.Marshal(m)
	if err != nil {
		return MCPServerConfig{}, err
	}
	var c MCPServerConfig
	if err := yaml.Unmarshal(b, &c); err != nil {
		return MCPServerConfig{}, err
	}
	return c, nil
}
