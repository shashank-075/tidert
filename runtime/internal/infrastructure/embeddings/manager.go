package embeddings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/backend"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/loader"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/models"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type Mode string

const (
	ModeONNX Mode = "onnx"

	ModeDeterministic Mode = "deterministic"
	ModeAuto          Mode = "auto"
)

type Manager struct {
	baseDir   string
	mode      Mode
	modelFile string
	log       *slog.Logger

	mu      sync.Mutex
	entries map[string]*modelEntry

	rerankMu      sync.Mutex
	rerankEntries map[string]*rerankEntry
}

type rerankEntry struct {
	once sync.Once
	ce   backend.CrossEncoder
	err  error
}

type modelEntry struct {
	mu      sync.Mutex
	be      backend.Backend
	loading chan struct{}
	lastErr error
}

var ErrModelLoading = errors.New("embeddings: the model is still being downloaded, try again in a few minutes")

func NewManager(baseDir string, mode Mode, quantized bool, log *slog.Logger) *Manager {
	if baseDir == "" {
		home, _ := os.UserHomeDir()
		baseDir = filepath.Join(home, ".tide", "models")
	}
	if mode == "" {
		mode = ModeAuto
	}
	if log == nil {
		log = slog.Default()
	}
	mf := "model.onnx"
	if quantized {
		mf = "model_quantized.onnx"
	}
	return &Manager{
		baseDir:       baseDir,
		mode:          mode,
		modelFile:     mf,
		log:           log,
		entries:       make(map[string]*modelEntry),
		rerankEntries: make(map[string]*rerankEntry),
	}
}

func ParseMode(s string) Mode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "deterministic", "fallback", "mock":
		return ModeDeterministic
	case "onnx":
		return ModeONNX
	default:
		return ModeAuto
	}
}

func ResolveModelDir(configuredBaseDir string) string {
	baseDir := configuredBaseDir
	if baseDir == "" {
		home, _ := os.UserHomeDir()
		baseDir = filepath.Join(home, ".tide", "models")
	}
	return filepath.Join(baseDir, DefaultModel)
}

func DefaultModelFiles(quantized bool) []string {
	modelFile := "model.onnx"
	if quantized {
		modelFile = "model_quantized.onnx"
	}
	files := loader.Files(modelFile)
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Name
	}
	return names
}

func (m *Manager) DefaultModel(ctx context.Context) (string, int, error) {
	be, _, err := m.backendFor(ctx, "")
	if err != nil {
		return "", 0, err
	}
	return be.Model(), be.Dimension(), nil
}

func (m *Manager) Embed(ctx context.Context, model, role string, inputs []string, normalize bool) ([][]float32, string, int, error) {
	be, spec, err := m.backendFor(ctx, model)
	if err != nil {
		return nil, "", 0, err
	}
	texts := applyPrefix(spec, role, inputs)
	if role == RoleQuery {
		ctx = backend.ForQuery(ctx)
	}
	vecs, err := be.Embed(ctx, texts, normalize)
	if err != nil {
		return nil, "", 0, err
	}
	return vecs, be.Model(), be.Dimension(), nil
}

func (m *Manager) backendFor(ctx context.Context, model string) (backend.Backend, models.Spec, error) {
	spec, ok := models.Resolve(model)
	if !ok {
		return nil, models.Spec{}, fmt.Errorf("embeddings: unknown model %q", model)
	}
	m.mu.Lock()
	e := m.entries[spec.ID]
	if e == nil {
		e = &modelEntry{}
		m.entries[spec.ID] = e
	}
	m.mu.Unlock()

	e.mu.Lock()
	if e.be != nil {
		be := e.be
		e.mu.Unlock()
		return be, spec, nil
	}
	if e.loading == nil {
		done := make(chan struct{})
		e.loading = done
		go func() {
			defer safego.Recover("embeddings.backendFor")
			be, err := m.load(context.WithoutCancel(ctx), spec)
			e.mu.Lock()
			e.be, e.lastErr, e.loading = be, err, nil
			e.mu.Unlock()
			if err != nil && m.log != nil {
				m.log.Warn("embeddings: model load failed", "model", spec.ID, "err", err.Error())
			}
			close(done)
		}()
	}
	done := e.loading
	e.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, models.Spec{}, ErrModelLoading
	}
	e.mu.Lock()
	be, err := e.be, e.lastErr
	e.mu.Unlock()
	if be == nil {
		if err == nil {
			err = ErrModelLoading
		}
		return nil, models.Spec{}, err
	}
	return be, spec, nil
}

func (m *Manager) load(ctx context.Context, spec models.Spec) (backend.Backend, error) {
	if m.mode == ModeDeterministic {
		m.log.Info("embeddings: deterministic backend", "model", spec.ID, "dim", spec.Dim)
		return backend.NewDeterministicFor(spec), nil
	}

	modelDir := filepath.Join(m.baseDir, spec.ID)
	modelFile := m.modelFile
	if spec.File != "" {
		modelFile = spec.File
	}
	files := []loader.File{
		{Name: modelFile, URL: spec.ModelURL(modelFile), SHA: spec.SHA256[modelFile]},
		{Name: "tokenizer.json", URL: spec.TokenizerURL(), SHA: spec.SHA256["tokenizer.json"]},
	}

	if modelFile == "model.onnx" {
		for _, extra := range spec.ExtraFiles {
			files = append(files, loader.File{Name: extra, URL: spec.ExtraURL(extra), SHA: spec.SHA256[extra]})
		}
	}
	// A pinned model never falls back to deterministic vectors: they look like embeddings but carry no meaning, and
	// a search ranked by them is silently wrong. Its caller gets the error and uses its own fallback.
	fallback := m.mode == ModeAuto && !spec.Pinned()
	if err := loader.Ensure(ctx, modelDir, files, m.log); err != nil {
		if fallback {
			m.log.Warn("embeddings: model fetch failed, using deterministic fallback", "model", spec.ID, "err", err.Error())
			return backend.NewDeterministicFor(spec), nil
		}
		return nil, fmt.Errorf("embeddings: fetch %s: %w", spec.ID, err)
	}

	be, err := backend.NewONNXFromSpec(modelDir, modelFile, spec)
	if err != nil {
		if fallback {
			m.log.Warn("embeddings: ONNX load failed, using deterministic fallback", "model", spec.ID, "err", err.Error())
			return backend.NewDeterministicFor(spec), nil
		}
		return nil, fmt.Errorf("embeddings: load %s: %w", spec.ID, err)
	}
	// Reading the tokenizer leaves several times its size as garbage: give it back now, the worker then sits idle.
	debug.FreeOSMemory()
	m.log.Info("embeddings: model loaded", "model", be.Model(), "dim", be.Dimension(), "pooling", spec.Pooling)
	return be, nil
}

func (m *Manager) Rerank(ctx context.Context, model, query string, docs []string) ([]float32, string, error) {
	ce, err := m.crossEncoderFor(ctx, model)
	if err != nil {
		return nil, "", err
	}
	scores, err := ce.Rerank(ctx, query, docs)
	if err != nil {
		return nil, "", err
	}
	return scores, ce.Model(), nil
}

func (m *Manager) crossEncoderFor(ctx context.Context, model string) (backend.CrossEncoder, error) {
	spec, ok := models.ResolveReranker(model)
	if !ok {
		return nil, fmt.Errorf("embeddings: unknown reranker %q", model)
	}
	m.rerankMu.Lock()
	e := m.rerankEntries[spec.ID]
	if e == nil {
		e = &rerankEntry{}
		m.rerankEntries[spec.ID] = e
	}
	m.rerankMu.Unlock()

	e.once.Do(func() { e.ce, e.err = m.loadReranker(ctx, spec) })
	return e.ce, e.err
}

func (m *Manager) loadReranker(ctx context.Context, spec models.Spec) (backend.CrossEncoder, error) {
	if m.mode == ModeDeterministic {
		return backend.NewDeterministicCrossEncoder(spec), nil
	}
	const modelFile = "model_quantized.onnx"
	dir := filepath.Join(m.baseDir, spec.ID)
	files := []loader.File{
		{Name: modelFile, URL: spec.ModelURL(modelFile)},
		{Name: "tokenizer.json", URL: spec.TokenizerURL()},
	}
	if err := loader.Ensure(ctx, dir, files, m.log); err != nil {
		if m.mode == ModeAuto {
			m.log.Warn("embeddings: reranker fetch failed, no-op rerank", "model", spec.ID, "err", err.Error())
			return backend.NewDeterministicCrossEncoder(spec), nil
		}
		return nil, fmt.Errorf("embeddings: fetch reranker %s: %w", spec.ID, err)
	}
	ce, err := backend.NewONNXCrossEncoder(dir, modelFile, spec)
	if err != nil {
		if m.mode == ModeAuto {
			m.log.Warn("embeddings: reranker load failed, no-op rerank", "model", spec.ID, "err", err.Error())
			return backend.NewDeterministicCrossEncoder(spec), nil
		}
		return nil, fmt.Errorf("embeddings: load reranker %s: %w", spec.ID, err)
	}
	m.log.Info("embeddings: reranker loaded", "model", ce.Model())
	return ce, nil
}

func (m *Manager) Close() error {
	m.mu.Lock()
	for _, e := range m.entries {
		if e.be != nil {
			_ = e.be.Close()
		}
	}
	m.mu.Unlock()
	m.rerankMu.Lock()
	for _, e := range m.rerankEntries {
		if e.ce != nil {
			_ = e.ce.Close()
		}
	}
	m.rerankMu.Unlock()
	return nil
}

func applyPrefix(spec models.Spec, role string, inputs []string) []string {
	var prefix string
	switch role {
	case RoleQuery:
		prefix = spec.QueryPrefix
	case RoleDocument:
		prefix = spec.DocPrefix
	}
	if prefix == "" {
		return inputs
	}
	out := make([]string, len(inputs))
	for i, s := range inputs {
		out[i] = prefix + s
	}
	return out
}

// ToolSearchModel is the model tool search embeds with unless the daemon config names another.
const ToolSearchModel = models.ToolSearch
