package embeddings

import (
	"context"
	"hash/fnv"
	"strings"
)

type MockClient struct{}

func (MockClient) Embed(_ context.Context, texts []string) ([]Vector, error) {
	out := make([]Vector, len(texts))
	for i, t := range texts {
		out[i] = mockEmbed(t)
	}
	return out, nil
}

// mockEmbed gives each word its own pseudo-random direction, so two texts are as close as the words they share:
// different words give nearly orthogonal vectors, a shared word pulls two texts together.
func mockEmbed(text string) Vector {
	tokens := strings.Fields(strings.ToLower(text))
	v := make(Vector, EmbeddingDim)
	for _, tok := range tokens {
		h := fnv.New64a()
		_, _ = h.Write([]byte(tok))
		state := h.Sum64()
		for i := 0; i < EmbeddingDim; i++ {
			state += 0x9e3779b97f4a7c15
			z := state
			z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
			z = (z ^ (z >> 27)) * 0x94d049bb133111eb
			z ^= z >> 31
			v[i] += float32(float64(z>>11)/float64(1<<53)*2 - 1)
		}
	}
	return Normalize(v)
}
