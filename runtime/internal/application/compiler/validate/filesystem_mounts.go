package validate

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

// reservedMountNames are bundle-internal paths a mount can never be pointed
// at, however it's spelled - TideRT's own config/state, never app content.
// Mirrors the runtime-side guard in internal/transport/server/workdir_source.go
// (resolveMounts' reservedBundleNames), kept as defense in depth: this is
// the check that actually stops a bad mount before it ever compiles, the
// runtime one only protects a bundle compiled before this existed.
var reservedMountNames = map[string]bool{
	".tide":    true,
	"app.yaml": true,
	"app.frc":  true,
}

// CheckFilesystemMounts validates tools.modules.filesystem.config.mounts:
// each entry's Path must stay inside the bundle (no "..", no absolute path)
// unless it uses the app:<id>/<rel> cross-app form (whose target app can
// only be checked at runtime - see workdir_source.go - since other apps'
// bundles aren't known at compile time), must not point at TideRT's own
// bundle-internal files, and every Name must be unique.
func CheckFilesystemMounts(file string, def *schema.AppDefinition, bag *diagnostic.Bag) {
	if def.Tools == nil {
		return
	}
	block, ok := def.Tools.Modules["filesystem"]
	if !ok || len(block.Config) == 0 {
		return
	}
	raw, ok := block.Config["mounts"]
	if !ok {
		return
	}
	entries, ok := raw.([]any)
	if !ok {
		return
	}
	seenNames := map[string]int{}
	for i, e := range entries {
		path := fmt.Sprintf("tools.modules.filesystem.config.mounts.%d", i)
		m, ok := e.(map[string]any)
		if !ok {
			bag.Add(diagnostic.Errorf(diagnostic.CodeWrongType, posUnknown,
				"%s: mount must be a {name, path} object", path))
			continue
		}
		name, _ := m["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			bag.Add(diagnostic.Errorf(diagnostic.CodeMissingRequired, posUnknown,
				"%s.name: required", path))
		} else if first, dup := seenNames[name]; dup {
			bag.Add(diagnostic.Errorf(diagnostic.CodeDuplicateID, posUnknown,
				"%s.name: duplicate mount name %q (first declared at mounts[%d])", path, name, first))
		} else {
			seenNames[name] = i
		}

		mountPath, _ := m["path"].(string)
		mountPath = strings.TrimSpace(mountPath)
		if mountPath == "" {
			bag.Add(diagnostic.Errorf(diagnostic.CodeMissingRequired, posUnknown,
				"%s.path: required", path))
			continue
		}
		if rest, isApp := strings.CutPrefix(mountPath, "app:"); isApp {
			targetApp, rel, _ := strings.Cut(rest, "/")
			cleanRel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
			if strings.TrimSpace(targetApp) == "" || strings.TrimSpace(rel) == "" ||
				filepath.IsAbs(rel) || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") ||
				reservedMountNames[cleanRel] || strings.HasPrefix(cleanRel, ".tide/") {
				bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure, posUnknown,
					"%s.path %q must use app:<app_id>/<subfolder> and stay inside that bundle", path, mountPath))
			}
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(mountPath)))
		if filepath.IsAbs(mountPath) || clean == ".." || strings.HasPrefix(clean, "../") {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure, posUnknown,
				"%s.path %q escapes the app's install directory - use a path relative to it, or app:<app_id>/<rel> for another app's bundle", path, mountPath))
			continue
		}
		if clean == "." || clean == "" {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure, posUnknown,
				"%s.path %q would mount the entire install directory - point at a specific subfolder instead", path, mountPath))
			continue
		}
		if reservedMountNames[clean] {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure, posUnknown,
				"%s.path %q is a runtime-internal path and can never be mounted", path, mountPath))
		}
	}
}
