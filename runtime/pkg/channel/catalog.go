package channel

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Catalog finds plugins in directories laid out as <dir>/<name>/<version>/channel.yaml.
// An earlier directory wins: a user's plugin replaces the one shipped with the runtime.
type Catalog struct {
	Dirs []string
}

type Installed struct {
	Manifest
	// Root is the catalog directory the plugin comes from.
	Root string
}

// List returns every plugin that can be loaded, and why the others cannot.
func (c Catalog) List() ([]Installed, error) {
	var out []Installed
	var problems []error
	for _, root := range c.Dirs {
		paths, err := filepath.Glob(filepath.Join(root, "*", "*", ManifestFile))
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, path := range paths {
			m, err := LoadManifest(filepath.Dir(path))
			if err != nil {
				problems = append(problems, err)
				continue
			}
			out = append(out, Installed{Manifest: m, Root: root})
		}
	}
	return out, errors.Join(problems...)
}

// Resolve finds "name", "name@1" or "name@1.2.3": the highest matching version of the first directory that has one.
func (c Catalog) Resolve(ref string) (Installed, error) {
	name, want, _ := strings.Cut(ref, "@")
	if !namePattern.MatchString(name) {
		return Installed{}, fmt.Errorf("channel %q: not a channel name", ref)
	}
	for _, root := range c.Dirs {
		entries, err := os.ReadDir(filepath.Join(root, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return Installed{}, err
		}
		var best *Installed
		for _, entry := range entries {
			dir := filepath.Join(root, name, entry.Name())
			m, err := LoadManifest(dir)
			if errors.Is(err, fs.ErrNotExist) || (err == nil && !matches(m.Version, want)) {
				continue
			}
			if err != nil {
				return Installed{}, err
			}
			if m.Name != name {
				return Installed{}, fmt.Errorf("%s: the manifest names %q, the directory %q", dir, m.Name, name)
			}
			if best == nil || compareReleases(m.Version, best.Version) > 0 {
				best = &Installed{Manifest: m, Root: root}
			}
		}
		if best != nil {
			return *best, nil
		}
	}
	return Installed{}, fmt.Errorf("channel %q is not installed", ref)
}

// matches reports whether version is want, or starts with its numbers: "1" matches 1.4.0, not 10.0.0.
func matches(version, want string) bool {
	return want == "" || version == want || strings.HasPrefix(version, want+".")
}

func compareReleases(a, b string) int {
	coreA, preA, _ := strings.Cut(a, "-")
	coreB, preB, _ := strings.Cut(b, "-")
	numbers := func(s string) []int {
		var out []int
		for _, part := range strings.Split(s, ".") {
			n, _ := strconv.Atoi(part)
			out = append(out, n)
		}
		return out
	}
	if d := slices.Compare(numbers(coreA), numbers(coreB)); d != 0 {
		return d
	}
	// A release comes after its pre-releases.
	switch {
	case preA == preB:
		return 0
	case preA == "":
		return 1
	case preB == "":
		return -1
	}
	return strings.Compare(preA, preB)
}
