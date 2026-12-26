//go:build e2e

package e2e

import (
	"context"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestAPI_NoRouteAnswers5xxToABadRequest(t *testing.T) {
	rt := startRuntime(t)
	rt.install("shop", "", "")
	key := rt.key("shop")
	user := call{key: key, user: "smoke"}
	_, conv := rt.do(user, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "hello", "wait": 20})
	convID := str(conv["id"])
	_, minted := rt.do(call{key: key}, "POST", "/v1/users/smoke/token", map[string]any{})
	client := call{key: str(minted["token"])}

	_, spec := rt.do(call{}, "GET", "/v1/openapi.json", nil)
	paths, _ := spec["paths"].(map[string]any)
	names := make([]string, 0, len(paths))
	for p := range paths {
		names = append(names, p)
	}
	sort.Strings(names)
	values := map[string]string{
		"conversation": convID, "agent": "shop", "user": "smoke", "plan": "noplan",
		"hash": strings.Repeat("ab", 32), "channel": "shop.whatsapp", "sender": "336", "account": "ana",
		"message": "m1", "skill": "s1", "snippet": "n1", "connector": "gmail", "function": "fn",
		"page": "p1", "task": "t1", "entry": "e1", "approval": "a1", "call": "c1", "kb": "kb1", "document": "d1",
	}
	checked := 0
	for _, route := range names {
		path := route
		for k, v := range values {
			path = strings.ReplaceAll(path, "{"+k+"}", v)
		}
		if strings.Contains(path, "{") {
			t.Errorf("no test value for a parameter of %s", route)
			continue
		}
		if strings.HasSuffix(path, "/events") {
			path += "?until=now"
		}
		admin := strings.HasPrefix(route, "/v1/users") || strings.HasPrefix(route, "/v1/plans") || strings.HasPrefix(route, "/v1/channels")
		who := []call{user, client}
		if admin {
			who = []call{{key: key}, client}
		}
		for method := range paths[route].(map[string]any) {
			method = strings.ToUpper(method)
			for _, c := range who {
				for _, body := range []string{"", "{}", `{"x":1}`, "not json"} {
					if (method == "GET" || method == "DELETE") && body != "" {
						continue
					}
					if method == "DELETE" && strings.Count(route, "/") <= 3 {
						continue
					}
					code, answer := rt.raw(c, method, path, body)
					checked++
					if code == 0 || code >= 500 && code != http.StatusServiceUnavailable {
						t.Errorf("%s %s with body %q answered %d: %.200s", method, route, body, code, answer)
					}
				}
			}
		}
	}
	if checked < 200 {
		t.Fatalf("only %d calls were made", checked)
	}
	t.Logf("%d calls checked", checked)
}

func (rt *runtime) raw(c call, method, path, body string) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, method, rt.url+path, strings.NewReader(body))
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	if c.user != "" {
		req.Header.Set("Runtime-User", c.user)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, string(b)
}
