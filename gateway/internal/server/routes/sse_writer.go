package routes

import (
	"io"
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

func init() {
	_ = encoder.Pretouch(reflect.TypeOf(liteLLMStreamChunk{}))
}

func writeSSEEvent(w io.Writer, payload any) error {
	bp := sseBytePool.Get().(*[]byte)
	b := append((*bp)[:0], "data: "...)
	if err := encoder.EncodeInto(&b, payload, encoder.ValidateString); err != nil {
		*bp = b[:0]
		sseBytePool.Put(bp)
		return err
	}
	b = append(b, '\n', '\n')
	_, err := w.Write(b)
	if cap(b) <= sseMaxPooledCap {
		*bp = b[:0]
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
	b := append((*bp)[:0], "data: "...)
	b = append(b, body...)
	b = append(b, '\n', '\n')
	_, err := w.Write(b)
	if cap(b) <= sseMaxPooledCap {
		*bp = b[:0]
		sseBytePool.Put(bp)
	}
	return err
}
