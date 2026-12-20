package routes

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sync"

	"github.com/bytedance/sonic/encoder"
	"github.com/maximhq/bifrost/core/schemas"
)

const sseMaxPooledCap = 64 << 10

var sseBytePool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 512)
		return &b
	},
}

var sseStreamChunkPool = sync.Pool{
	New: func() any {
		return &liteLLMStreamChunk{}
	},
}

var jsonContentTypeSlice = []string{"application/json"}

func init() {
	_ = encoder.Pretouch(reflect.TypeOf(liteLLMStreamChunk{}))
	_ = encoder.Pretouch(reflect.TypeOf(anthropicBlockDeltaEvent{}))
	_ = encoder.Pretouch(reflect.TypeOf(anthropicBlockStopEvent{}))
	_ = encoder.Pretouch(reflect.TypeOf(anthropicMessageStartEvent{}))
	_ = encoder.Pretouch(reflect.TypeOf(anthropicMessageDeltaEvent{}))
	_ = encoder.Pretouch(reflect.TypeOf(anthropicErrorEvent{}))
	_ = encoder.Pretouch(reflect.TypeOf(anthropicTextBlockStartEvent{}))
	_ = encoder.Pretouch(reflect.TypeOf(anthropicThinkingBlockStartEvent{}))
	_ = encoder.Pretouch(reflect.TypeOf(anthropicToolUseBlockStartEvent{}))
	_ = encoder.Pretouch(reflect.TypeOf(openAIEmbeddingsResponse{}))
	_ = encoder.Pretouch(reflect.TypeOf(modelListResponse{}))
}

func writeSSEEvent(w io.Writer, payload any) error {
	bp := sseBytePool.Get().(*[]byte)
	*bp = append((*bp)[:0], "data: "...)
	if err := encoder.EncodeInto(bp, payload, encoder.ValidateString); err != nil {
		*bp = (*bp)[:0]
		sseBytePool.Put(bp)
		return err
	}
	*bp = append(*bp, '\n', '\n')
	_, err := w.Write(*bp)
	if cap(*bp) <= sseMaxPooledCap {
		*bp = (*bp)[:0]
		sseBytePool.Put(bp)
	}
	return err
}

func writeSSEStreamChunk(w io.Writer, chunk *schemas.BifrostStreamChunk, id string) error {
	if chunk == nil || chunk.BifrostChatResponse == nil {
		return writeSSELiteral(w, "{}")
	}
	out := sseStreamChunkPool.Get().(*liteLLMStreamChunk)
	populateLiteLLMStreamChunk(out, chunk, id)
	err := writeSSEEvent(w, out)
	*out = liteLLMStreamChunk{}
	sseStreamChunkPool.Put(out)
	return err
}

func writeSSELiteral(w io.Writer, body string) error {
	bp := sseBytePool.Get().(*[]byte)
	*bp = append((*bp)[:0], "data: "...)
	*bp = append(*bp, body...)
	*bp = append(*bp, '\n', '\n')
	_, err := w.Write(*bp)
	if cap(*bp) <= sseMaxPooledCap {
		*bp = (*bp)[:0]
		sseBytePool.Put(bp)
	}
	return err
}

func writeNamedSSEEvent(w io.Writer, event string, payload any) error {
	bp := sseBytePool.Get().(*[]byte)
	*bp = append((*bp)[:0], "event: "...)
	*bp = append(*bp, event...)
	*bp = append(*bp, "\ndata: "...)
	if err := encoder.EncodeInto(bp, payload, encoder.ValidateString); err != nil {
		*bp = (*bp)[:0]
		sseBytePool.Put(bp)
		return err
	}
	*bp = append(*bp, '\n', '\n')
	_, err := w.Write(*bp)
	if cap(*bp) <= sseMaxPooledCap {
		*bp = (*bp)[:0]
		sseBytePool.Put(bp)
	}
	return err
}

func writeSonicJSON(w http.ResponseWriter, code int, payload any) {
	bp := sseBytePool.Get().(*[]byte)
	*bp = (*bp)[:0]
	if err := encoder.EncodeInto(bp, payload, encoder.ValidateString); err != nil {
		*bp = (*bp)[:0]
		sseBytePool.Put(bp)
		w.Header()["Content-Type"] = jsonContentTypeSlice
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	*bp = append(*bp, '\n')
	w.Header()["Content-Type"] = jsonContentTypeSlice
	w.WriteHeader(code)
	_, _ = w.Write(*bp)
	if cap(*bp) <= sseMaxPooledCap {
		*bp = (*bp)[:0]
		sseBytePool.Put(bp)
	}
}
