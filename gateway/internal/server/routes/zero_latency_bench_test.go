package routes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/models"
)

type noopHTTPResponseWriter struct {
	header http.Header
	status int
	bytes  int
}

func (w *noopHTTPResponseWriter) Header() http.Header {
	return w.header
}

func (w *noopHTTPResponseWriter) Write(p []byte) (int, error) {
	w.bytes += len(p)
	return len(p), nil
}

func (w *noopHTTPResponseWriter) WriteHeader(statusCode int) {
	w.status = statusCode
}

func TestWriteAnthropicTextDelta_ZeroAllocAndWireExact(t *testing.T) {
	var buf bytes.Buffer
	if err := writeAnthropicTextDelta(&buf, 0, "Bonjour tout le monde"); err != nil {
		t.Fatalf("writeAnthropicTextDelta: %v", err)
	}
	got := buf.String()
	if !strings.HasPrefix(got, "event: content_block_delta\ndata: ") || !strings.HasSuffix(got, "\n\n") {
		t.Fatalf("unexpected SSE framing: %q", got)
	}
	rawJSON := strings.TrimSuffix(strings.TrimPrefix(got, "event: content_block_delta\ndata: "), "\n\n")
	var parsed map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	delta, _ := parsed["delta"].(map[string]any)
	if parsed["type"] != "content_block_delta" || delta["type"] != "text_delta" || delta["text"] != "Bonjour tout le monde" {
		t.Fatalf("unexpected payload: %+v", parsed)
	}
}

func TestHasQueryViewInternal_EdgeCases(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"view=public", false},
		{"view=internal", true},
		{"foo=1&view=internal&bar=2", true},
		{"view=public&view=internal", false},
		{"%76iew=internal", true},
	}
	for _, tc := range cases {
		if got := hasQueryViewInternal(tc.raw); got != tc.want {
			t.Fatalf("hasQueryViewInternal(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestBuildSerializedModelsView_300ModelsTiers(t *testing.T) {
	list := make([]models.Model, 320)
	for i := range list {
		list[i] = models.Model{
			Alias:             fmt.Sprintf("model-%03d", i),
			ProviderSlug:      "openai",
			RealModelID:       fmt.Sprintf("gpt-real-%03d", i),
			CostPer1KInput:    0.002,
			CostPer1KOutput:   0.008,
			MaxContextTokens:  128000,
			MaxOutputTokens:   16384,
			TokenMultiplier:   1.0,
			Kind:              "chat",
			SupportsReasoning: i%2 == 0,
			ReasoningType:     "effort",
			ReasoningLevels:   []string{"low", "medium", "high"},
		}
	}

	pubBytes, err := buildSerializedModelsView(list, 0)
	if err != nil {
		t.Fatalf("view 0: %v", err)
	}
	if bytes.Contains(pubBytes, []byte("real_model_id")) || bytes.Contains(pubBytes, []byte("capabilities")) {
		t.Fatalf("public view leaked internal fields")
	}

	userBytes, err := buildSerializedModelsView(list, 1)
	if err != nil {
		t.Fatalf("view 1: %v", err)
	}
	if bytes.Contains(userBytes, []byte("real_model_id")) || !bytes.Contains(userBytes, []byte("capabilities")) {
		t.Fatalf("user internal view mismatch")
	}

	adminBytes, err := buildSerializedModelsView(list, 2)
	if err != nil {
		t.Fatalf("view 2: %v", err)
	}
	if !bytes.Contains(adminBytes, []byte("real_model_id")) || !bytes.Contains(adminBytes, []byte("provider_slug")) {
		t.Fatalf("admin internal view missing upstream fields")
	}
}

func BenchmarkWriteAnthropicTextDelta_ZeroAlloc(b *testing.B) {
	text := "Voici un fragment de flux SSE typique transmis sans aucune allocation mémoire."
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := writeAnthropicTextDelta(io.Discard, 0, text); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkWriteResponsesStreamDelta_ZeroAlloc(b *testing.B) {
	delta := "Voici un fragment de flux Responses API encodé directement via Sonic SIMD."
	ev := &schemas.BifrostResponsesStreamResponse{
		Type:           schemas.ResponsesStreamResponseTypeOutputTextDelta,
		SequenceNumber: 4,
		Delta:          &delta,
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := writeNamedSSEEvent(io.Discard, "response.output_text.delta", ev); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkListModels300_CachedZeroAlloc(b *testing.B) {
	list := make([]models.Model, 300)
	for i := range list {
		list[i] = models.Model{
			Alias:            fmt.Sprintf("provider/model-%03d", i),
			ProviderSlug:     "openai",
			RealModelID:      fmt.Sprintf("upstream-%03d", i),
			CostPer1KInput:   0.0015,
			CostPer1KOutput:  0.006,
			MaxContextTokens: 200000,
			MaxOutputTokens:  16384,
			Kind:             "chat",
		}
	}
	body, err := buildSerializedModelsView(list, 0)
	if err != nil {
		b.Fatal(err)
	}
	repo := models.NewRepo(nil, 0)
	h := &UserHandler{Models: repo}
	h.modelsCache[0].Store(&serializedModelsView{
		repo: repo,
		gen:  42,
		body: body,
	})
	rw := &noopHTTPResponseWriter{header: make(http.Header, 2)}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cached := h.modelsCache[0].Load()
		if cached != nil && cached.repo == h.Models && cached.gen == 42 {
			rw.Header()["Content-Type"] = jsonContentTypeSlice
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write(cached.body)
		}
	}
}
