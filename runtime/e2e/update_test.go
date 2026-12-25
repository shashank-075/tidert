//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// terminate asks tided to stop, as a platform does when it deploys a new version, and returns once it has.
func (rt *runtime) terminate() time.Duration {
	rt.t.Helper()
	start := time.Now()
	_ = rt.cmd.Process.Signal(syscall.SIGTERM)
	<-rt.exited
	rt.cmd, rt.exited = nil, nil
	return time.Since(start)
}

// An update replaces the runtime while people write: orders are running, and new messages keep coming during the stop.
// A client sends its message again when the runtime says it restarts or does not answer, with no other care. Every
// message the runtime accepted is answered, and each order reaches the shop once.
func TestUpdate_NoAcceptedMessageIsCut(t *testing.T) {
	const n = 60
	rt := startRuntimeWith(t, "server:\n  turn_drain_timeout: 4s\n")
	store := newShop(t, 100*time.Millisecond)
	rt.llm.setRules(rule{When: "place order", Tool: "post", Args: func(last string) map[string]any {
		return map[string]any{"url": store.srv.URL + "/orders?order=" + orderRe.FindStringSubmatch(last)[1]}
	}})
	rt.install("shop", "", `tools:
  modules:
    http:
      config: {allow_private_hosts: true}
  capabilities:
    default_policy: auto
    grant:
      - module: http
        tools: [post]
`)
	key := rt.key("shop")
	ids := make([]string, n)
	user := func(i int) call { return call{key: key, user: fmt.Sprintf("u%d", i)} }
	for i := range ids {
		_, out := rt.post(user(i), "/v1/conversations", map[string]any{"agent": "shop"})
		ids[i] = str(out["id"])
	}

	rt.llm.setDelay(400 * time.Millisecond)
	var mu sync.Mutex
	refused := map[string]int{}
	var senders sync.WaitGroup
	for i := range ids {
		senders.Add(1)
		go func() {
			defer senders.Done()
			time.Sleep(time.Duration(i) * 100 * time.Millisecond)
			for until := time.Now().Add(40 * time.Second); time.Now().Before(until); time.Sleep(200 * time.Millisecond) {
				status := rt.trySend(user(i), ids[i], fmt.Sprintf("place order %d", i))
				if status < 300 && status > 0 {
					return
				}
				mu.Lock()
				refused[strconv.Itoa(status)]++
				mu.Unlock()
			}
		}()
	}
	waitFor(t, "orders to be running", func() bool { return store.total() >= 5 })
	stopped := rt.terminate()
	rt.launch()
	senders.Wait()

	var cut, missing, twice []int
	for i, id := range ids {
		waitFor(t, "the conversation to be idle", func() bool {
			_, now := rt.do(user(i), "GET", "/v1/conversations/"+id, nil)
			return str(now["status"]) == "idle"
		})
		msgs := rt.messages(user(i), id)
		if last := lastContent(msgs); !strings.HasPrefix(last, "Done:") {
			cut = append(cut, i)
		}
		switch store.count(strconv.Itoa(i)) {
		case 0:
			missing = append(missing, i)
		case 1:
		default:
			twice = append(twice, i)
		}
	}
	t.Logf("%d conversations, stopped in %s, refusals while it restarted (0 = no answer): %v", n, stopped.Round(time.Millisecond), refused)
	if len(cut)+len(missing)+len(twice) > 0 {
		t.Errorf("an update must cut no accepted message: without an answer %v, order never placed %v, placed twice %v", cut, missing, twice)
	}
	if refused["503"] == 0 {
		t.Error("a message sent while the runtime stops must be refused with a 503 that says to retry")
	}
}

// trySend sends one message and returns the status, 0 when the runtime does not answer.
func (rt *runtime) trySend(c call, conversation, content string) int {
	b, _ := json.Marshal(map[string]any{"content": content})
	req, _ := http.NewRequest("POST", rt.url+"/v1/conversations/"+conversation+"/messages", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Runtime-User", c.user)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	return resp.StatusCode
}
