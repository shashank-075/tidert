package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/kb"
	"github.com/tidert/tidert/runtime/internal/infrastructure/indexer"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/rag"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

const kbUploadMaxBytes = 50 << 20 // 50 MiB per file

type kbDocView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Folder     string `json:"folder"`
	SourceType string `json:"source_type"`
	URL        string `json:"url,omitempty"`
	Pages      int    `json:"pages,omitempty"`
	Schedule   string `json:"schedule,omitempty"`
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
	Chunks     int    `json:"chunks"`
	Bytes      int64  `json:"bytes"`
	CreatedAt  string `json:"created_at"`
}

func kbDocViewOf(m *models.KBDocument) kbDocView {
	pages := 0
	if m.SourceType == "website" && strings.TrimSpace(m.Pages) != "" {
		var ps []rag.WebPage
		if json.Unmarshal([]byte(m.Pages), &ps) == nil {
			pages = len(ps)
		}
	}
	return kbDocView{
		ID: m.ID, Name: m.Name, Folder: m.Folder, SourceType: m.SourceType,
		URL: m.URL, Pages: pages, Schedule: m.Schedule, Status: m.Status,
		Error: m.Error, Chunks: m.Chunks, Bytes: m.Bytes,
		CreatedAt: m.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
	}
}

// kbConfigMap is the rag config of the knowledge bases managed through the
// API: the runtime's vector store (knowledge.vector), or a local Qdrant.
func (d *Daemon) kbConfigMap() map[string]any {
	// bge-m3 (1024 dimensions): multilingual retrieval.
	return withKnowledgeBackend(map[string]any{"embedding_model": "bge-m3"}, knowledgeBackend(d.cfg))
}

func (d *Daemon) kbConfig() (rag.Config, error) {
	return rag.ParseConfig(d.kbConfigMap())
}

// kbBackendReady reports whether embeddings are available, and otherwise
// answers with what to configure.
func (d *Daemon) kbBackendReady(w http.ResponseWriter) bool {
	if d.embeddingsClient != nil {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "embeddings_unavailable",
		"Knowledge bases need a vector database: set knowledge.vector in the runtime config "+
			"(type qdrant, postgres or elasticsearch, and its url or dsn), then restart the runtime.")
	return false
}

// knowledgeSearch is the agent-facing resolver (injected into MetaDispatcher).
// It resolves the KBs GRANTED to (userID, appID) server-side — the agent never
// passes a KB id or scope — then searches each and merges the top hits. Multi-
// tenant safe: GrantedKBsFull only returns KBs whose scope the caller belongs to.
func (d *Daemon) knowledgeSearch(ctx context.Context, userID, appID, query string, topK int) ([]harness.KnowledgeHit, error) {
	if d.gdb == nil || strings.TrimSpace(userID) == "" || userID == "anonymous" {
		return nil, nil
	}
	granted, err := kb.New(d.gdb).GrantedKBsFull(ctx, userID, appID)
	if err != nil || len(granted) == 0 {
		return nil, err
	}
	cfg, err := d.kbConfig()
	if err != nil {
		return nil, err
	}
	// Query every granted KB in parallel — each is a Cloudflare round-trip, so
	// sequential fan-out would make search slow (and it's on the agent's path)
	// when an agent has many bases attached.
	var mu sync.Mutex
	var groups [][]harness.KnowledgeHit
	var wg sync.WaitGroup
	for _, g := range granted {
		g := g
		wg.Add(1)
		go func() {
			defer safego.Recover("server.knowledgeSearch")
			defer wg.Done()
			ing, ierr := rag.NewScopedIngestor(cfg, kbEmbedder{c: d.embeddingsClient}, g.OwnerScope)
			if ierr != nil {
				return
			}
			hits, qerr := ing.Query(ctx, g.ID, query, topK)
			if qerr != nil {
				if d.logger != nil {
					d.logger.Warn("knowledge search failed for a base", slog.String("kb", g.ID), slog.String("err", qerr.Error()))
				}
				return
			}
			group := make([]harness.KnowledgeHit, 0, len(hits))
			for _, h := range hits {
				group = append(group, harness.KnowledgeHit{Text: h.Text, Source: h.Source, Score: h.Score})
			}
			mu.Lock()
			groups = append(groups, group)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return harness.FairMerge(groups, topK), nil
}

// kbJobRegister records a running ingest's cancel func so a later delete/cancel
// can stop it. Returns a done() that both runs the cancel and unregisters.
func (d *Daemon) kbJobRegister(docID string, cancel context.CancelFunc) func() {
	d.kbJobsMu.Lock()
	if d.kbJobs == nil {
		d.kbJobs = map[string]context.CancelFunc{}
	}
	d.kbJobs[docID] = cancel
	d.kbJobsMu.Unlock()
	return func() {
		d.kbJobsMu.Lock()
		delete(d.kbJobs, docID)
		d.kbJobsMu.Unlock()
	}
}

// kbJobCancel stops an in-flight ingest for docID, if any.
func (d *Daemon) kbJobCancel(docID string) {
	d.kbJobsMu.Lock()
	cancel := d.kbJobs[docID]
	d.kbJobsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// reconcileStuckKBDocuments runs once at startup: any KB document still marked
// "indexing" is orphaned — its ingest goroutine died with the previous process
// (a crash or deploy) and will never finish. Mark such docs failed with a clear,
// re-indexable message instead of leaving a spinner forever. File sources keep
// their staged source, so the user can just hit Re-index.
func (d *Daemon) reconcileStuckKBDocuments() {
	if d.gdb == nil {
		return
	}
	res := d.gdb.Model(&models.KBDocument{}).
		Where("status = ?", "indexing").
		Updates(map[string]any{
			"status":     "failed",
			"error":      "Indexing was interrupted by a server restart. Re-index to retry.",
			"updated_at": time.Now(),
		})
	if res.Error == nil && res.RowsAffected > 0 {
		d.logger.Info("kb: reconciled interrupted indexing jobs", slog.Int64("count", res.RowsAffected))
	}
}

// GET /api/kb/{kb_id}/documents
func (d *Daemon) listKBDocuments(w http.ResponseWriter, r *http.Request) {
	userID, store, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	kbID := chi.URLParam(r, "kb_id")
	if _, err := store.Get(r.Context(), userID, kbID); err != nil {
		writeKBErr(w, err)
		return
	}
	var rows []models.KBDocument
	if err := d.gdb.WithContext(r.Context()).
		Where("kb_id = ?", kbID).Order("created_at desc").Find(&rows).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	out := make([]kbDocView, len(rows))
	for i := range rows {
		out[i] = kbDocViewOf(&rows[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"documents": out})
}

// POST /api/kb/{kb_id}/documents  (multipart, field "file")
// Stores the file, records a KBDocument{indexing}, returns at once, and ingests
// in the background (embeddings run in the worker; the daemon only orchestrates).
func (d *Daemon) uploadKBDocument(w http.ResponseWriter, r *http.Request) {
	userID, store, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	kbID := chi.URLParam(r, "kb_id")
	kbRow, err := store.Get(r.Context(), userID, kbID)
	if err != nil {
		writeKBErr(w, err)
		return
	}
	if !d.kbBackendReady(w) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, kbUploadMaxBytes)
	if err := r.ParseMultipartForm(kbUploadMaxBytes); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_multipart", err.Error())
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing_file", "form field 'file' required")
		return
	}
	defer file.Close()
	name := filepath.Base(header.Filename)
	if !rag.SupportedExt(filepath.Ext(name)) {
		writeError(w, http.StatusBadRequest, "unsupported_type", "unsupported file type: "+filepath.Ext(name))
		return
	}
	folder := strings.TrimSpace(r.FormValue("folder"))
	if folder == "" {
		folder = "/"
	}

	// Plan quota gate (control-plane, before staging/ingestion).
	if _, q := d.kbQuotaFor(r); q != kbQuotaUnlimited {
		usedBytes, usedDocs, _, uerr := store.Usage(r.Context(), userID)
		if uerr != nil {
			writeError(w, http.StatusInternalServerError, "kb_failed", uerr.Error())
			return
		}
		if msg := q.overDoc(usedBytes, usedDocs, header.Size); msg != "" {
			writeError(w, http.StatusPaymentRequired, "upgrade_required", msg)
			return
		}
	}

	// Stage the upload under the daemon data dir.
	stageDir := filepath.Join(d.cfg.Apps.Root, ".kb-staging", kbID)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	docID := uuid.NewString()
	stagePath := filepath.Join(stageDir, docID+"_"+name)
	dst, err := os.Create(stagePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	size, err := io.Copy(dst, file)
	dst.Close()
	if err != nil {
		os.Remove(stagePath)
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}

	doc := models.KBDocument{
		ID: docID, KBID: kbID, Name: name, Folder: folder,
		SourceType: "file", Status: "indexing", Bytes: size, SourcePath: stagePath,
		AddedBy: userID, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := d.gdb.Create(&doc).Error; err != nil {
		os.Remove(stagePath)
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}

	safego.Go("server.ingestKBDocument", func() { d.ingestKBDocument(kbRow.OwnerScope, kbID, docID, stagePath) })

	writeJSON(w, http.StatusOK, kbDocViewOf(&doc))
}

// ingestKBDocument dispatches the extract+index to the rag WORKER (heavy PDF/OCR/
// DOCX parsing never runs on the daemon), then records the status. The staged
// file is KEPT (SourcePath) so the document can be re-indexed later.
func (d *Daemon) ingestKBDocument(ownerScope, kbID, docID, stagePath string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	defer d.kbJobRegister(docID, cancel)() // deleting the doc stops this ingest

	setFailed := func(msg string) {
		d.gdb.Model(&models.KBDocument{}).Where("id = ?", docID).
			Updates(map[string]any{"status": "failed", "error": msg, "updated_at": time.Now()})
	}
	if d.bus == nil {
		setFailed("module bus unavailable")
		return
	}

	params, _ := json.Marshal(map[string]any{
		"knowledge_base": kbID, "path": stagePath, "source": docID, "owner_scope": ownerScope,
	})
	wctx := pkgmodule.WithModuleConfig(ctx, d.kbConfigMap())
	res, err := d.bus.Call(wctx, "rag", "ingest_kb_file", params)
	if err != nil {
		setFailed("ingest: " + err.Error())
		return
	}
	if !res.Success {
		setFailed(res.Error)
		return
	}
	data, _ := res.Data.(map[string]any)
	chunks := 0
	if c, ok := data["chunks"].(float64); ok {
		chunks = int(c)
	}
	if empty, _ := data["empty"].(bool); empty || chunks == 0 {
		setFailed("No text could be extracted — is this a scanned/image PDF? Try a text-based file or re-index.")
		return
	}
	// If the document was deleted while indexing, the just-upserted vectors would
	// be orphans — remove them instead of resurrecting a ghost "ready" row.
	if d.docGone(kbID, docID) {
		d.deleteDocVectors(context.Background(), ownerScope, kbID, &models.KBDocument{ID: docID, SourceType: "file", Chunks: chunks})
		return
	}
	// Store the extracted-TEXT bytes as the indexed size, so file and website
	// sources are measured in the same unit for the total-knowledge quota.
	upd := map[string]any{"status": "ready", "chunks": chunks, "error": "", "updated_at": time.Now()}
	if b, ok := data["bytes"].(float64); ok && b > 0 {
		upd["bytes"] = int64(b)
	}
	d.gdb.Model(&models.KBDocument{}).Where("id = ?", docID).Updates(upd)
}

// docGone reports whether a KB document row no longer exists (deleted while a
// background ingest was running).
func (d *Daemon) docGone(kbID, docID string) bool {
	var n int64
	d.gdb.Model(&models.KBDocument{}).Where("id = ? AND kb_id = ?", docID, kbID).Count(&n)
	return n == 0
}

// POST /api/kb/{kb_id}/website {url, max_pages?} — add a website as a source of
// this KB: crawl it and index its pages into the SAME vector namespace as the
// KB's files, so knowledge.search covers both. One source per crawled page.
func (d *Daemon) addKBWebsite(w http.ResponseWriter, r *http.Request) {
	userID, store, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	kbID := chi.URLParam(r, "kb_id")
	kbRow, err := store.Get(r.Context(), userID, kbID)
	if err != nil {
		writeKBErr(w, err)
		return
	}
	if !d.kbBackendReady(w) {
		return
	}
	var req struct {
		URL      string            `json:"url"`
		MaxPages int               `json:"max_pages"`
		Files    bool              `json:"files"`
		RenderJS bool              `json:"render_js"`
		Headers  map[string]string `json:"headers"`
		Schedule string            `json:"schedule"` // ""|off|daily|weekly|monthly
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	site := strings.TrimSpace(req.URL)
	if u, perr := url.Parse(site); perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "a valid http(s) URL is required")
		return
	}

	// Plan gate: cap crawl pages, and refuse a new document over the count limit.
	_, q := d.kbQuotaFor(r)
	maxPages := req.MaxPages
	if q == kbQuotaUnlimited {
		// Even "unlimited" needs an explicit page ceiling, else the crawler's own
		// silent default (100) would cap admins without telling them. A generous,
		// KNOWN cap makes truncation reportable.
		if maxPages <= 0 {
			maxPages = 2000
		}
	} else {
		if q.MaxWebsitePages > 0 && (maxPages <= 0 || int64(maxPages) > q.MaxWebsitePages) {
			maxPages = int(q.MaxWebsitePages)
		}
		if _, usedDocs, _, uerr := store.Usage(r.Context(), userID); uerr == nil {
			if q.MaxDocs > 0 && usedDocs+1 > q.MaxDocs {
				writeError(w, http.StatusPaymentRequired, "upgrade_required",
					"The document limit is reached. Remove documents to make room.")
				return
			}
		}
	}

	docID := uuid.NewString()
	// Persist crawl opts, and the auth headers ENCRYPTED (sealed) so a private
	// site can be re-indexed without re-entering credentials — never in plaintext.
	optsJSON, _ := json.Marshal(map[string]any{"files": req.Files, "render_js": req.RenderJS})
	authEnc := ""
	if len(req.Headers) > 0 && d.sealer != nil {
		if hj, mErr := json.Marshal(req.Headers); mErr == nil {
			if sealed, sErr := d.sealer.Seal(hj); sErr == nil {
				authEnc = sealed
			}
		}
	}
	plan, _ := d.kbQuotaFor(r) // snapshot for background re-crawl quota resolution
	schedule := normalizeSchedule(req.Schedule)
	doc := models.KBDocument{
		ID: docID, KBID: kbID, Name: site, Folder: "/", SourceType: "website",
		URL: site, Opts: string(optsJSON), AuthEnc: authEnc, Status: "indexing", AddedBy: userID,
		Schedule: schedule, NextRun: nextRunFrom(schedule, time.Now()), Plan: plan,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := d.gdb.Create(&doc).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	safego.Go("server.ingestKBWebsite", func() {
		d.ingestKBWebsite(kbRow.OwnerScope, kbID, docID, site, maxPages, d.kbTotalCapFor(r),
			kbWebsiteOpts{Files: req.Files, RenderJS: req.RenderJS, Headers: req.Headers})
	})
	writeJSON(w, http.StatusOK, kbDocViewOf(&doc))
}

// POST /api/kb/{kb_id}/connector {connector} — add a connector (e.g. Notion) as
// a source of this KB: pull its documents from the Connector Hub (the user's own
// connection) and index them into the SAME namespace as the KB's files/websites,
// so knowledge.search covers everything.
func (d *Daemon) addKBConnector(w http.ResponseWriter, r *http.Request) {
	userID, store, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	kbID := chi.URLParam(r, "kb_id")
	kbRow, err := store.Get(r.Context(), userID, kbID)
	if err != nil {
		writeKBErr(w, err)
		return
	}
	if !d.kbBackendReady(w) {
		return
	}
	var req struct {
		Connector string   `json:"connector"`
		Schedule  string   `json:"schedule"`
		Items     []string `json:"items"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	connector := strings.ToLower(strings.TrimSpace(req.Connector))
	// Selected resource ids (Notion pages/databases…); empty = index everything.
	items := make([]string, 0, len(req.Items))
	for _, it := range req.Items {
		if s := strings.TrimSpace(it); s != "" {
			items = append(items, s)
		}
	}
	if connector == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "connector is required")
		return
	}
	// Plan gate: refuse a new document over the count limit (same as website).
	_, q := d.kbQuotaFor(r)
	if q != kbQuotaUnlimited {
		if _, usedDocs, _, uerr := store.Usage(r.Context(), userID); uerr == nil {
			if q.MaxDocs > 0 && usedDocs+1 > q.MaxDocs {
				writeError(w, http.StatusPaymentRequired, "upgrade_required",
					"The document limit is reached. Remove documents to make room.")
				return
			}
		}
	}
	docID := uuid.NewString()
	optsMap := map[string]any{"connector": connector}
	if len(items) > 0 {
		optsMap["items"] = items
	}
	optsJSON, _ := json.Marshal(optsMap)
	plan, _ := d.kbQuotaFor(r)
	schedule := normalizeSchedule(req.Schedule)
	doc := models.KBDocument{
		ID: docID, KBID: kbID, Name: connector, Folder: "/", SourceType: "connector",
		Opts: string(optsJSON), Status: "indexing", AddedBy: userID,
		Schedule: schedule, NextRun: nextRunFrom(schedule, time.Now()), Plan: plan,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := d.gdb.Create(&doc).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	// connectorUser = the PERSON whose Hub connection to pull from (raw user id,
	// no scope prefix). Connector tokens are per-user, so this is NOT the KB's
	// owner_scope ("user:<id>"/"team:<id>") — pass the caller's id explicitly.
	safego.Go("server.ingestKBConnector", func() {
		d.ingestKBConnector(kbRow.OwnerScope, userID, kbID, docID, connector, items, d.kbTotalCapFor(r))
	})
	writeJSON(w, http.StatusOK, kbDocViewOf(&doc))
}

// ingestKBConnector dispatches the connector pull+ingest to the rag WORKER.
func (d *Daemon) ingestKBConnector(ownerScope, connectorUser, kbID, docID, connector string, items []string, totalCap int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	defer d.kbJobRegister(docID, cancel)()
	setFailed := func(msg string) {
		d.gdb.Model(&models.KBDocument{}).Where("id = ?", docID).
			Updates(map[string]any{"status": "failed", "error": msg, "updated_at": time.Now()})
	}
	if d.bus == nil {
		setFailed("module bus unavailable")
		return
	}
	var maxBytes int64
	if totalCap > 0 {
		var used int64
		d.gdb.Model(&models.KBDocument{}).
			Where("kb_id IN (SELECT id FROM knowledge_bases WHERE owner_scope = (SELECT owner_scope FROM knowledge_bases WHERE id = ?)) AND id <> ?", kbID, docID).
			Select("COALESCE(SUM(bytes),0)").Scan(&used)
		maxBytes = totalCap - used
		if maxBytes <= 0 {
			setFailed("no space left in the total knowledge size allowed: remove documents to make room")
			return
		}
	}
	pmap := map[string]any{
		"knowledge_base": kbID, "connector": connector, "source": docID,
		"owner_scope": ownerScope, "connector_user": connectorUser, "max_bytes": maxBytes,
	}
	if len(items) > 0 {
		pmap["items"] = items
	}
	params, _ := json.Marshal(pmap)
	wctx := pkgmodule.WithModuleConfig(ctx, d.kbConfigMap())
	res, err := d.bus.Call(wctx, "rag", "ingest_connector", params)
	if err != nil {
		setFailed("index: " + err.Error())
		return
	}
	if !res.Success {
		setFailed(res.Error)
		return
	}
	data, _ := res.Data.(map[string]any)
	pagesRaw, _ := json.Marshal(data["pages"])
	var pages []rag.WebPage
	_ = json.Unmarshal(pagesRaw, &pages)
	chunks := 0
	for _, p := range pages {
		chunks += p.Chunks
	}
	bytes := int64(0)
	if b, ok := data["bytes"].(float64); ok {
		bytes = int64(b)
	}
	note := ""
	if t, _ := data["truncated"].(bool); t {
		note = "Partially indexed: the total knowledge size allowed is reached. Remove documents to index more."
	}
	// Deleted mid-index → remove the vectors so they aren't orphaned.
	if d.docGone(kbID, docID) {
		ing2, _ := rag.NewScopedIngestor(d.mustKBConfig(), kbEmbedder{c: d.embeddingsClient}, ownerScope)
		if ing2 != nil {
			_ = ing2.DeleteWebsite(context.Background(), kbID, docID, pages)
		}
		return
	}
	pj, _ := json.Marshal(pages)
	d.gdb.Model(&models.KBDocument{}).Where("id = ?", docID).
		Updates(map[string]any{"status": "ready", "chunks": chunks, "bytes": bytes, "pages": string(pj), "error": note, "updated_at": time.Now()})
}

// normalizeSchedule keeps only the intervals we support; anything else = off.
func normalizeSchedule(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "daily", "weekly", "monthly":
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return ""
	}
}

// nextRunFrom returns when a schedule should next fire, or zero when off.
func nextRunFrom(schedule string, from time.Time) time.Time {
	switch schedule {
	case "daily":
		return from.Add(24 * time.Hour)
	case "weekly":
		return from.Add(7 * 24 * time.Hour)
	case "monthly":
		return from.AddDate(0, 1, 0)
	default:
		return time.Time{}
	}
}

// kbWebsiteOpts carries the optional crawl enhancements from the request to the
// worker (linked files, JS render, per-source auth headers).
type kbWebsiteOpts struct {
	Files    bool
	RenderJS bool
	Headers  map[string]string
}

// kbTotalCapFor is the caller's total-indexed byte ceiling (-1 = unlimited),
// captured on the request so the background crawl can enforce it.
func (d *Daemon) kbTotalCapFor(r *http.Request) int64 {
	_, q := d.kbQuotaFor(r)
	return q.MaxTotalBytes
}

// ingestKBWebsite dispatches the crawl+ingest to the rag WORKER via the module
// bus. The daemon only orchestrates and waits on IO — the heavy crawl/extract/
// embed runs off-daemon, so a daemon fanning out to hundreds of agents is never
// slowed. maxBytes (>0) is the caller's remaining plan budget; the worker stops
// at it and reports truncated, which we surface as a partial-index note.
func (d *Daemon) ingestKBWebsite(ownerScope, kbID, docID, site string, maxPages int, totalCap int64, wopts kbWebsiteOpts) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	defer d.kbJobRegister(docID, cancel)() // deleting/cancelling the doc stops this crawl
	setFailed := func(msg string) {
		d.gdb.Model(&models.KBDocument{}).Where("id = ?", docID).
			Updates(map[string]any{"status": "failed", "error": msg, "updated_at": time.Now()})
	}
	if d.bus == nil {
		setFailed("module bus unavailable")
		return
	}

	// Remaining byte budget for this workspace's KBs (0 => unlimited).
	var maxBytes int64
	if totalCap > 0 {
		var used int64
		d.gdb.Model(&models.KBDocument{}).
			Where("kb_id IN (SELECT id FROM knowledge_bases WHERE owner_scope = (SELECT owner_scope FROM knowledge_bases WHERE id = ?)) AND id <> ?", kbID, docID).
			Select("COALESCE(SUM(bytes),0)").Scan(&used)
		maxBytes = totalCap - used
		if maxBytes <= 0 {
			setFailed("no space left in the total knowledge size allowed: remove documents to make room")
			return
		}
	}

	params, _ := json.Marshal(map[string]any{
		"knowledge_base": kbID, "url": site, "source": docID, "owner_scope": ownerScope,
		"max_pages": maxPages, "max_bytes": maxBytes,
		"files": wopts.Files, "render_js": wopts.RenderJS, "headers": wopts.Headers,
	})
	wctx := pkgmodule.WithModuleConfig(ctx, d.kbConfigMap())
	res, err := d.bus.Call(wctx, "rag", "ingest_website", params)
	if err != nil {
		setFailed("crawl: " + err.Error())
		return
	}
	if !res.Success {
		setFailed(res.Error)
		return
	}

	data, _ := res.Data.(map[string]any)
	pagesRaw, _ := json.Marshal(data["pages"])
	var pages []rag.WebPage
	_ = json.Unmarshal(pagesRaw, &pages)
	if len(pages) == 0 {
		setFailed("no readable pages found at " + site)
		return
	}
	chunks := 0
	for _, p := range pages {
		chunks += p.Chunks
	}
	bytes := int64(0)
	if b, ok := data["bytes"].(float64); ok {
		bytes = int64(b)
	}
	reason, _ := data["trunc_reason"].(string)
	note := ""
	switch reason {
	case "bytes":
		note = "Partially indexed: reached your plan's total knowledge limit before the whole site was covered. Upgrade or remove documents to index more."
	case "pages":
		note = "Partially indexed: reached the crawl page limit (" + strconv.Itoa(maxPages) + " pages). The site may have more pages. Upgrade for a higher limit."
	}
	// Deleted mid-crawl → the crawled page vectors would be orphans; remove them.
	if d.docGone(kbID, docID) {
		ing2, _ := rag.NewScopedIngestor(d.mustKBConfig(), kbEmbedder{c: d.embeddingsClient}, ownerScope)
		if ing2 != nil {
			_ = ing2.DeleteWebsite(context.Background(), kbID, docID, pages)
		}
		return
	}
	pj, _ := json.Marshal(pages)
	d.gdb.Model(&models.KBDocument{}).Where("id = ?", docID).
		Updates(map[string]any{"status": "ready", "chunks": chunks, "bytes": bytes, "pages": string(pj), "error": note, "updated_at": time.Now()})
}

func (d *Daemon) mustKBConfig() rag.Config {
	cfg, _ := d.kbConfig()
	return cfg
}

// POST /api/kb/{kb_id}/query {query, top_k} — search the KB (tests / E2E).
func (d *Daemon) queryKB(w http.ResponseWriter, r *http.Request) {
	userID, store, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	kbID := chi.URLParam(r, "kb_id")
	kbRow, err := store.Get(r.Context(), userID, kbID)
	if err != nil {
		writeKBErr(w, err)
		return
	}
	if !d.kbBackendReady(w) {
		return
	}
	var req struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Query) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "query is required")
		return
	}
	if req.TopK <= 0 {
		req.TopK = 5
	}
	cfg, err := d.kbConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	ing, err := rag.NewScopedIngestor(cfg, kbEmbedder{c: d.embeddingsClient}, kbRow.OwnerScope)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	hits, err := ing.Query(r.Context(), kbID, req.Query, req.TopK)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "query_failed", err.Error())
		return
	}
	out := make([]map[string]any, len(hits))
	for i, h := range hits {
		out[i] = map[string]any{"text": h.Text, "source": h.Source, "chunk": h.Chunk, "score": h.Score}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": out})
}

// DELETE /api/kb/{kb_id}/documents/{doc_id}
func (d *Daemon) deleteKBDocument(w http.ResponseWriter, r *http.Request) {
	userID, store, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	kbID := chi.URLParam(r, "kb_id")
	kbRow, err := store.Get(r.Context(), userID, kbID)
	if err != nil {
		writeKBErr(w, err)
		return
	}
	docID := chi.URLParam(r, "doc_id")
	var doc models.KBDocument
	if err := d.gdb.WithContext(r.Context()).First(&doc, "id = ? AND kb_id = ?", docID, kbID).Error; err != nil {
		writeError(w, http.StatusNotFound, "kb_not_found", "document not found")
		return
	}
	// Stop an in-flight crawl/ingest for this doc before removing it, so it can't
	// keep writing vectors after the row is gone.
	d.kbJobCancel(docID)
	d.deleteDocVectors(r.Context(), kbRow.OwnerScope, kbID, &doc)
	if doc.SourcePath != "" {
		_ = os.Remove(doc.SourcePath)
	}
	if err := d.gdb.WithContext(r.Context()).Delete(&models.KBDocument{}, "id = ?", docID).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// deleteDocVectors removes a document's chunks from the vector store (file =
// delete-by-ids, website = every page). No-op when the doc has no chunks. Shared
// by delete and re-index (re-index deletes first to avoid orphans/duplicates).
func (d *Daemon) deleteDocVectors(ctx context.Context, ownerScope, kbID string, doc *models.KBDocument) {
	if doc.Chunks <= 0 {
		return
	}
	cfg, cerr := d.kbConfig()
	if cerr != nil {
		return
	}
	ing, eerr := rag.NewScopedIngestor(cfg, kbEmbedder{c: d.embeddingsClient}, ownerScope)
	if eerr != nil {
		return
	}
	// website and connector both index many keyed pages under one document and
	// store them in Pages → delete every page (same machinery, no orphans).
	if doc.SourceType == "website" || doc.SourceType == "connector" {
		var pages []rag.WebPage
		if json.Unmarshal([]byte(doc.Pages), &pages) == nil {
			_ = ing.DeleteWebsite(ctx, kbID, doc.ID, pages)
		}
		return
	}
	_ = ing.DeleteDoc(ctx, kbID, doc.ID, doc.Chunks)
}

// POST /api/kb/{kb_id}/documents/{doc_id}/reindex — delete this document's
// existing vectors, then re-run indexing from its kept source (staged file or
// crawl URL). Delete-first guarantees no duplicate/orphan chunks.
func (d *Daemon) reindexKBDocument(w http.ResponseWriter, r *http.Request) {
	userID, store, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	kbID := chi.URLParam(r, "kb_id")
	kbRow, err := store.Get(r.Context(), userID, kbID)
	if err != nil {
		writeKBErr(w, err)
		return
	}
	docID := chi.URLParam(r, "doc_id")
	var doc models.KBDocument
	if err := d.gdb.WithContext(r.Context()).First(&doc, "id = ? AND kb_id = ?", docID, kbID).Error; err != nil {
		writeError(w, http.StatusNotFound, "kb_not_found", "document not found")
		return
	}
	if doc.SourceType == "file" && doc.SourcePath == "" {
		writeError(w, http.StatusBadRequest, "no_source", "this document has no kept source to re-index; delete and re-upload")
		return
	}

	// Delete-first, then reset to indexing and re-run.
	d.deleteDocVectors(r.Context(), kbRow.OwnerScope, kbID, &doc)
	d.gdb.Model(&models.KBDocument{}).Where("id = ?", docID).
		Updates(map[string]any{"status": "indexing", "chunks": 0, "error": "", "pages": "", "updated_at": time.Now()})

	if doc.SourceType == "website" {
		var wo struct {
			Files    bool `json:"files"`
			RenderJS bool `json:"render_js"`
		}
		_ = json.Unmarshal([]byte(doc.Opts), &wo)
		// Restore the sealed auth headers so a private site re-indexes as-is.
		var headers map[string]string
		if doc.AuthEnc != "" && d.sealer != nil {
			if plain, oErr := d.sealer.Open(doc.AuthEnc); oErr == nil {
				_ = json.Unmarshal(plain, &headers)
			}
		}
		safego.Go("server.ingestKBWebsite", func() {
			d.ingestKBWebsite(kbRow.OwnerScope, kbID, docID, doc.URL, int(d.kbWebsitePagesCap(r)), d.kbTotalCapFor(r),
				kbWebsiteOpts{Files: wo.Files, RenderJS: wo.RenderJS, Headers: headers})
		})
	} else if doc.SourceType == "connector" {
		var co struct {
			Connector string   `json:"connector"`
			Items     []string `json:"items"`
		}
		_ = json.Unmarshal([]byte(doc.Opts), &co)
		if co.Connector == "" {
			co.Connector = doc.Name
		}
		connectorUser := doc.AddedBy
		if connectorUser == "" {
			connectorUser = userID
		}
		// Re-index the SAME selected resources (empty = everything), so a scoped
		// import stays scoped on refresh.
		safego.Go("server.ingestKBConnector", func() {
			d.ingestKBConnector(kbRow.OwnerScope, connectorUser, kbID, docID, co.Connector, co.Items, d.kbTotalCapFor(r))
		})
	} else {
		safego.Go("server.ingestKBDocument", func() { d.ingestKBDocument(kbRow.OwnerScope, kbID, docID, doc.SourcePath) })
	}
	doc.Status = "indexing"
	doc.Chunks = 0
	writeJSON(w, http.StatusOK, kbDocViewOf(&doc))
}

// PUT /api/kb/{kb_id}/documents/{doc_id}/schedule {schedule} — set a website
// source's automatic re-crawl interval (off|daily|weekly|monthly). Re-snapshots
// the caller's plan so background runs resolve quota correctly and never exceed it.
func (d *Daemon) setKBDocumentSchedule(w http.ResponseWriter, r *http.Request) {
	userID, store, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	kbID := chi.URLParam(r, "kb_id")
	if _, err := store.Get(r.Context(), userID, kbID); err != nil {
		writeKBErr(w, err)
		return
	}
	docID := chi.URLParam(r, "doc_id")
	var doc models.KBDocument
	if err := d.gdb.WithContext(r.Context()).First(&doc, "id = ? AND kb_id = ?", docID, kbID).Error; err != nil {
		writeError(w, http.StatusNotFound, "kb_not_found", "document not found")
		return
	}
	if doc.SourceType != "website" {
		writeError(w, http.StatusBadRequest, "not_a_website", "only website sources can be scheduled")
		return
	}
	var req struct {
		Schedule string `json:"schedule"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	plan, _ := d.kbQuotaFor(r)
	if err := d.setKBDocSchedule(kbID, docID, req.Schedule, plan); err != nil {
		writeError(w, http.StatusInternalServerError, "kb_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedule": normalizeSchedule(req.Schedule)})
}

// kbWebsitePagesCap is the caller's per-crawl page cap (0 = unlimited).
func (d *Daemon) kbWebsitePagesCap(r *http.Request) int64 {
	_, q := d.kbQuotaFor(r)
	if q.MaxWebsitePages < 0 {
		// Unlimited (admin/self-host) still needs an explicit, KNOWN ceiling: 0
		// would be read downstream as "use the crawler's silent default" (100 on
		// the JS-render path), quietly capping admins and reporting "0 pages".
		// Match the add-website handler's generous cap so truncation is truthful.
		return 2000
	}
	return q.MaxWebsitePages
}

// GET /api/kb/source-items?connector=notion&cursor=&limit= — list a connector's
// selectable resources (Notion pages/databases, Drive folders…) so the UI can
// offer a "choose what to index" checklist. Uses the caller's own Hub
// connection; connector-agnostic (the Hub decides what's browsable).
func (d *Daemon) listKBConnectorItems(w http.ResponseWriter, r *http.Request) {
	userID, _, ok := d.kbCaller(w, r)
	if !ok {
		return
	}
	connector := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("connector")))
	if connector == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "connector is required")
		return
	}
	cursor := r.URL.Query().Get("cursor")
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	items, next, hasMore, err := indexer.ListHubSource(r.Context(), connector, userID, cursor, limit)
	if err != nil {
		writeError(w, http.StatusBadGateway, "hub_unavailable", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "cursor": next, "has_more": hasMore})
}

type knowledgeGrants struct{ d *Daemon }

func (k knowledgeGrants) HasKnowledge(ctx context.Context, userID, appID string) bool {
	if k.d == nil || k.d.gdb == nil || userID == "" || userID == "anonymous" {
		return false
	}
	ids, err := kb.New(k.d.gdb).GrantedKBs(ctx, userID, appID)
	return err == nil && len(ids) > 0
}
