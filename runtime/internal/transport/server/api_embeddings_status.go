package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"

	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/loader"
)

type embeddingsStatusSnap struct {
	Enabled        bool   `json:"enabled"`
	Mode           string `json:"mode"`
	ModelName      string `json:"model_name"`
	ModelDir       string `json:"model_dir"`
	ModelPresent   bool   `json:"model_present"`
	WorkerTotal    int    `json:"worker_total"`
	WorkerReady    int    `json:"worker_ready"`
	WorkerFailed   int    `json:"worker_failed"`
	WorkerRestarts int    `json:"worker_restarts"`
}

func (d *Daemon) embeddingsStatus() embeddingsStatusSnap {
	cfg := d.cfg.Workers.Embeddings
	mode := embeddings.ParseMode(cfg.Backend)
	dir := embeddings.ResolveModelDir(cfg.ModelDir)

	present := mode == embeddings.ModeDeterministic
	if !present {
		present = true
		for _, name := range embeddings.DefaultModelFiles(cfg.Quantized) {
			st, err := os.Stat(filepath.Join(dir, name))
			if err != nil || st.Size() == 0 {
				present = false
				break
			}
		}
	}

	snap := embeddingsStatusSnap{
		Enabled:      cfg.Count > 0,
		Mode:         string(mode),
		ModelName:    loader.DefaultModel,
		ModelDir:     dir,
		ModelPresent: present,
	}
	if d.workerMgr != nil {
		if ps, ok := d.workerMgr.Stats().Pools[embeddings.Kind]; ok {
			snap.WorkerTotal = ps.Total
			snap.WorkerReady = ps.Ready
			snap.WorkerFailed = ps.Failed
			snap.WorkerRestarts = ps.Restarts
		}
	}
	return snap
}

func (d *Daemon) getEmbeddingsStatus(w http.ResponseWriter, r *http.Request) {
	snap := d.embeddingsStatus()
	if (d.isolatesAgents() || d.jwtVerifier != nil) && !callerIsAdmin(r.Context()) {
		snap.ModelDir = ""
	}
	writeJSON(w, http.StatusOK, snap)
}

func (d *Daemon) retryEmbeddingsDownload(w http.ResponseWriter, r *http.Request) {
	if !d.requireDaemonAdmin(w, r) {
		return
	}
	cfg := d.cfg.Workers.Embeddings
	if cfg.Count <= 0 {
		writeError(w, http.StatusConflict, "embeddings_disabled",
			"workers.embeddings.count is 0 — enable it in the daemon config before retrying")
		return
	}
	if err := d.startEmbeddingsWorker(context.Background()); err != nil {
		writeError(w, http.StatusInternalServerError, "retry_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, d.embeddingsStatus())
}
