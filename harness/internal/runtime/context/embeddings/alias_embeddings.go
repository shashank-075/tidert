package embeddings

import "github.com/tidert/tidert/runtime/pkg/harness/embeddings"

// Moved to github.com/tidert/tidert/runtime/internal/application/embeddings; these names keep the callers compiling unchanged.

const EmbeddingDim = embeddings.EmbeddingDim

type EmbeddingClient = embeddings.EmbeddingClient
type MockClient = embeddings.MockClient
type SemanticHit = embeddings.SemanticHit
type SemanticIndex = embeddings.SemanticIndex
type Vector = embeddings.Vector

var Cosine = embeddings.Cosine
var CosineNormalized = embeddings.CosineNormalized
var NewSemanticIndex = embeddings.NewSemanticIndex
var Normalize = embeddings.Normalize

const ToolSearchModel = embeddings.ToolSearchModel
