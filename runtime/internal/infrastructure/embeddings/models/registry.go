package models

import (
	"os"
	"strings"
)

type Pooling string

const (
	PoolingMean Pooling = "mean"

	PoolingCLS Pooling = "cls"
)

type Tokenizer string

const (
	Unigram Tokenizer = "unigram"

	WordPiece Tokenizer = "wordpiece"
)

type Spec struct {
	ID string

	Dim int

	Pooling Pooling

	Tokenizer Tokenizer

	QueryPrefix string
	DocPrefix   string

	Repo string

	ModelSubpath string

	TokenizerSubpath string

	ExtraFiles []string

	// Revision pins the repository commit every file is downloaded from; empty follows the main branch.
	Revision string

	// File is the model file this spec always uses, whatever the worker's quantized setting.
	File string

	// SHA256 holds the expected checksum of each file by name. A model with checksums is never replaced by the
	// deterministic fallback: a file that is missing, altered or not loadable is an error the caller sees.
	SHA256 map[string]string

	// Threads is how many threads a run uses at most; zero suits batches of documents.
	Threads int
}

const Default = "paraphrase-multilingual-MiniLM-L12-v2"

// ToolSearch is the model tool search embeds with. On 162 real agent searches over a 327-tool catalogue it put the
// right tool first 58.6% of the time and in the first four 79.0%, against 43.2% and 68.5% for Default, at 9 ms a
// query on two CPU threads. It is MIT licensed and downloads without accepting terms.
const ToolSearch = "multilingual-e5-base"

var catalogue = map[string]Spec{
	"multilingual-e5-base": {
		ID:          "multilingual-e5-base",
		Dim:         768,
		Pooling:     PoolingMean,
		Tokenizer:   Unigram,
		QueryPrefix: "query: ",
		DocPrefix:   "passage: ",
		Repo:        "Xenova/multilingual-e5-base",
		Revision:    "1ec9243030a27d1a115d5c340572074c125b58b2",
		File:        "model_quantized.onnx",
		SHA256: map[string]string{
			"model_quantized.onnx": "df7a9a29309e3ad491e1783adf8baee710262cc06079c7cbab63c630277fac94",
			"tokenizer.json":       "62c24cdc13d4c9952d63718d6c9fa4c287974249e16b7ade6d5a85e7bbb75626",
		},
		Threads: 4, // a search is one short text: more threads do not answer it sooner
	},
	"paraphrase-multilingual-MiniLM-L12-v2": {
		ID:        "paraphrase-multilingual-MiniLM-L12-v2",
		Dim:       384,
		Pooling:   PoolingMean,
		Tokenizer: Unigram,
		Repo:      "sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2",
	},
	"bge-m3": {
		ID:         "bge-m3",
		Dim:        1024,
		Pooling:    PoolingCLS,
		Tokenizer:  Unigram,
		Repo:       "Xenova/bge-m3",
		ExtraFiles: []string{"model.onnx_data"},
	},
	"paraphrase-multilingual-mpnet-base-v2": {
		ID:        "paraphrase-multilingual-mpnet-base-v2",
		Dim:       768,
		Pooling:   PoolingMean,
		Tokenizer: Unigram,
		Repo:      "Xenova/paraphrase-multilingual-mpnet-base-v2",
	},
	"bge-small-en-v1.5": {
		ID:        "bge-small-en-v1.5",
		Dim:       384,
		Pooling:   PoolingCLS,
		Tokenizer: WordPiece,
		Repo:      "Xenova/bge-small-en-v1.5",
	},
	"nomic-embed-text-v1.5": {
		ID:          "nomic-embed-text-v1.5",
		Dim:         768,
		Pooling:     PoolingMean,
		Tokenizer:   WordPiece,
		QueryPrefix: "search_query: ",
		DocPrefix:   "search_document: ",
		Repo:        "nomic-ai/nomic-embed-text-v1.5",
	},
	"jina-embeddings-v2-base-code": {
		ID:        "jina-embeddings-v2-base-code",
		Dim:       768,
		Pooling:   PoolingMean,
		Tokenizer: WordPiece,
		Repo:      "Xenova/jina-embeddings-v2-base-code",
	},
}

var rerankers = map[string]Spec{
	"bge-reranker-base": {
		ID:        "bge-reranker-base",
		Pooling:   PoolingCLS,
		Tokenizer: Unigram,
		Repo:      "Xenova/bge-reranker-base",
	},
}

var rerankerShortcuts = map[string]string{
	"bge-reranker":      "bge-reranker-base",
	"bge-reranker-base": "bge-reranker-base",
}

const DefaultReranker = "bge-reranker-base"

func ResolveReranker(id string) (Spec, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		id = DefaultReranker
	}
	if canon, ok := rerankerShortcuts[strings.ToLower(id)]; ok {
		id = canon
	}
	s, ok := rerankers[id]
	return s, ok
}

var shortcuts = map[string]string{
	"e5-base":    "multilingual-e5-base",
	"minilm-l12": "paraphrase-multilingual-MiniLM-L12-v2",
	"minilm":     "paraphrase-multilingual-MiniLM-L12-v2",
	"bge-m3":     "bge-m3",
	"mpnet":      "paraphrase-multilingual-mpnet-base-v2",
	"bge-small":  "bge-small-en-v1.5",
	"nomic-v1.5": "nomic-embed-text-v1.5",
	"nomic":      "nomic-embed-text-v1.5",
	"jina-code":  "jina-embeddings-v2-base-code",
	"code":       "jina-embeddings-v2-base-code",
}

func Resolve(id string) (Spec, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		s := catalogue[Default]
		return s, true
	}
	if canon, ok := shortcuts[strings.ToLower(id)]; ok {
		id = canon
	}
	s, ok := catalogue[id]
	return s, ok
}

func (s Spec) modelSubpath(modelFile string) string {
	if s.ModelSubpath != "" {
		return s.ModelSubpath
	}
	return "onnx/" + modelFile
}

func (s Spec) tokenizerSubpath() string {
	if s.TokenizerSubpath != "" {
		return s.TokenizerSubpath
	}
	return "tokenizer.json"
}

// URL is where a file of the model is downloaded from: the pinned revision when there is one, from HF_ENDPOINT
// when it is set (a company mirror, as the Hugging Face tools read it), else from huggingface.co.
func (s Spec) URL(subpath string) string {
	rev := s.Revision
	if rev == "" {
		rev = "main"
	}
	return endpoint() + "/" + s.Repo + "/resolve/" + rev + "/" + subpath
}

func endpoint() string {
	if e := strings.TrimRight(strings.TrimSpace(os.Getenv("HF_ENDPOINT")), "/"); e != "" {
		return e
	}
	return "https://huggingface.co"
}

// Pinned reports whether the model's files are checked against known checksums.
func (s Spec) Pinned() bool { return len(s.SHA256) > 0 }

func (s Spec) ModelURL(modelFile string) string { return s.URL(s.modelSubpath(modelFile)) }

func (s Spec) TokenizerURL() string { return s.URL(s.tokenizerSubpath()) }

func (s Spec) ExtraURL(name string) string {
	dir := s.modelSubpath("model.onnx")
	if i := strings.LastIndex(dir, "/"); i >= 0 {
		dir = dir[:i+1]
	} else {
		dir = ""
	}
	return s.URL(dir + name)
}
