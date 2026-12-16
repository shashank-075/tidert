//go:build onnx

package backend

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	ort "github.com/yalue/onnxruntime_go"

	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/backend/tokenizer"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/models"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

var (
	envOnce sync.Once
	envErr  error
)

type ONNXBackend struct {
	pool     *slots[*ort.DynamicAdvancedSession]
	runs     int
	sessions []*ort.DynamicAdvancedSession
	tok      tokenizer.Tokenizer
	inNames  []string
	feedType bool
	outName  string
	dim      int
	pooling  models.Pooling
	name     string
	device   string
}

func NewONNX(modelDir string) (Backend, error) {
	return NewONNXWithFile(modelDir, "model.onnx")
}

func NewONNXWithFile(modelDir, modelFile string) (Backend, error) {
	spec, _ := models.Resolve(models.Default)
	return NewONNXFromSpec(modelDir, modelFile, spec)
}

func NewONNXFromSpec(modelDir, modelFile string, spec models.Spec) (Backend, error) {
	if modelDir == "" {
		return nil, errors.New("onnx: modelDir required")
	}
	if modelFile == "" {
		modelFile = "model.onnx"
	}
	envOnce.Do(func() {
		resolveSharedLibrary()
		envErr = ort.InitializeEnvironment()
	})
	if envErr != nil {
		return nil, fmt.Errorf("onnx: init env: %w", envErr)
	}

	tok, err := tokenizer.Load(filepath.Join(modelDir, "tokenizer.json"))
	if err != nil {
		return nil, fmt.Errorf("onnx: tokenizer: %w", err)
	}

	modelPath := filepath.Join(modelDir, modelFile)
	inInfo, outInfo, err := ort.GetInputOutputInfo(modelPath)
	if err != nil {
		return nil, fmt.Errorf("onnx: inspect %q: %w", modelPath, err)
	}

	feedable := map[string]bool{"input_ids": true, "attention_mask": true, "token_type_ids": true}
	var inNames []string
	feedType := false
	for _, in := range inInfo {
		if feedable[in.Name] {
			inNames = append(inNames, in.Name)
			if in.Name == "token_type_ids" {
				feedType = true
			}
		}
	}
	if len(inNames) == 0 {
		return nil, fmt.Errorf("onnx: model declares no recognised inputs")
	}

	outName, dim := "", 0
	for _, o := range outInfo {
		if o.Name == "last_hidden_state" {
			outName = o.Name
			if n := len(o.Dimensions); n > 0 {
				if d := o.Dimensions[n-1]; d > 0 {
					dim = int(d)
				}
			}
			break
		}
	}
	if outName == "" && len(outInfo) > 0 {
		outName = outInfo[0].Name
	}
	if outName == "" {
		return nil, fmt.Errorf("onnx: model declares no outputs")
	}

	if dim == 0 {
		dim = spec.Dim
	}
	if spec.Dim > 0 && dim != spec.Dim {
		return nil, fmt.Errorf("onnx: model %s graph dim=%d disagrees with spec dim=%d", spec.ID, dim, spec.Dim)
	}

	opts, ep := buildSessionOptions(deviceFromEnv())
	session, err := ort.NewDynamicAdvancedSession(modelPath, inNames, []string{outName}, opts)
	if err != nil && opts != nil {

		fmt.Fprintf(os.Stderr, "worker-embeddings: %s EP unavailable (%v); falling back to CPU\n", ep, err)
		opts.Destroy()
		opts, ep = nil, "cpu"
		session, err = ort.NewDynamicAdvancedSession(modelPath, inNames, []string{outName}, nil)
	}
	if opts != nil {
		opts.Destroy()
	}
	if err != nil {
		return nil, fmt.Errorf("onnx: create session: %w", err)
	}
	fmt.Fprintf(os.Stderr, "worker-embeddings: execution provider = %s\n", ep)

	sessions, err := buildSessionPool(modelPath, inNames, outName, ep, session, spec)
	if err != nil {
		return nil, err
	}
	var pool []*ort.DynamicAdvancedSession
	for range runsPerSession {
		pool = append(pool, sessions...)
	}
	fmt.Fprintf(os.Stderr, "worker-embeddings: %d session(s) in pool\n", len(sessions))

	pooling := spec.Pooling
	if pooling == "" {
		pooling = models.PoolingMean
	}
	name := spec.ID
	if name == "" {
		name = models.Default
	}
	return &ONNXBackend{
		pool:     newSlots(pool),
		runs:     len(pool),
		sessions: sessions,
		tok:      tok,
		inNames:  inNames,
		feedType: feedType,
		outName:  outName,
		dim:      dim,
		pooling:  pooling,
		name:     name,
		device:   ep,
	}, nil
}

func buildSessionPool(modelPath string, inNames []string, outName, ep string, probe *ort.DynamicAdvancedSession, spec models.Spec) ([]*ort.DynamicAdvancedSession, error) {
	n, threads := poolSize(spec, runtime.NumCPU(), os.Getenv("TIDE_EMBED_SESSIONS"))
	if ep != "cpu" || (n <= 1 && threads >= runtime.NumCPU()) {
		return []*ort.DynamicAdvancedSession{probe}, nil
	}
	_ = probe.Destroy()
	sessions := make([]*ort.DynamicAdvancedSession, 0, n)
	for i := 0; i < n; i++ {
		so, err := ort.NewSessionOptions()
		if err == nil {
			_ = so.SetIntraOpNumThreads(threads)
		}
		s, serr := ort.NewDynamicAdvancedSession(modelPath, inNames, []string{outName}, so)
		if so != nil {
			so.Destroy()
		}
		if serr != nil {
			for _, x := range sessions {
				_ = x.Destroy()
			}
			return nil, fmt.Errorf("onnx: create pooled session %d: %w", i, serr)
		}
		sessions = append(sessions, s)
	}
	return sessions, nil
}

func deviceFromEnv() string {
	return strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_EMBED_DEVICE")))
}

func buildSessionOptions(device string) (*ort.SessionOptions, string) {
	if device == "cpu" {
		return nil, "cpu"
	}

	order := gpuOrderFor(device)
	if len(order) == 0 {
		return nil, "cpu"
	}
	o, err := ort.NewSessionOptions()
	if err != nil {
		return nil, "cpu"
	}
	for _, ep := range order {
		if appendProvider(o, ep) == nil {
			return o, ep
		}
	}
	o.Destroy()
	return nil, "cpu"
}

func gpuOrderFor(device string) []string {
	switch device {
	case "cuda", "directml", "dml", "coreml":
		if device == "dml" {
			return []string{"directml"}
		}
		return []string{device}
	case "", "auto", "gpu":
		switch runtime.GOOS {
		case "windows":
			return []string{"directml", "cuda"}
		case "darwin":
			return []string{"coreml"}
		default:
			return []string{"cuda"}
		}
	default:
		return nil
	}
}

func appendProvider(o *ort.SessionOptions, ep string) error {
	switch ep {
	case "directml":
		return o.AppendExecutionProviderDirectML(0)
	case "cuda":
		cu, err := ort.NewCUDAProviderOptions()
		if err != nil {
			return err
		}
		defer cu.Destroy()
		return o.AppendExecutionProviderCUDA(cu)
	case "coreml":
		return o.AppendExecutionProviderCoreMLV2(map[string]string{})
	default:
		return fmt.Errorf("unknown execution provider %q", ep)
	}
}

func (b *ONNXBackend) Model() string  { return b.name }
func (b *ONNXBackend) Dimension() int { return b.dim }

func (b *ONNXBackend) Device() string { return b.device }

func (b *ONNXBackend) Close() error {
	var err error
	for _, s := range b.sessions {
		if s != nil {
			if e := s.Destroy(); e != nil {
				err = e
			}
		}
	}
	b.sessions = nil
	return err
}

func (b *ONNXBackend) Embed(ctx context.Context, inputs []string, l2norm bool) ([][]float32, error) {
	out := make([][]float32, len(inputs))
	const sub = 32
	workers := min(b.runs, (len(inputs)+sub-1)/sub)
	if workers < 1 {
		workers = 1
	}

	type job struct{ start, end int }
	jobs := make(chan job)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	setErr := func(e error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = e
		}
		errMu.Unlock()
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer safego.Recover("backend.Embed")
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					setErr(ctx.Err())
					continue
				}
				vecs, err := b.embedBatch(ctx, inputs[j.start:j.end])
				if err != nil {
					setErr(fmt.Errorf("onnx: batch[%d:%d]: %w", j.start, j.end, err))
					continue
				}
				for k, v := range vecs {
					if l2norm {
						l2Normalize(v)
					}
					out[j.start+k] = v
				}
			}
		}()
	}
	for start := 0; start < len(inputs); start += sub {
		end := start + sub
		if end > len(inputs) {
			end = len(inputs)
		}
		jobs <- job{start, end}
	}
	close(jobs)
	wg.Wait()
	return out, firstErr
}

func (b *ONNXBackend) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	n := len(texts)
	if n == 0 {
		return nil, nil
	}
	encIDs := make([][]int64, n)
	encMask := make([][]int64, n)
	encType := make([][]int64, n)
	maxSeq := 1
	for i, t := range texts {
		ids, mask, types, seq := b.tok.Encode(t)
		encIDs[i], encMask[i], encType[i] = ids, mask, types
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	ids := make([]int64, n*maxSeq)
	mask := make([]int64, n*maxSeq)
	types := make([]int64, n*maxSeq)
	for i := 0; i < n; i++ {
		copy(ids[i*maxSeq:], encIDs[i])
		copy(mask[i*maxSeq:], encMask[i])
		if b.feedType {
			copy(types[i*maxSeq:], encType[i])
		}
	}

	shape := ort.NewShape(int64(n), int64(maxSeq))
	idsT, err := ort.NewTensor(shape, ids)
	if err != nil {
		return nil, err
	}
	defer idsT.Destroy()
	maskT, err := ort.NewTensor(shape, mask)
	if err != nil {
		return nil, err
	}
	defer maskT.Destroy()
	byName := map[string]ort.Value{"input_ids": idsT, "attention_mask": maskT}
	if b.feedType {
		typesT, err := ort.NewTensor(shape, types)
		if err != nil {
			return nil, err
		}
		defer typesT.Destroy()
		byName["token_type_ids"] = typesT
	}
	in := make([]ort.Value, len(b.inNames))
	for i, name := range b.inNames {
		in[i] = byName[name]
	}
	outT, err := ort.NewEmptyTensor[float32](ort.NewShape(int64(n), int64(maxSeq), int64(b.dim)))
	if err != nil {
		return nil, err
	}
	defer outT.Destroy()

	s, err := b.pool.acquire(ctx, isQuery(ctx))
	if err != nil {
		return nil, err
	}
	runErr := s.Run(in, []ort.Value{outT})
	b.pool.release(s)
	if runErr != nil {
		return nil, runErr
	}

	raw := outT.GetData()
	out := make([][]float32, n)
	for bi := 0; bi < n; bi++ {
		vec := make([]float32, b.dim)
		rowBase := bi * maxSeq * b.dim
		if b.pooling == models.PoolingCLS {
			copy(vec, raw[rowBase:rowBase+b.dim])
			out[bi] = vec
			continue
		}
		var denom float32
		for t := 0; t < maxSeq; t++ {
			m := float32(mask[bi*maxSeq+t])
			if m == 0 {
				continue
			}
			denom += m
			base := rowBase + t*b.dim
			for d := 0; d < b.dim; d++ {
				vec[d] += raw[base+d] * m
			}
		}
		if denom > 0 {
			for d := range vec {
				vec[d] /= denom
			}
		}
		out[bi] = vec
	}
	return out, nil
}

type ONNXCrossEncoder struct {
	mu       sync.Mutex
	session  *ort.DynamicAdvancedSession
	tok      tokenizer.Tokenizer
	inNames  []string
	feedType bool
	outName  string
	outDim   int
	name     string
	device   string
}

func NewONNXCrossEncoder(modelDir, modelFile string, spec models.Spec) (CrossEncoder, error) {
	if modelDir == "" {
		return nil, errors.New("onnx: modelDir required")
	}
	if modelFile == "" {
		modelFile = "model.onnx"
	}
	envOnce.Do(func() {
		resolveSharedLibrary()
		envErr = ort.InitializeEnvironment()
	})
	if envErr != nil {
		return nil, fmt.Errorf("onnx: init env: %w", envErr)
	}
	tok, err := tokenizer.Load(filepath.Join(modelDir, "tokenizer.json"))
	if err != nil {
		return nil, fmt.Errorf("onnx: tokenizer: %w", err)
	}
	modelPath := filepath.Join(modelDir, modelFile)
	inInfo, outInfo, err := ort.GetInputOutputInfo(modelPath)
	if err != nil {
		return nil, fmt.Errorf("onnx: inspect %q: %w", modelPath, err)
	}
	feedable := map[string]bool{"input_ids": true, "attention_mask": true, "token_type_ids": true}
	var inNames []string
	feedType := false
	for _, in := range inInfo {
		if feedable[in.Name] {
			inNames = append(inNames, in.Name)
			if in.Name == "token_type_ids" {
				feedType = true
			}
		}
	}
	if len(inNames) == 0 {
		return nil, fmt.Errorf("onnx: reranker declares no recognised inputs")
	}
	outName, outDim := "", 1
	for _, o := range outInfo {
		if o.Name == "logits" {
			outName = o.Name
			if n := len(o.Dimensions); n > 0 && o.Dimensions[n-1] > 0 {
				outDim = int(o.Dimensions[n-1])
			}
			break
		}
	}
	if outName == "" && len(outInfo) > 0 {
		outName = outInfo[0].Name
	}
	if outName == "" {
		return nil, fmt.Errorf("onnx: reranker declares no outputs")
	}
	opts, ep := buildSessionOptions(deviceFromEnv())
	session, err := ort.NewDynamicAdvancedSession(modelPath, inNames, []string{outName}, opts)
	if err != nil && opts != nil {
		fmt.Fprintf(os.Stderr, "worker-embeddings: reranker %s EP unavailable (%v); CPU\n", ep, err)
		opts.Destroy()
		opts, ep = nil, "cpu"
		session, err = ort.NewDynamicAdvancedSession(modelPath, inNames, []string{outName}, nil)
	}
	if opts != nil {
		opts.Destroy()
	}
	if err != nil {
		return nil, fmt.Errorf("onnx: create reranker session: %w", err)
	}
	name := spec.ID
	if name == "" {
		name = "cross-encoder"
	}
	return &ONNXCrossEncoder{
		session: session, tok: tok, inNames: inNames, feedType: feedType,
		outName: outName, outDim: outDim, name: name, device: ep,
	}, nil
}

func (c *ONNXCrossEncoder) Model() string { return c.name }

func (c *ONNXCrossEncoder) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != nil {
		err := c.session.Destroy()
		c.session = nil
		return err
	}
	return nil
}

func (c *ONNXCrossEncoder) Rerank(ctx context.Context, query string, docs []string) ([]float32, error) {
	out := make([]float32, len(docs))
	for i, d := range docs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s, err := c.scoreOne(query, d)
		if err != nil {
			return nil, fmt.Errorf("onnx: rerank doc[%d]: %w", i, err)
		}
		out[i] = s
	}
	return out, nil
}

func (c *ONNXCrossEncoder) scoreOne(query, doc string) (float32, error) {
	ids, mask, types, seq := c.tok.EncodePair(query, doc)
	shape := ort.NewShape(1, int64(seq))
	idsT, err := ort.NewTensor(shape, ids)
	if err != nil {
		return 0, err
	}
	defer idsT.Destroy()
	maskT, err := ort.NewTensor(shape, mask)
	if err != nil {
		return 0, err
	}
	defer maskT.Destroy()
	byName := map[string]ort.Value{"input_ids": idsT, "attention_mask": maskT}
	if c.feedType {
		typesT, err := ort.NewTensor(shape, types)
		if err != nil {
			return 0, err
		}
		defer typesT.Destroy()
		byName["token_type_ids"] = typesT
	}
	inputs := make([]ort.Value, len(c.inNames))
	for i, n := range c.inNames {
		inputs[i] = byName[n]
	}
	outT, err := ort.NewEmptyTensor[float32](ort.NewShape(1, int64(c.outDim)))
	if err != nil {
		return 0, err
	}
	defer outT.Destroy()

	c.mu.Lock()
	runErr := c.session.Run(inputs, []ort.Value{outT})
	c.mu.Unlock()
	if runErr != nil {
		return 0, runErr
	}
	return outT.GetData()[0], nil
}

func l2Normalize(v []float32) {
	var sumSq float64
	for _, x := range v {
		sumSq += float64(x) * float64(x)
	}
	if sumSq == 0 {
		return
	}
	norm := float32(math.Sqrt(sumSq))
	for i := range v {
		v[i] /= norm
	}
}

func resolveSharedLibrary() {
	if p := os.Getenv("ONNXRUNTIME_LIB"); p != "" {
		ort.SetSharedLibraryPath(p)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Dir(exe)
	for _, name := range sharedLibraryNames() {
		cand := filepath.Join(dir, name)
		if _, err := os.Stat(cand); err == nil {
			ort.SetSharedLibraryPath(cand)
			return
		}
	}
}

func sharedLibraryNames() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"onnxruntime.dll"}
	case "darwin":
		return []string{"libonnxruntime.dylib"}
	default:
		return []string{"libonnxruntime.so"}
	}
}
