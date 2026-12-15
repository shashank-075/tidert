//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A shop counts the orders it receives, by number, and answers each a moment later.
type shop struct {
	srv   *httptest.Server
	mu    sync.Mutex
	taken map[string]int
}

func newShop(t *testing.T, answerAfter time.Duration) *shop {
	s := &shop{taken: map[string]int{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := r.URL.Query().Get("order")
		s.mu.Lock()
		s.taken[n]++
		s.mu.Unlock()
		time.Sleep(answerAfter)
		writeJSONBody(w, map[string]any{"order": n, "state": "accepted"})
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *shop) count(order string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taken[order]
}

func (s *shop) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.taken {
		n += c
	}
	return n
}

// post sends a message and reports whether the runtime accepted it; a runtime that dies answers nothing.
func (rt *runtime) post(c call, path string, body map[string]any) (bool, map[string]any) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", rt.url+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Runtime-User", c.user)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, nil
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return err == nil && resp.StatusCode < 300, out
}

var orderRe = regexp.MustCompile(`place order (\d+)`)

// The runtime is killed while many conversations place an order with a real HTTP call. Afterwards no accepted message is
// lost, every conversation answers, no order is placed twice, and for an order that reached the shop but whose result
// was not recorded the model is told the outcome is unknown, never that nothing happened.
func TestCrash_ManyConversationsCutAtOnce(t *testing.T) {
	n := 100
	if v, err := strconv.Atoi(os.Getenv("TIDE_E2E_CRASH_CONVERSATIONS")); err == nil && v > 0 {
		n = v
	}
	rt := startRuntime(t)
	store := newShop(t, 150*time.Millisecond)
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
	type conv struct {
		id       string
		c        call
		accepted bool
	}
	convs := make([]*conv, n)
	each := func(do func(i int, cv *conv)) {
		var wg sync.WaitGroup
		slots := make(chan struct{}, 20)
		for i := range convs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				do(i, convs[i])
			}()
		}
		wg.Wait()
	}
	each(func(i int, _ *conv) {
		c := call{key: key, user: fmt.Sprintf("u%d", i)}
		_, out := rt.post(c, "/v1/conversations", map[string]any{"agent": "shop", "message": fmt.Sprintf("hello %d", i), "wait": 30})
		convs[i] = &conv{id: str(out["id"]), c: c}
	})

	rt.llm.setDelay(100 * time.Millisecond)
	var sending sync.WaitGroup
	for i, cv := range convs {
		sending.Add(1)
		go func() {
			defer sending.Done()
			time.Sleep(time.Duration(i) * 600 * time.Millisecond / time.Duration(n))
			cv.accepted, _ = rt.post(cv.c, "/v1/conversations/"+cv.id+"/messages", map[string]any{"content": fmt.Sprintf("place order %d", i)})
		}()
	}
	waitFor(t, "half the orders to reach the shop", func() bool { return store.total() >= n/2 })
	rt.crash()
	sending.Wait()
	atCrash := store.total()
	rt.llm.setDelay(0)
	relaunch := time.Now()
	rt.launch()
	back := time.Since(relaunch)

	var mu sync.Mutex
	tally := map[string]int{}
	var unknown []int
	add := func(k string) { mu.Lock(); tally[k]++; mu.Unlock() }
	each(func(i int, cv *conv) {
		_, now := rt.do(cv.c, "GET", "/v1/conversations/"+cv.id, nil)
		add("status " + str(now["status"]))
		if cv.accepted {
			add("accepted")
			kept := false
			for _, m := range rt.messages(cv.c, cv.id) {
				kept = kept || str(m["content"]) == fmt.Sprintf("place order %d", i)
			}
			if !kept {
				add("ACCEPTED BUT LOST")
			}
		}
		results := 0
		for _, e := range readEvents(t, rt, cv.c, cv.id, 0) {
			if e.kind == "tool.result" {
				results++
			}
		}
		if store.count(strconv.Itoa(i)) > 0 && results == 0 {
			add("order taken, no result in the conversation")
			mu.Lock()
			unknown = append(unknown, i)
			mu.Unlock()
		}
	})
	each(func(i int, cv *conv) {
		ok, out := rt.post(cv.c, "/v1/conversations/"+cv.id+"/messages", map[string]any{"content": fmt.Sprintf("follow-up %d", i), "wait": 30})
		if r := asList(out["replies"]); ok && len(r) > 0 && strings.Contains(str(r[len(r)-1]["content"]), fmt.Sprintf("follow-up %d", i)) {
			add("answers after the crash")
		}
	})
	for i := range convs {
		if store.count(strconv.Itoa(i)) > 1 {
			add("ORDER PLACED TWICE")
		}
	}
	t.Logf("conversations %d, orders at the shop when the runtime died %d, after %d, back in %s", n, atCrash, store.total(), back)
	for k, v := range tally {
		t.Logf("  %-45s %d", k, v)
	}
	if tally["status idle"] != n || tally["answers after the crash"] != n {
		t.Errorf("every conversation is free and answers after the crash: %v", tally)
	}
	if tally["ACCEPTED BUT LOST"] > 0 || tally["ORDER PLACED TWICE"] > 0 {
		t.Errorf("no accepted message is lost and no order is placed twice: %v", tally)
	}
	if len(unknown) == 0 {
		t.Fatal("no order was cut between the shop and its result: the check below would prove nothing")
	}
	for _, i := range unknown {
		said := rt.llm.inputWith(fmt.Sprintf("follow-up %d\n", i))
		if !strings.Contains(said, "may or may not have taken effect") || strings.Contains(said, "nothing was applied") {
			t.Errorf("order %d reached the shop: the model must learn that its outcome is unknown, it reads:\n%s", i, said[max(0, len(said)-700):])
			break
		}
	}
}
