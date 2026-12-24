package rag

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/workdir"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/indexer"
	"github.com/tidert/tidert/runtime/internal/platform/flexjson"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type engEntry struct {
	eng    *Engine
	specs  []indexer.SourceSpec
	usedAt time.Time
}

const engineTTL = 30 * time.Minute

// errStopPull stops PullHubSource early once the byte budget is hit (not a failure).
var errStopPull = errors.New("byte budget reached")

// heavyIngestSem bounds how many CPU-heavy KB ingest jobs (PDF/OCR extraction,
// website crawls) run at once ACROSS the whole worker, so a burst of uploads can
// never saturate the box's CPU and starve the co-located daemon. Light ops
// (knowledge.search / query) are NOT gated — they return in milliseconds. Excess
// jobs queue (the caller shows "indexing" meanwhile). Tunable via
// TIDE_KB_INGEST_CONCURRENCY; default = ~half the cores, min 1.
var heavyIngestSem = make(chan struct{}, heavyIngestLimit())

func heavyIngestLimit() int {
	if v := strings.TrimSpace(os.Getenv("TIDE_KB_INGEST_CONCURRENCY")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	n := runtime.NumCPU() / 2
	if n < 1 {
		n = 1
	}
	return n
}

// acquireHeavy blocks until a heavy-ingest slot is free or ctx is done. Returns a
// release func (no-op on failure).
func acquireHeavy(ctx context.Context) (func(), error) {
	select {
	case heavyIngestSem <- struct{}{}:
		return func() { <-heavyIngestSem }, nil
	case <-ctx.Done():
		return func() {}, ctx.Err()
	}
}

type Module struct {
	module.Base
	mu         sync.Mutex
	engines    map[string]*engEntry
	maxEngines int
	idx        *indexer.Service
}

func New() *Module {
	m := &Module{engines: map[string]*engEntry{}, maxEngines: 256, idx: indexer.NewService(cursorStore(), 8)}
	m.Base = module.Base{
		ID:          "rag",
		Version:     "1.0.0",
		Description: "Advanced RAG — per-app knowledge bases on the app's vector server, with chunking, semantic search and citations.",
		SupportedPlatforms: []domainmodule.Platform{
			domainmodule.PlatformLinux, domainmodule.PlatformMacOS, domainmodule.PlatformWindows,
		},
		ConfigSchema: module.SchemaFromType(&Config{}),
	}

	m.RegisterTool(module.Tool{
		Name:        "create_knowledge_base",
		Description: "Create a knowledge base (a collection on the app's vector server) sized to the embedding model.",
		Params: []tool.ParamSpec{
			{Name: "name", Type: "string", Description: "Knowledge base name.", Required: true},
			{Name: "description", Type: "string", Description: "Optional human description."},
		},
		RiskLevel: tool.RiskLow, Tags: []string{"rag", "knowledge"}, CLILabel: "Create KB", CLIParam: "name",
		Handler: m.createKB,
	})
	m.RegisterTool(module.Tool{
		Name:        "list_knowledge_bases",
		Description: "List the knowledge bases on the app's vector server with their document counts.",
		RiskLevel:   tool.RiskLow, Tags: []string{"rag", "knowledge"}, CLILabel: "List KBs",
		Handler: m.listKBs,
	})
	m.RegisterTool(module.Tool{
		Name:        "knowledge_base_stats",
		Description: "Document count + details for one knowledge base.",
		Params:      []tool.ParamSpec{{Name: "name", Type: "string", Description: "Knowledge base name.", Required: true}},
		RiskLevel:   tool.RiskLow, Tags: []string{"rag", "knowledge"}, CLILabel: "KB stats", CLIParam: "name",
		Handler: m.kbStats,
	})
	m.RegisterTool(module.Tool{
		Name:        "delete_knowledge_base",
		Description: "Delete a knowledge base and all its vectors. Irreversible.",
		Params:      []tool.ParamSpec{{Name: "name", Type: "string", Description: "Knowledge base name.", Required: true}},
		RiskLevel:   tool.RiskHigh, Tags: []string{"rag", "knowledge"}, CLILabel: "Delete KB", CLIParam: "name",
		Handler: m.deleteKB,
	})
	m.RegisterTool(module.Tool{
		Name:        "ingest",
		Description: "Ingest raw text into a knowledge base : chunk, embed and store with citation metadata.",
		Params: []tool.ParamSpec{
			{Name: "knowledge_base", Type: "string", Description: "Target knowledge base.", Required: true},
			{Name: "text", Type: "string", Description: "Raw text to ingest.", Required: true},
			{Name: "source", Type: "string", Description: "Citation label for this text (title or filename)."},
			{Name: "metadata", Type: "object", Description: "Optional tags stored with each chunk and usable as retrieval filters (e.g. team, doc_type)."},
		},
		RiskLevel: tool.RiskLow, Tags: []string{"rag", "ingest"}, CLILabel: "Ingest", CLIParam: "knowledge_base",
		Handler: m.ingest,
	})
	m.RegisterTool(module.Tool{
		Name:        "ingest_file",
		Description: "Ingest one file into a knowledge base : extract text (txt/md/code/csv/json/html/pdf/docx/xlsx/pptx + legacy office via LibreOffice), chunk, embed and store.",
		Params: []tool.ParamSpec{
			{Name: "knowledge_base", Type: "string", Description: "Target knowledge base.", Required: true},
			{Name: "path", Type: "string", Description: "File path to ingest.", Required: true, Path: true},
			{Name: "source", Type: "string", Description: "Citation label (defaults to the filename)."},
		},
		RiskLevel: tool.RiskLow, Tags: []string{"rag", "ingest"}, CLILabel: "Ingest file", CLIParam: "path",
		Handler: m.ingestFile,
	})
	m.RegisterTool(module.Tool{
		Name:        "ingest_directory",
		Description: "Ingest every supported file in a directory (chunk, embed, store). Skips unsupported/binary files.",
		Params: []tool.ParamSpec{
			{Name: "knowledge_base", Type: "string", Description: "Target knowledge base.", Required: true},
			{Name: "path", Type: "string", Description: "Directory to ingest.", Required: true, Path: true},
			{Name: "recursive", Type: "boolean", Description: "Recurse into sub-directories (default true).", Default: true},
			{Name: "extensions", Type: "string_list", Description: "Restrict to these extensions (e.g. .md,.pdf). Empty = all supported."},
			{Name: "max_files", Type: "integer", Description: "Cap on files ingested (default 1000)."},
		},
		RiskLevel: tool.RiskLow, Tags: []string{"rag", "ingest"}, CLILabel: "Ingest dir", CLIParam: "path",
		Handler: m.ingestDirectory,
	})
	m.RegisterTool(module.Tool{
		Name:        "ingest_kb_file",
		Description: "Extract + index one staged file into a knowledge base (control-plane). Runs in the worker.",
		Params: []tool.ParamSpec{
			{Name: "knowledge_base", Type: "string", Description: "Target knowledge base.", Required: true},
			{Name: "path", Type: "string", Description: "Absolute path of the staged file.", Required: true},
			{Name: "source", Type: "string", Description: "Deterministic source id (the document id).", Required: true},
			{Name: "owner_scope", Type: "string", Description: "Workspace scope namespace."},
		},
		Internal:  true,
		RiskLevel: tool.RiskHigh, Tags: []string{"rag", "ingest", "admin"}, CLILabel: "Ingest KB file", CLIParam: "path",
		Handler: m.ingestKBFileTool,
	})
	m.RegisterTool(module.Tool{
		Name:        "ingest_website",
		Description: "Crawl a website and ingest its pages into a knowledge base (control-plane). Stops at max_bytes and reports truncated. Runs in the worker.",
		Params: []tool.ParamSpec{
			{Name: "knowledge_base", Type: "string", Description: "Target knowledge base.", Required: true},
			{Name: "url", Type: "string", Description: "Root URL to crawl.", Required: true},
			{Name: "source", Type: "string", Description: "Document id (namespaces page chunk ids).", Required: true},
			{Name: "owner_scope", Type: "string", Description: "Workspace scope namespace."},
			{Name: "max_pages", Type: "integer", Description: "Cap on pages crawled."},
			{Name: "max_bytes", Type: "integer", Description: "Cap on total page-text bytes indexed (0 = unlimited)."},
			{Name: "files", Type: "boolean", Description: "Also index linked PDF/DOCX/text files."},
			{Name: "render_js", Type: "boolean", Description: "Render pages in a real browser (SPA sites)."},
			{Name: "headers", Type: "object", Description: "Auth headers (Cookie/Authorization) for a private site."},
		},
		Internal:  true,
		RiskLevel: tool.RiskHigh, Tags: []string{"rag", "ingest", "admin"}, CLILabel: "Ingest website", CLIParam: "url",
		Handler: m.ingestWebsiteTool,
	})
	m.RegisterTool(module.Tool{
		Name:        "ingest_connector",
		Description: "Index a connector (e.g. Notion) into a knowledge base by pulling its documents from the Connector Hub (control-plane). Runs in the worker.",
		Params: []tool.ParamSpec{
			{Name: "knowledge_base", Type: "string", Description: "Target knowledge base.", Required: true},
			{Name: "connector", Type: "string", Description: "Connector id to index (e.g. notion).", Required: true},
			{Name: "source", Type: "string", Description: "Document id (namespaces page chunk ids).", Required: true},
			{Name: "owner_scope", Type: "string", Description: "Workspace scope namespace."},
			{Name: "max_bytes", Type: "integer", Description: "Cap on total text bytes indexed (0 = unlimited)."},
			{Name: "items", Type: "array", Description: "Resource ids to index (Notion pages/databases…). Empty = index everything the connection can see.", Items: &tool.ParamSpec{Type: "string"}},
		},
		Internal:  true,
		RiskLevel: tool.RiskHigh, Tags: []string{"rag", "ingest", "admin"}, CLILabel: "Ingest connector", CLIParam: "connector",
		Handler: m.ingestConnectorTool,
	})
	m.RegisterTool(module.Tool{
		Name:        "reindex",
		Description: "Re-index all configured sources now through the indexation service (admin / control-plane). Returns per-source counts.",
		Internal:    true,
		RiskLevel:   tool.RiskHigh, Tags: []string{"rag", "admin"}, CLILabel: "Reindex sources",
		Handler: m.reindex,
	})
	m.RegisterTool(module.Tool{
		Name:        "index_stats",
		Description: "Indexation service runtime metrics : syncs, docs upserted/deleted, dead-lettered, watch events/errors, lease skips, in-flight, jobs, watches.",
		Internal:    true,
		RiskLevel:   tool.RiskLow, Tags: []string{"rag", "admin"}, CLILabel: "Index stats",
		Handler: m.indexStats,
	})
	m.RegisterTool(module.Tool{
		Name:        "migrate_embeddings",
		Description: "Re-embed a knowledge base with a different embedding model into a new knowledge base (preserves text, source, position and metadata).",
		Params: []tool.ParamSpec{
			{Name: "knowledge_base", Type: "string", Description: "Source knowledge base.", Required: true},
			{Name: "target", Type: "string", Description: "Target knowledge base (default: <source>__<model>)."},
			{Name: "model", Type: "string", Description: "New embedding model id (default: the configured model)."},
		},
		Internal:  true,
		RiskLevel: tool.RiskMedium, Tags: []string{"rag", "admin"}, CLILabel: "Migrate embeddings", CLIParam: "knowledge_base",
		Handler: m.migrateEmbeddings,
	})
	m.RegisterTool(module.Tool{
		Name:        "query",
		Description: "Search a knowledge base and return the top chunks with citations.",
		Params: []tool.ParamSpec{
			{Name: "query", Type: "string", Description: "Natural-language question.", Required: true},
			{Name: "knowledge_base", Type: "string", Description: "Optional. Omit to let the engine route to the app's knowledge base(s) automatically."},
			{Name: "top_k", Type: "integer", Description: "Max chunks to return (default from config)."},
		},
		RiskLevel: tool.RiskLow, Tags: []string{"rag", "search"}, CLILabel: "RAG query", CLIParam: "query",
		Handler: m.query,
	})

	return m
}

func (m *Module) Stop(ctx context.Context) error {
	m.idx.Shutdown(ctx)
	m.mu.Lock()
	for k, ent := range m.engines {
		_ = ent.eng.Close()
		delete(m.engines, k)
	}
	m.mu.Unlock()
	return m.Base.Stop(ctx)
}

func (m *Module) engineFor(ctx context.Context) (*Engine, error) {
	return m.engineForScope(ctx, "")
}

// trustedScope returns the owner_scope to use: the requested workspace scope
// ONLY for a control-plane call (no app identity); an agent/app call gets ""
// (its own appNS), so it can never target another workspace via owner_scope.
func trustedScope(ctx context.Context, requested string) string {
	if strings.TrimSpace(module.AppID(ctx)) != "" {
		return ""
	}
	return requested
}

// engineForScope builds (or reuses) the engine. ownerScope empty = the app's own
// namespace (appNS); when set (a workspace KB), the namespace is
// ResolveScopeNS(ownerScope) so the collection is shared across the workspace.
func (m *Module) engineForScope(ctx context.Context, ownerScope string) (*Engine, error) {
	cfgMap := module.ModuleConfigFrom(ctx)
	cfg, err := ParseConfig(cfgMap)
	if err != nil {
		return nil, err
	}
	emb := module.EmbedderFrom(ctx)
	if emb == nil {
		return nil, fmt.Errorf("knowledge base unavailable: set knowledge.vector in the runtime config")
	}
	ns := appNS(module.AppID(ctx))
	if ownerScope != "" && strings.TrimSpace(module.AppID(ctx)) == "" {
		ns = ResolveScopeNS(ownerScope)
	} else if safehttp.EgressGuarded() && !cfg.ACL.Enabled {
		if uid := strings.TrimSpace(module.UserID(ctx)); uid != "" && uid != "local" && uid != "anonymous" {
			ns = ns + "__u_" + ResolveScopeNS("user:"+uid)
		}
	}
	key := ns + "\x00" + hashConfig(cfgMap)

	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if ent, ok := m.engines[key]; ok {
		ent.usedAt = now
		return ent.eng, nil
	}
	be, err := newBackend(cfg)
	if err != nil {
		return nil, err
	}
	be = newPrefixedBackend(be, ns)
	owner := module.AppID(ctx)
	e := NewEngine(cfg, be, emb, module.RerankerFrom(ctx))

	sink := ragSink{eng: e}
	cdsn := cursorDSNFor(cfg)
	appDir := module.AppDir(ctx)
	var specs []indexer.SourceSpec
	for _, src := range cfg.Sources {
		if appDir != "" && src.Path != "" && !filepath.IsAbs(src.Path) {
			src.Path = filepath.Join(appDir, src.Path)
		}
		if spec, ok := specFor(src, cfg.AutoIndex); ok {
			spec.Owner = owner
			spec.CursorDSN = cdsn
			m.idx.Register(spec, sink)
			specs = append(specs, spec)
		}
	}
	m.engines[key] = &engEntry{eng: e, specs: specs, usedAt: now}
	m.evictLocked(now)
	return e, nil
}

func (m *Module) evictLocked(now time.Time) {
	for k, ent := range m.engines {
		if now.Sub(ent.usedAt) > engineTTL {
			m.dropLocked(k, ent)
		}
	}
	for len(m.engines) > m.maxEngines {
		var oldestKey string
		var oldest time.Time
		for k, ent := range m.engines {
			if oldestKey == "" || ent.usedAt.Before(oldest) {
				oldestKey, oldest = k, ent.usedAt
			}
		}
		if oldestKey == "" {
			break
		}
		m.dropLocked(oldestKey, m.engines[oldestKey])
	}
}

func (m *Module) dropLocked(key string, ent *engEntry) {
	for _, s := range ent.specs {
		m.idx.Deregister(s)
	}
	_ = ent.eng.Close()
	delete(m.engines, key)
}

func (m *Module) createKB(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(raw, &p)
	kb := kbName(p.Name)
	eng, err := m.engineFor(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}
	vecs, dim, err := eng.embed.EmbedModel(ctx, eng.model, pkgmoduleRoleDocument, []string{"dimension probe"})
	if err != nil || len(vecs) == 0 || dim == 0 {
		return fail(fmt.Sprintf("probe embedding failed: %v", err)), nil
	}
	if err := eng.backend.EnsureKB(ctx, kb, dim); err != nil {
		return fail(err.Error()), nil
	}
	return ok(map[string]any{"name": kb, "dimension": dim, "model": eng.model, "created": true}), nil
}

func (m *Module) listKBs(ctx context.Context, _ json.RawMessage) (tool.Result, error) {
	eng, err := m.engineFor(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}
	names, err := eng.backend.ListKBs(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}
	sort.Strings(names)
	kbs := make([]map[string]any, 0, len(names))
	for _, n := range names {
		info, _ := eng.backend.KBInfo(ctx, n)
		kbs = append(kbs, map[string]any{"name": n, "documents": info.Count, "dimension": info.Dim})
	}
	return ok(map[string]any{"knowledge_bases": kbs, "count": len(kbs)}), nil
}

func (m *Module) kbStats(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &p)
	kb := kbName(p.Name)
	eng, err := m.engineFor(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}
	count, err := eng.backend.CountKB(ctx, kb)
	if err != nil {
		return fail(err.Error()), nil
	}
	return ok(map[string]any{"name": kb, "documents": count}), nil
}

func (m *Module) deleteKB(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &p)
	kb := kbName(p.Name)
	eng, err := m.engineFor(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}
	if err := eng.DeleteKB(ctx, kb); err != nil {
		return fail(err.Error()), nil
	}
	return ok(map[string]any{"name": kb, "deleted": true}), nil
}

func (m *Module) ingest(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		KnowledgeBase string         `json:"knowledge_base"`
		Name          string         `json:"name"`
		Text          string         `json:"text"`
		Source        string         `json:"source"`
		Metadata      map[string]any `json:"metadata"`
	}
	_ = json.Unmarshal(raw, &p)
	kb := kbName(p.KnowledgeBase, p.Name)
	if strings.TrimSpace(p.Text) == "" {
		return fail("text is required"), nil
	}
	eng, err := m.engineFor(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}
	n, err := eng.IngestWithMeta(ctx, kb, p.Text, p.Source, p.Metadata)
	if err != nil {
		return fail(err.Error()), nil
	}
	return ok(map[string]any{"knowledge_base": kb, "chunks": n}), nil
}

// ingestKBFileTool extracts + indexes one staged file IN THE WORKER, so heavy
// PDF/OCR/DOCX parsing never runs on the daemon. Returns chunks + empty=true
// when no text could be extracted (caller marks the doc failed, not "ready").
func (m *Module) ingestKBFileTool(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		KnowledgeBase string `json:"knowledge_base"`
		Path          string `json:"path"`
		Source        string `json:"source"`
		OwnerScope    string `json:"owner_scope"`
	}
	_ = json.Unmarshal(raw, &p)
	if strings.TrimSpace(p.KnowledgeBase) == "" || strings.TrimSpace(p.Path) == "" || strings.TrimSpace(p.Source) == "" {
		return fail("knowledge_base, path and source are required"), nil
	}
	if module.SessionID(ctx) != "" {
		return fail("ingest_kb_file is a control-plane operation and cannot be called from an agent session"), nil
	}
	release, aerr := acquireHeavy(ctx)
	if aerr != nil {
		return fail(aerr.Error()), nil
	}
	defer release()
	loaded, err := LoadFile(p.Path)
	if err != nil {
		return fail(err.Error()), nil
	}
	if strings.TrimSpace(loaded.Text) == "" {
		return ok(map[string]any{"chunks": 0, "empty": true}), nil
	}
	cfg, err := ParseConfig(module.ModuleConfigFrom(ctx))
	if err != nil {
		return fail(err.Error()), nil
	}
	ing, err := NewScopedIngestor(cfg, module.EmbedderFrom(ctx), trustedScope(ctx, p.OwnerScope))
	if err != nil {
		return fail(err.Error()), nil
	}
	n, err := ing.Ingest(ctx, p.KnowledgeBase, p.Source, loaded.Text)
	if err != nil {
		return fail(err.Error()), nil
	}
	return ok(map[string]any{"chunks": n, "bytes": len(loaded.Text), "empty": n == 0}), nil
}

// ingestWebsiteTool runs the website crawl+ingest IN THE WORKER (this module is
// worker-hosted), so the daemon only orchestrates — the heavy crawl/extract
// never touches the request-serving daemon that fans out to hundreds of agents.
func (m *Module) ingestWebsiteTool(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		KnowledgeBase string            `json:"knowledge_base"`
		URL           string            `json:"url"`
		Source        string            `json:"source"`
		OwnerScope    string            `json:"owner_scope"`
		MaxPages      int               `json:"max_pages"`
		MaxBytes      int64             `json:"max_bytes"`
		Files         bool              `json:"files"`
		RenderJS      bool              `json:"render_js"`
		Headers       map[string]string `json:"headers"`
	}
	_ = json.Unmarshal(raw, &p)
	if strings.TrimSpace(p.KnowledgeBase) == "" || strings.TrimSpace(p.URL) == "" || strings.TrimSpace(p.Source) == "" {
		return fail("knowledge_base, url and source are required"), nil
	}
	if module.SessionID(ctx) != "" {
		return fail("ingest_website is a control-plane operation and cannot be called from an agent session"), nil
	}
	release, aerr := acquireHeavy(ctx)
	if aerr != nil {
		return fail(aerr.Error()), nil
	}
	defer release()
	cfg, err := ParseConfig(module.ModuleConfigFrom(ctx))
	if err != nil {
		return fail(err.Error()), nil
	}
	ing, err := NewScopedIngestor(cfg, module.EmbedderFrom(ctx), trustedScope(ctx, p.OwnerScope))
	if err != nil {
		return fail(err.Error()), nil
	}
	res, err := ing.IngestWebsite(ctx, p.KnowledgeBase, p.Source, p.URL, WebCrawlOpts{
		MaxPages: p.MaxPages, Files: p.Files, RenderJS: p.RenderJS, Headers: p.Headers,
	}, p.MaxBytes)
	if err != nil {
		// Roll back any pages already indexed before the crawl failed, so a failed
		// source never leaves orphan vectors the daemon can't find to delete.
		if len(res.Pages) > 0 {
			_ = ing.DeleteWebsite(ctx, p.KnowledgeBase, p.Source, res.Pages)
		}
		return fail(err.Error()), nil
	}
	return ok(map[string]any{
		"pages":        res.Pages,
		"bytes":        res.Bytes,
		"truncated":    res.Truncated,
		"trunc_reason": res.TruncReason,
	}), nil
}

// ingestConnectorTool pulls a connector's documents from the Connector Hub (the
// user's existing connection) and indexes them into the KB, reusing the website
// page-keying so deletion/reindex use the SAME machinery (no orphan vectors).
func (m *Module) ingestConnectorTool(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		KnowledgeBase string   `json:"knowledge_base"`
		Connector     string   `json:"connector"`
		Source        string   `json:"source"`
		OwnerScope    string   `json:"owner_scope"`
		ConnectorUser string   `json:"connector_user"`
		MaxBytes      int64    `json:"max_bytes"`
		Items         []string `json:"items"`
	}
	_ = json.Unmarshal(raw, &p)
	if strings.TrimSpace(p.KnowledgeBase) == "" || strings.TrimSpace(p.Connector) == "" || strings.TrimSpace(p.Source) == "" {
		return fail("knowledge_base, connector and source are required"), nil
	}
	if module.SessionID(ctx) != "" {
		return fail("ingest_connector is a control-plane operation and cannot be called from an agent session"), nil
	}
	callerUID := strings.TrimSpace(module.UserID(ctx))
	connUser := strings.TrimSpace(p.ConnectorUser)
	if callerUID != "" && callerUID != "local" && callerUID != "anonymous" {
		if connUser != "" && connUser != callerUID {
			return fail("connector_user does not match authenticated caller"), nil
		}
		connUser = callerUID
	} else if connUser == "" {
		connUser = strings.TrimPrefix(trustedScope(ctx, p.OwnerScope), "user:")
	}
	release, aerr := acquireHeavy(ctx)
	if aerr != nil {
		return fail(aerr.Error()), nil
	}
	defer release()
	cfg, err := ParseConfig(module.ModuleConfigFrom(ctx))
	if err != nil {
		return fail(err.Error()), nil
	}
	ing, err := NewScopedIngestor(cfg, module.EmbedderFrom(ctx), trustedScope(ctx, p.OwnerScope))
	if err != nil {
		return fail(err.Error()), nil
	}
	// owner_scope is the KB tenant; the Hub connection is resolved under the same
	// user id the daemon passed as owner_scope for this workspace.
	var pages []WebPage
	var bytes int64
	truncated := false
	perr := indexer.PullHubSource(ctx, p.Connector, connUser, p.Items, func(d indexer.HubSourceDoc) error {
		if p.MaxBytes > 0 && bytes+int64(len(d.Text)) > p.MaxBytes {
			truncated = true
			return errStopPull
		}
		label := d.Title
		if label == "" {
			label = d.URL
		}
		if label == "" {
			label = d.ID
		}
		n, iErr := ing.IngestAs(ctx, p.KnowledgeBase, pageIDKey(p.Source, d.ID), label, d.Text)
		if iErr != nil {
			return iErr
		}
		pages = append(pages, WebPage{URL: d.ID, Chunks: n})
		bytes += int64(len(d.Text))
		return nil
	})
	if perr != nil && perr != errStopPull {
		// Roll back any pages already indexed before the pull failed → no orphans.
		if len(pages) > 0 {
			_ = ing.DeleteWebsite(ctx, p.KnowledgeBase, p.Source, pages)
		}
		return fail(perr.Error()), nil
	}
	if len(pages) == 0 {
		return fail("no readable documents found for " + p.Connector + " — is a page shared with the connector?"), nil
	}
	return ok(map[string]any{"pages": pages, "bytes": bytes, "truncated": truncated}), nil
}

func (m *Module) ingestFile(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		KnowledgeBase string `json:"knowledge_base"`
		Name          string `json:"name"`
		Path          string `json:"path"`
		Source        string `json:"source"`
		OwnerScope    string `json:"owner_scope"`
	}
	_ = json.Unmarshal(raw, &p)
	kb := kbName(p.KnowledgeBase, p.Name)
	if strings.TrimSpace(p.Path) == "" {
		return fail("path is required"), nil
	}
	path, perr := enforceRAGPath(ctx, p.Path)
	if perr != nil {
		return fail(perr.Error()), nil
	}
	loaded, err := LoadFile(path)
	if err != nil {
		return fail(err.Error()), nil
	}
	eng, err := m.engineForScope(ctx, p.OwnerScope)
	if err != nil {
		return fail(err.Error()), nil
	}
	src := p.Source
	if src == "" {
		src = filepath.Base(path)
	}
	n, err := eng.Ingest(ctx, kb, loaded.Text, src)
	if err != nil {
		return fail(err.Error()), nil
	}
	return ok(map[string]any{"knowledge_base": kb, "file": path, "chunks": n}), nil
}

func (m *Module) ingestDirectory(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		KnowledgeBase string         `json:"knowledge_base"`
		Name          string         `json:"name"`
		Path          string         `json:"path"`
		Recursive     *flexjson.Bool `json:"recursive"`
		Extensions    []string       `json:"extensions"`
		MaxFiles      flexjson.Int   `json:"max_files"`
	}
	_ = json.Unmarshal(raw, &p)
	kb := kbName(p.KnowledgeBase, p.Name)
	if strings.TrimSpace(p.Path) == "" {
		return fail("path is required"), nil
	}
	recursive := p.Recursive == nil || bool(*p.Recursive)
	maxFiles := int(p.MaxFiles)
	if maxFiles <= 0 {
		maxFiles = 1000
	}
	allow := map[string]bool{}
	for _, e := range p.Extensions {
		allow[strings.ToLower(e)] = true
	}
	eng, err := m.engineFor(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}

	root, perr := enforceRAGPath(ctx, p.Path)
	if perr != nil {
		return fail(perr.Error()), nil
	}
	if _, derr := ingestDirRoot(root, p.Path); derr != nil {
		return fail(derr.Error()), nil
	}
	res, walkErr := ingestDir(ctx, eng, kb, root, recursive, maxFiles, allow)
	if walkErr != nil {
		return fail(walkErr.Error()), nil
	}
	// If every attempted file failed (e.g. the backend was unreachable or
	// embeddings were misconfigured for the whole call), this must not read
	// as success — the caller would otherwise believe an empty knowledge
	// base was fully indexed.
	if res.attempted > 0 && res.files == 0 {
		return fail(fmt.Sprintf("all %d matching file(s) failed to ingest; first error: %s", res.attempted, res.failedPaths[0])), nil
	}
	data := map[string]any{"knowledge_base": kb, "files": res.files, "chunks": res.chunks}
	if len(res.failedPaths) > 0 {
		data["failed_files"] = res.failedPaths
		data["failed_count"] = len(res.failedPaths)
	}
	return ok(data), nil
}

// directoryIngester is the slice of *Engine that walking a directory needs —
// narrowed so the walk logic can be exercised in tests without a real
// backend/embedder.
type directoryIngester interface {
	Ingest(ctx context.Context, kb, text, source string) (int, error)
}

type dirIngestResult struct {
	files, chunks, attempted int
	failedPaths              []string
}

const maxReportedIngestErrors = 20

// ingestDir walks root and ingests every supported, allowed file into kb.
// A file that fails to load or ingest is recorded in failedPaths and
// skipped — it never aborts the rest of the walk, but it is never silently
// dropped either.
func ingestDir(ctx context.Context, eng directoryIngester, kb, root string, recursive bool, maxFiles int, allow map[string]bool) (dirIngestResult, error) {
	var res dirIngestResult
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if !recursive && path != root {
				return fs.SkipDir
			}
			return nil
		}
		if res.files >= maxFiles {
			return fs.SkipAll
		}
		ext := strings.ToLower(filepath.Ext(path))
		if !SupportedExt(ext) || (len(allow) > 0 && !allow[ext]) {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		res.attempted++
		loaded, lerr := LoadFile(path)
		if lerr != nil {
			if len(res.failedPaths) < maxReportedIngestErrors {
				res.failedPaths = append(res.failedPaths, fmt.Sprintf("%s: %v", rel, lerr))
			}
			return nil
		}
		n, ierr := eng.Ingest(ctx, kb, loaded.Text, rel)
		if ierr != nil {
			if len(res.failedPaths) < maxReportedIngestErrors {
				res.failedPaths = append(res.failedPaths, fmt.Sprintf("%s: %v", rel, ierr))
			}
			return nil
		}
		res.files++
		res.chunks += n
		return nil
	})
	return res, walkErr
}

func (m *Module) query(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		KnowledgeBase string       `json:"knowledge_base"`
		Name          string       `json:"name"`
		Query         string       `json:"query"`
		TopK          flexjson.Int `json:"top_k"`
		OwnerScope    string       `json:"owner_scope"`
	}
	_ = json.Unmarshal(raw, &p)
	if strings.TrimSpace(p.Query) == "" {
		return fail("query is required"), nil
	}
	eng, err := m.engineForScope(ctx, p.OwnerScope)
	if err != nil {
		return fail(err.Error()), nil
	}

	requested := strings.TrimSpace(p.KnowledgeBase)
	if requested == "" {
		requested = strings.TrimSpace(p.Name)
	}
	kbs := resolveKBs(eng.cfg, requested)
	topK := int(p.TopK)
	if topK <= 0 {
		topK = eng.cfg.Pipeline.FinalTopK
	}

	hits, failed, qerr := queryKnowledgeBases(ctx, eng.Query, kbs, p.Query, topK)
	if qerr != nil {
		return fail(qerr.Error()), nil
	}
	if len(kbs) > 1 {
		sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
		if len(hits) > topK {
			hits = hits[:topK]
		}
	}

	results := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		r := map[string]any{"text": h.Text, "source": h.Source, "chunk": h.Chunk, "score": h.Score}
		if h.Meta != nil {
			if kb, ok := h.Meta["knowledge_base"]; ok {
				r["knowledge_base"] = kb
			}
		}
		results = append(results, r)
	}
	data := map[string]any{"knowledge_bases": kbs, "results": results, "count": len(results)}
	if len(failed) > 0 {
		data["failed_knowledge_bases"] = failed
	}
	if eng.cfg.Citations.Enabled {
		data["citations"] = formatCitations(hits, eng.cfg.Citations.Format)
	}
	return tool.Result{Success: true, Data: data, Display: &tool.DisplayHint{Type: "json", Title: "RAG: " + p.Query}}, nil
}

func ingestDirRoot(root, asGiven string) (string, error) {
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return "", fmt.Errorf("directory %q not found", asGiven)
	}
	return root, nil
}

func queryKnowledgeBases(ctx context.Context, search func(context.Context, string, string, int) ([]SearchHit, error), kbs []string, query string, topK int) ([]SearchHit, map[string]string, error) {
	var hits []SearchHit
	failed := map[string]string{}
	for _, kb := range kbs {
		h, err := search(ctx, kb, query, topK)
		if err != nil {
			failed[kb] = err.Error()
			continue
		}
		for i := range h {
			if h[i].Meta == nil {
				h[i].Meta = map[string]any{}
			}
			h[i].Meta["knowledge_base"] = kb
		}
		hits = append(hits, h...)
	}
	if len(kbs) > 0 && len(failed) == len(kbs) {
		return nil, nil, fmt.Errorf("search failed: %s", failed[kbs[0]])
	}
	return hits, failed, nil
}

func (m *Module) reindex(ctx context.Context, _ json.RawMessage) (tool.Result, error) {
	cfg, err := ParseConfig(module.ModuleConfigFrom(ctx))
	if err != nil {
		return fail(err.Error()), nil
	}
	eng, err := m.engineFor(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}
	sink := ragSink{eng: eng}
	owner := module.AppID(ctx)
	cdsn := cursorDSNFor(cfg)
	results := make([]map[string]any, 0, len(cfg.Sources))
	total := 0
	for _, src := range cfg.Sources {
		spec, ok := specFor(src, cfg.AutoIndex)
		if !ok {
			continue
		}
		spec.Owner = owner
		spec.CursorDSN = cdsn
		entry := map[string]any{"source": spec.Name, "type": spec.Type}
		rep, err := m.idx.Sync(ctx, spec, sink)
		if err != nil {
			entry["status"] = err.Error()
		} else {
			entry["added"], entry["updated"], entry["deleted"] = rep.Added, rep.Updated, rep.Deleted
			total += rep.Added + rep.Updated
		}
		results = append(results, entry)
	}
	return ok(map[string]any{"sources": results, "reindexed": total}), nil
}

func (m *Module) indexStats(_ context.Context, _ json.RawMessage) (tool.Result, error) {
	st := m.idx.Stats()
	b, _ := json.Marshal(st)
	var data map[string]any
	_ = json.Unmarshal(b, &data)
	return tool.Result{Success: true, Data: data, Display: &tool.DisplayHint{Type: "json", Title: "Indexation metrics"}}, nil
}

func (m *Module) migrateEmbeddings(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		KnowledgeBase string `json:"knowledge_base"`
		Name          string `json:"name"`
		Target        string `json:"target"`
		Model         string `json:"model"`
	}
	_ = json.Unmarshal(raw, &p)
	kb := kbName(p.KnowledgeBase, p.Name)
	eng, err := m.engineFor(ctx)
	if err != nil {
		return fail(err.Error()), nil
	}
	rep, err := eng.Migrate(ctx, kb, p.Target, p.Model)
	if err != nil {
		return fail(err.Error()), nil
	}
	return ok(map[string]any{
		"source": rep.Source, "target": rep.Target, "model": rep.Model,
		"migrated": rep.Migrated, "dimension": rep.Dim,
	}), nil
}

// resolveAppPath joins relative tool paths with the installing app's bundle
// directory (session AppDir). Absolute paths are left unchanged. Matches how
// config sources resolve ./docs under the app install — without this, relative
// paths fall through to the daemon/worker process CWD.
func enforceRAGPath(ctx context.Context, raw string) (string, error) {
	if pp, ok := workdir.PathPolicyFromContext(ctx); ok {
		return pp.Enforce(raw)
	}
	if appDir := module.AppDir(ctx); appDir != "" && !filepath.IsAbs(strings.TrimSpace(raw)) {
		p := workdir.NewPolicy(workdir.Options{Root: appDir})
		return p.Enforce(raw)
	}
	if safehttp.EgressGuarded() || module.SessionID(ctx) != "" {
		return "", errors.New("workdir policy is required to ingest local files")
	}
	return resolveAppPath(ctx, raw), nil
}

func resolveAppPath(ctx context.Context, path string) string {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || filepath.IsAbs(clean) {
		return clean
	}
	if appDir := module.AppDir(ctx); appDir != "" {
		return filepath.Join(appDir, clean)
	}
	return clean
}

func kbName(candidates ...string) string {
	for _, c := range candidates {
		if s := strings.TrimSpace(c); s != "" {
			return s
		}
	}
	return "default"
}

func hashConfig(cfg map[string]any) string {
	if len(cfg) == 0 {
		return "default"
	}
	b, _ := json.Marshal(cfg)
	h := sha1.Sum(b)
	return hex.EncodeToString(h[:8])
}

func ok(data map[string]any) tool.Result { return tool.Result{Success: true, Data: data} }
func fail(msg string) tool.Result        { return tool.Result{Success: false, Error: msg} }
