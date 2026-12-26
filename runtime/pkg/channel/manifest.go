package channel

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const ManifestFile = "channel.yaml"

// Manifest is channel.yaml: what a plugin is and how to start it.
type Manifest struct {
	Name string `yaml:"name"`
	// Title is the name people know the platform by.
	Title       string         `yaml:"title"`
	Version     string         `yaml:"version"`
	Protocol    string         `yaml:"protocol"`
	Description string         `yaml:"description"`
	Command     []string       `yaml:"command"`
	Config      map[string]any `yaml:"config"`
	Accounts    *Accounts      `yaml:"accounts"`
	Dir         string         `yaml:"-"`
}

// Accounts says what each account of a provider with many of them has of its own. The other settings are the provider's.
type Accounts struct {
	// Key is the setting that names the account on the platform: two accounts never share its value.
	Key      string   `yaml:"key"`
	Settings []string `yaml:"settings"`
	// SharedWebhook says that the platform posts for all the accounts to the provider's address, which the plugin serves
	// as an instance of its own. Otherwise each account has its address.
	SharedWebhook bool `yaml:"shared_webhook"`
	// Connect says that the plugin has a page to connect an account. Otherwise the person types the settings.
	Connect bool `yaml:"connect"`
}

var (
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
	releasePattern = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)
)

// LoadManifest reads and checks dir/channel.yaml.
func LoadManifest(dir string) (Manifest, error) {
	var m Manifest
	path := filepath.Join(dir, ManifestFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("%s: %w", path, err)
	}
	m.Dir = dir
	switch {
	case !namePattern.MatchString(m.Name):
		return m, fmt.Errorf("%s: name %q: want lower-case letters, digits, _ or -", path, m.Name)
	case !releasePattern.MatchString(m.Version):
		return m, fmt.Errorf("%s: version %q: want 1.2.3", path, m.Version)
	case len(m.Command) == 0 || strings.TrimSpace(m.Command[0]) == "":
		return m, fmt.Errorf("%s: command is required", path)
	}
	if _, err := ParseVersion(m.Protocol); err != nil {
		return m, fmt.Errorf("%s: %w", path, err)
	}
	if a := m.Accounts; a != nil && (a.Key == "" || !slices.Contains(a.Settings, a.Key)) {
		return m, fmt.Errorf("%s: accounts.key must be one of accounts.settings", path)
	}
	return m, nil
}

// SplitConfig checks an instance's settings against the manifest's schema and puts the secret ones apart.
func (m Manifest) SplitConfig(values map[string]any) (config map[string]any, secrets map[string]string, err error) {
	return m.split(values, nil)
}

// Secret says whether a setting is one.
func (m Manifest) Secret(name string) bool {
	properties, _ := m.Config["properties"].(map[string]any)
	property, _ := properties[name].(map[string]any)
	secret, _ := property["secret"].(bool)
	return secret
}

// SplitShared does the same for the settings that the accounts of a provider share.
func (m Manifest) SplitShared(values map[string]any) (config map[string]any, secrets map[string]string, err error) {
	if m.Accounts == nil {
		return nil, nil, Errorf(CodeConfig, "channel %s has one account for each provider: remove accounts", m.Name)
	}
	for _, name := range m.Accounts.Settings {
		if _, ok := values[name]; ok {
			return nil, nil, Errorf(CodeConfig, "%s is a setting of each account, not of the provider", name)
		}
	}
	return m.split(values, m.Accounts.Settings)
}

func (m Manifest) split(values map[string]any, left []string) (config map[string]any, secrets map[string]string, err error) {
	properties, _ := m.Config["properties"].(map[string]any)
	required, _ := m.Config["required"].([]any)

	var missing []string
	for _, r := range required {
		name, _ := r.(string)
		if v, ok := values[name]; (!ok || v == nil || v == "") && !slices.Contains(left, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, nil, Errorf(CodeConfig, "channel %s needs: %s", m.Name, strings.Join(missing, ", "))
	}

	config, secrets = map[string]any{}, map[string]string{}
	var unknown []string
	for name, value := range values {
		property, declared := properties[name].(map[string]any)
		if !declared && len(properties) > 0 {
			unknown = append(unknown, name)
			continue
		}
		if secret, _ := property["secret"].(bool); secret {
			secrets[name] = fmt.Sprint(value)
			continue
		}
		config[name] = value
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, nil, Errorf(CodeConfig, "channel %s has no setting %s", m.Name, strings.Join(unknown, ", "))
	}
	return config, secrets, nil
}
