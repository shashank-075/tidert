package server

import (
	"context"
	"net/http"
)

type runtimeStatusSnap struct {
	EngineEnabled     bool   `json:"engine_enabled"`
	LLMBinary         string `json:"llm_binary"`
	LLMWorkerTotal    int    `json:"llm_worker_total"`
	LLMWorkerReady    int    `json:"llm_worker_ready"`
	LLMWorkerFailed   int    `json:"llm_worker_failed"`
	LLMWorkerRestarts int    `json:"llm_worker_restarts"`
}

func (d *Daemon) runtimeStatus() runtimeStatusSnap {
	snap := runtimeStatusSnap{
		EngineEnabled: d.llmClient != nil,
		LLMBinary:     d.cfg.Workers.LLM.BinaryPath,
	}
	if d.workerMgr != nil {
		if ps, ok := d.workerMgr.Stats().Pools["llm"]; ok {
			snap.LLMWorkerTotal = ps.Total
			snap.LLMWorkerReady = ps.Ready
			snap.LLMWorkerFailed = ps.Failed
			snap.LLMWorkerRestarts = ps.Restarts
		}
	}
	return snap
}

func (d *Daemon) getRuntimeStatus(w http.ResponseWriter, r *http.Request) {
	snap := d.runtimeStatus()
	if (d.isolatesAgents() || d.jwtVerifier != nil) && !callerIsAdmin(r.Context()) {
		snap.LLMBinary = ""
	}
	writeJSON(w, http.StatusOK, snap)
}

func (d *Daemon) retryLLMWorker(w http.ResponseWriter, r *http.Request) {
	if !d.requireDaemonAdmin(w, r) {
		return
	}
	if err := d.startLLMWorker(context.Background()); err != nil {
		writeError(w, http.StatusInternalServerError, "retry_failed", err.Error())
		return
	}
	if d.llmClient != nil {
		d.buildEngine()
	}
	writeJSON(w, http.StatusOK, d.runtimeStatus())
}
