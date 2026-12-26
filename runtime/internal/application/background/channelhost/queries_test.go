package channelhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

type instant struct{ noMedia }

func (instant) Open(context.Context, string, string, Person) (string, error) { return "c", nil }
func (instant) Run(_ context.Context, t Turn) (Answer, error)                { return Answer{Text: t.Text}, nil }

// A message is written when it comes, when it is taken and when it is done, and so is its answer: that is what keeps it
// through a crash. Handling it reads nothing else.
func TestHandlingAMessageReadsNothingMoreThanItsClaim(t *testing.T) {
	sent := make(chan string, 1000)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&m)
		sent <- m.Text
		_, _ = w.Write([]byte(`{"id":"m"}`))
	}))
	defer platform.Close()
	root := t.TempDir()
	installEcho(t, root, "1.0.0")
	store := newStore(t)
	v, _ := stores.Load(store)
	db := v.(*gorm.DB)
	var mu sync.Mutex
	seen := map[string]int{}
	note := func(tx *gorm.DB) {
		mu.Lock()
		defer mu.Unlock()
		q := tx.Statement.SQL.String()
		seen[q[:min(len(q), 90)]]++
	}
	_ = db.Callback().Query().After("gorm:query").Register("n:q", note)
	_ = db.Callback().Create().After("gorm:create").Register("n:c", note)
	_ = db.Callback().Update().After("gorm:update").Register("n:u", note)
	h := NewHost(store, channel.Catalog{Dirs: []string{root}}, NewDirectory(store), instant{}, Settings{Poll: time.Hour, Lease: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	if err := h.Open(ctx, InstanceSpec{ID: "one", App: "a", Channel: "echo@1", Users: Users{Mode: UsersOpen}}, map[string]any{"api_base": platform.URL, "webhook_secret": "s"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	var hook, whole []time.Duration
	for i := range 201 {
		if i == 1 {
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
			clear(seen)
			mu.Unlock()
		}
		r := httptest.NewRequest(http.MethodPost, "/channels/one", strings.NewReader(fmt.Sprintf(`{"id":"%d","from":"p","text":"m%d"}`, i, i)))
		r.Header.Set("X-Echo-Secret", "s")
		began := time.Now()
		h.ServeWebhook(httptest.NewRecorder(), r, "one", "")
		stored := time.Since(began)
		<-sent
		if i > 0 {
			hook, whole = append(hook, stored), append(whole, time.Since(began))
		}
	}
	slices.Sort(hook)
	slices.Sort(whole)
	t.Logf("webhook p50 %s p99 %s; whole trip without the agent p50 %s p99 %s", hook[100], hook[197], whole[100], whole[197])
	mu.Lock()
	defer mu.Unlock()
	for q, n := range seen {
		t.Logf("%.2f per message  %s", float64(n)/200, q)
		if strings.HasPrefix(q, "SELECT") && !strings.HasPrefix(q, "SELECT channel_items.id, link.user_id") {
			t.Errorf("%d reads for 200 messages: %s", n, q)
		}
	}
}
