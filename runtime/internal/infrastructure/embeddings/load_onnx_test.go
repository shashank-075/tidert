//go:build onnx

package embeddings

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSearchUnderLoad measures searches against the real model while other applications index their tools:
// TIDE_EMBED_MODELS_DIR holds the model. Each search gives up after 2 s, as tool search does, and ranks by keywords.
func TestSearchUnderLoad(t *testing.T) {
	dir := os.Getenv("TIDE_EMBED_MODELS_DIR")
	if dir == "" || os.Getenv("TIDE_EMBED_LOAD") == "" {
		t.Skip("TIDE_EMBED_MODELS_DIR and TIDE_EMBED_LOAD not set")
	}
	m := NewManager(dir, ModeONNX, false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.Close()
	if _, _, _, err := m.Embed(context.Background(), ToolSearchModel, RoleQuery, []string{"warm up"}, true); err != nil {
		t.Fatal(err)
	}
	doc := strings.Repeat("Use when the user wants to change an invoice that was already sent to a client. ", 5)
	for _, indexing := range []int{0, 16} {
		for _, callers := range []int{1, 16, 64, 256, 1024} {
			stop, cancel := context.WithCancel(context.Background())
			var docs, done, late atomic.Int64
			var bg, wg sync.WaitGroup
			for range indexing {
				bg.Add(1)
				go func() {
					defer bg.Done()
					for stop.Err() == nil {
						if _, _, _, err := m.Embed(stop, ToolSearchModel, RoleDocument, []string{doc}, true); err == nil {
							docs.Add(1)
						}
					}
				}()
			}
			var mu sync.Mutex
			var ms []float64
			const run = 5 * time.Second
			begin := time.Now()
			for c := range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := 0; time.Since(begin) < run; i++ {
						ctx, end := context.WithTimeout(context.Background(), 2*time.Second)
						s := time.Now()
						_, _, _, err := m.Embed(ctx, ToolSearchModel, RoleQuery, []string{fmt.Sprintf("send contract %d to client %d", i, c)}, true)
						answered := float64(time.Since(s).Microseconds()) / 1000
						if err != nil || ctx.Err() != nil {
							late.Add(1)
						} else {
							done.Add(1)
						}
						end()
						if err != nil {
							time.Sleep(time.Second) // the agent has its keyword results and goes on with its turn
						}
						mu.Lock()
						ms = append(ms, answered)
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
			took := time.Since(begin).Seconds()
			cancel()
			bg.Wait()
			slices.Sort(ms)
			fmt.Printf("LOAD indexing=%-2d searches at once=%-3d | %5.0f/s p50 %5.0f ms p95 %5.0f ms max %5.0f ms | to keywords %d | documents %.0f/s\n",
				indexing, callers, float64(done.Load())/took, ms[len(ms)/2], ms[len(ms)*95/100], ms[len(ms)-1], late.Load(), float64(docs.Load())/took)
		}
	}
}
