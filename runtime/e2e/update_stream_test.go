//go:build e2e

package e2e

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Whoever reads a turn live when the runtime is asked to stop reads it to its end: the answer, then turn.ended. And the
// streams do not hold the stop back once the turns are over.
func TestUpdate_AStreamIsReadToTheEndOfItsTurn(t *testing.T) {
	rt := startRuntime(t)
	rt.install("assistant", rt.agent("main", "assistant", ""), "")
	c := call{key: rt.key("assistant"), user: "u1"}
	rt.llm.setDelay(1500 * time.Millisecond)
	const n = 12
	got := make([]string, n)
	var wg, open sync.WaitGroup
	for i := range n {
		wg.Add(1)
		open.Add(1)
		go func() {
			defer wg.Done()
			_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "assistant", "message": "hello", "wait": 0})
			q := "?since=0&until=settled"
			if i%2 == 0 {
				q += "&agents=all"
			}
			req, _ := http.NewRequest("GET", rt.url+"/v1/conversations/"+str(conv["id"])+"/events"+q, nil)
			req.Header.Set("Authorization", "Bearer "+c.key)
			req.Header.Set("Runtime-User", c.user)
			resp, err := http.DefaultClient.Do(req)
			open.Done()
			if err != nil {
				got[i] = err.Error()
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			got[i] = string(b)
			if err != nil {
				got[i] += "\nread: " + err.Error()
			}
		}()
	}
	open.Wait()
	took := rt.terminate()
	wg.Wait()
	cut := 0
	for i, s := range got {
		if !strings.Contains(s, "event: turn.ended") || !strings.Contains(s, "Echo: hello") {
			cut++
			if cut == 1 {
				t.Logf("stream %d:\n%s", i, s)
			}
		}
	}
	t.Logf("%d streams, stopped in %s", n, took.Round(time.Millisecond))
	if cut > 0 {
		t.Errorf("%d of %d streams were cut before the end of their turn", cut, n)
	}
}
