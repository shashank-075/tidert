package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/docstore"
)

func (d *Daemon) seedDocuments(ctx context.Context, appID, wd string) {
	if wd == "" || d.appMgr == nil {
		return
	}
	rt, err := d.appMgr.Get(ctx, appID)
	if err != nil || rt == nil || rt.Definition == nil || len(rt.Definition.Documents) == 0 {
		return
	}
	for _, doc := range rt.Definition.Documents {
		if doc.Seed == "" {
			continue
		}
		composed, inside := documentSeedPath(wd, doc.Seed)
		if !inside {
			d.logger.Warn("docstore: a document seed outside the workdir is ignored", "app", appID, "doc", doc.Seed)
			continue
		}
		docDir := composed + docstore.DirSuffix
		if _, err := os.Stat(filepath.Join(docDir, docstore.ManifestFile)); err == nil {
			continue
		}
		if _, err := os.Stat(composed); err == nil {
			if e := docstore.ExplodeFile(composed, doc.Manifest()); e != nil {
				d.logger.Warn("docstore: explode at bind failed", "app", appID, "doc", doc.Seed, "err", e.Error())
			}
			continue
		}
		if e := docstore.WriteManifest(docDir, doc.Manifest()); e != nil {
			d.logger.Warn("docstore: manifest seed failed", "app", appID, "doc", doc.Seed, "err", e.Error())
		}
	}
}

func documentSeedPath(wd, seed string) (string, bool) {
	rel := filepath.Clean(filepath.FromSlash(seed))
	if filepath.IsAbs(rel) || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.Join(wd, rel), true
}
