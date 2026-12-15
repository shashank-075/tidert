package skills

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

type BundleLoader struct {
	Apps appmgr.Manager

	mu    sync.RWMutex
	cache map[string]harness.SkillEntry
}

func New(apps appmgr.Manager) *BundleLoader {
	return &BundleLoader{
		Apps:  apps,
		cache: map[string]harness.SkillEntry{},
	}
}

func (l *BundleLoader) Load(ctx context.Context, appID, _ string, command string) (harness.SkillEntry, error) {
	cmd := normalizeCommand(command)
	if cmd == "" {
		return harness.SkillEntry{}, errors.New("skills: command required")
	}

	key := appID + "|" + cmd
	l.mu.RLock()
	if v, ok := l.cache[key]; ok {
		l.mu.RUnlock()
		return v, nil
	}
	l.mu.RUnlock()

	entry, err := l.resolve(ctx, appID, cmd)
	if err != nil {
		return harness.SkillEntry{}, err
	}

	l.mu.Lock()
	l.cache[key] = entry
	l.mu.Unlock()
	return entry, nil
}

func (l *BundleLoader) resolve(ctx context.Context, appID, command string) (harness.SkillEntry, error) {
	if l.Apps == nil || appID == "" {
		return harness.SkillEntry{}, fmt.Errorf("skills: no app manager")
	}
	rt, err := l.Apps.Get(ctx, appID)
	if err != nil || rt == nil || rt.Definition == nil || rt.Definition.Dev == nil {
		return harness.SkillEntry{}, fmt.Errorf("skills: app %q has no dev.skills", appID)
	}
	known := make([]string, 0, len(rt.Definition.Dev.Skills))
	for _, entry := range rt.Definition.Dev.Skills {
		if normalizeCommand(entry.Command) != command {
			known = append(known, prefixSlash(entry.Command))
			continue
		}
		content, absPath, err := readSkillContent(rt.BundleDir, entry.Path)
		if err != nil {
			return harness.SkillEntry{}, fmt.Errorf("skills: %q: %w", entry.Command, err)
		}
		return harness.SkillEntry{
			Command:     prefixSlash(entry.Command),
			Description: entry.Description,
			Content:     content,
			Dir:         filepath.Dir(absPath),
		}, nil
	}
	have := "this app has none"
	if len(known) > 0 {
		have = "this app's skills: " + strings.Join(known, ", ")
	}
	return harness.SkillEntry{}, fmt.Errorf("skills: %q is not a skill use_skill can load (%s). A skill already given in your context needs no tool: follow it", command, have)
}

func readSkillContent(bundleDir, path string) (string, string, error) {
	if bundleDir == "" {
		return "", "", errors.New("bundle dir not set")
	}
	if path == "" {
		return "", "", errors.New("skill path empty")
	}
	absRoot, err := filepath.Abs(bundleDir)
	if err != nil {
		return "", "", err
	}
	absSkill, err := filepath.Abs(filepath.Join(bundleDir, path))
	if err != nil {
		return "", "", err
	}
	if r, e := filepath.EvalSymlinks(absSkill); e == nil {
		absSkill = r
	}
	if r, e := filepath.EvalSymlinks(absRoot); e == nil {
		absRoot = r
	}
	rel, err := filepath.Rel(absRoot, absSkill)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("skill path %q escapes bundle dir", path)
	}
	data, err := os.ReadFile(absSkill)
	if err != nil {
		return "", "", err
	}
	return string(data), absSkill, nil
}

// ResolveNamed loads a skill body for agents[].capabilities auto-load.
// Name is bare (no leading /). Resolution order:
//  1. matching Dev.Skills[].Command
//  2. skills/<name>.md
//  3. skills/<name>/SKILL.md
func ResolveNamed(bundleDir string, catalog []schema.SkillEntry, name string) (string, error) {
	key := normalizeCommand(name)
	if key == "" {
		return "", errors.New("skills: empty capability name")
	}
	for _, entry := range catalog {
		if normalizeCommand(entry.Command) != key {
			continue
		}
		content, _, err := readSkillContent(bundleDir, entry.Path)
		if err != nil {
			return "", err
		}
		return content, nil
	}
	for _, rel := range []string{
		filepath.Join("skills", key+".md"),
		filepath.Join("skills", key, "SKILL.md"),
	} {
		content, _, err := readSkillContent(bundleDir, rel)
		if err == nil {
			return content, nil
		}
	}
	return "", fmt.Errorf("skills: capability %q not found", key)
}

func normalizeCommand(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "/")
	return strings.ToLower(s)
}

func prefixSlash(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	return s
}

var _ harness.SkillLoader = (*BundleLoader)(nil)
