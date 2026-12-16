package bundle

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/tidert/tidert/runtime/pkg/module"
)

type Bundle struct {
	Root   string
	Entry  string
	Locale string
}

func Load(path string) (*Bundle, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}

	root, entry := abs, abs
	if info.IsDir() {
		entry = filepath.Join(abs, "app.yaml")
		if _, err := os.Stat(entry); err != nil {
			return nil, fmt.Errorf("bundle %s: app.yaml not found", abs)
		}
	} else {
		root = filepath.Dir(abs)
	}

	return &Bundle{
		Root:   root,
		Entry:  entry,
		Locale: os.Getenv("TIDE_LOCALE"),
	}, nil
}

func (b *Bundle) ReadPrompt(name string) (string, error) {
	raw, err := b.readLocalized("prompts", name, ".md")
	if err != nil {
		return "", err
	}
	return stripFrontmatter(raw), nil
}

func (b *Bundle) ReadSkill(name string) (string, error) {
	raw, err := b.readLocalized("skills", name, ".md")
	if err != nil {
		return "", err
	}
	return stripFrontmatter(raw), nil
}

// stripFrontmatter drops a leading `---`-delimited YAML metadata block
// before a prompt/skill file's body is inlined at a `{{prompt.X}}`/
// `{{skill.X}}` callsite - documented behavior (bundle-namespaces.md: "the
// body is what gets inlined... stripped from the inlined content") that
// wasn't actually implemented here. Left in, a short file whose ONLY
// `key: value`-shaped lines are frontmatter (version/description - the
// common case) gets misdetected as structural YAML by expr.structuralYAML
// and spliced in as a map where a string was expected, breaking the
// compile - found live authoring a one_shot example with a plain two-line
// frontmatter and no other braces in the body to trip that heuristic's own
// "nested placeholder" bailout. CheckPromptFrontmatter (validate package)
// re-reads the file separately for its own metadata checks, so stripping
// the value returned here doesn't affect that.
func stripFrontmatter(raw string) string {
	_, body, hasFM, err := module.SplitFrontmatter(raw)
	if !hasFM || err != nil {
		return raw
	}
	return body
}

func (b *Bundle) AssetURL(appID, name string) (string, error) {
	if _, err := os.Stat(filepath.Join(b.Root, "assets", name)); err != nil {
		return "", fmt.Errorf("asset not found: assets/%s", name)
	}
	return fmt.Sprintf("/api/apps/%s/assets/%s", appID, name), nil
}

func (b *Bundle) AssetBase64(name string) (string, error) {
	path := filepath.Join(b.Root, "assets", name)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("asset not found: assets/%s", name)
	}
	mime := http.DetectContentType(data)
	return fmt.Sprintf("data:%s;base64,%s", mime, base64.StdEncoding.EncodeToString(data)), nil
}

func (b *Bundle) ReadInclude(rel string) (string, error) {
	clean := filepath.Clean(rel)
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("include: path %q escapes bundle root", rel)
	}
	data, err := os.ReadFile(filepath.Join(b.Root, clean))
	if err != nil {
		return "", fmt.Errorf("include: %w", err)
	}
	return string(data), nil
}

func (b *Bundle) readLocalized(dir, name, ext string) (string, error) {
	if b.Locale != "" {
		variant := filepath.Join(b.Root, dir, name+"."+b.Locale+ext)
		if data, err := os.ReadFile(variant); err == nil {
			return string(data), nil
		}
	}
	path := filepath.Join(b.Root, dir, name+ext)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s/%s%s not found", dir, name, ext)
	}
	return string(data), nil
}
