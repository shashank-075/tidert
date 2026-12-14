package rag

import (
	"context"

	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

// NewScopedEngine builds a RAG engine for a workspace-scoped KB, used by the KB
// control plane (daemon-side ingestion). The backend comes from cfg; the namespace is the workspace scope, so the
// collection is shared across the workspace and isolated from other tenants.
// Heavy embedding still runs in the embeddings worker via emb.
func NewScopedEngine(cfg Config, emb pkgmodule.Embedder, ownerScope string) (*Engine, error) {
	be, err := newBackend(cfg)
	if err != nil {
		return nil, err
	}
	be = newPrefixedBackend(be, ResolveScopeNS(ownerScope))
	return NewEngine(cfg, be, emb, nil), nil
}

// Ingestor is the KB control plane's entry point for ingest, query and delete,
// scoped to a workspace.
type Ingestor struct {
	eng *Engine
}

func NewScopedIngestor(cfg Config, emb pkgmodule.Embedder, ownerScope string) (*Ingestor, error) {
	eng, err := NewScopedEngine(cfg, emb, ownerScope)
	if err != nil {
		return nil, err
	}
	return &Ingestor{eng: eng}, nil
}

// Ingest chunks text and stores it under kb, source = the document id (so chunk
// ids are deterministic for precise deletes). Returns the chunk count.
func (ing *Ingestor) Ingest(ctx context.Context, kb, source, text string) (int, error) {
	return ing.eng.Ingest(ctx, kb, text, source)
}

// IngestAs is Ingest with a separate id key and citation label: chunk ids are
// derived from idKey (so two documents that share a page URL never collide),
// while the stored citation shows label (the clean URL). Delete with DeleteDoc
// using the SAME idKey.
func (ing *Ingestor) IngestAs(ctx context.Context, kb, idKey, label, text string) (int, error) {
	return ing.eng.IngestLabeled(ctx, kb, text, idKey, label)
}

func (ing *Ingestor) Query(ctx context.Context, kb, query string, topK int) ([]SearchHit, error) {
	return ing.eng.Query(ctx, kb, query, topK)
}

// DeleteDoc removes a document's chunks by their deterministic ids.
func (ing *Ingestor) DeleteDoc(ctx context.Context, kb, idKey string, chunks int) error {
	return ing.eng.DeleteChunks(ctx, kb, idKey, chunks)
}

// ChunkIDs returns the deterministic vector ids for a document's chunks in a KB,
// so the control plane can delete a whole document precisely (no metadata scan).
// Must match ingest, which derives each chunk id from the id key.
func ChunkIDs(kb, source string, chunks int) []string {
	ids := make([]string, chunks)
	for i := 0; i < chunks; i++ {
		ids[i] = docID(kb, source, i)
	}
	return ids
}

func (e *Engine) DeleteChunks(ctx context.Context, kb, idKey string, chunks int) error {
	ids := ChunkIDs(kb, idKey, chunks)
	err := e.backend.DeleteByIDs(ctx, kb, ids)
	e.indexFor(kb).remove(ids...)
	e.invalidate(kb)
	return err
}
