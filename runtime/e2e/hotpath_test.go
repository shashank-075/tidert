//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var statementRe = regexp.MustCompile("(?i)\\b(SELECT|INSERT INTO|UPDATE|DELETE FROM)\\b.*")

// statements returns the SQL the runtime ran since offset, as its database log wrote it.
func (rt *runtime) statements(offset int) []string {
	b, _ := os.ReadFile(filepath.Join(rt.home, "tided.log"))
	var out []string
	for _, line := range strings.Split(string(b[offset:]), "\n") {
		if s := statementRe.FindString(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (rt *runtime) logSize() int {
	fi, err := os.Stat(filepath.Join(rt.home, "tided.log"))
	if err != nil {
		rt.t.Fatal(err)
	}
	return int(fi.Size())
}

// waitedFor leaves out what runs behind, on timers, with no message waiting for it: the counters of use, and the
// refresh of an installed app's row, which is served from memory meanwhile.
func waitedFor(statements []string) []string {
	var out []string
	for _, s := range statements {
		if !strings.Contains(s, "public_usage") && !strings.HasPrefix(s, "SELECT * FROM `apps` WHERE app_id") {
			out = append(out, s)
		}
	}
	return out
}

// A message sent to a conversation that is already going costs no database query, from the request to the end of its
// turn, with or without an Idempotency-Key.
func TestHotPath_AMessageRunsNoDatabaseQuery(t *testing.T) {
	rt := startRuntimeWith(t, "database:\n  log_level: info\n")
	rt.install("assistant", rt.agent("main", "assistant", ""), "")
	c := call{key: rt.key("assistant"), user: "u1"}

	before := rt.logSize()
	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "assistant", "message": "hello", "wait": 30})
	time.Sleep(500 * time.Millisecond)
	if len(rt.statements(before)) == 0 {
		t.Fatal("the first conversation of a user creates them in the database: the log shows no statement, so this test would see none either")
	}

	path := "/v1/conversations/" + str(conv["id"]) + "/messages"
	for _, key := range []string{"", "k-1", "k-1", "k-2"} {
		cc := c
		if key != "" {
			cc.headers = map[string]string{"Idempotency-Key": key}
		}
		before = rt.logSize()
		code, out := rt.do(cc, "POST", path, map[string]any{"content": "again", "wait": 30})
		if code != 200 || str(out["reply"]) != "Echo: again" {
			t.Fatalf("key %q: %d %v", key, code, out)
		}
		time.Sleep(500 * time.Millisecond)
		if ran := waitedFor(rt.statements(before)); len(ran) > 0 {
			t.Errorf("key %q: a message ran %d database queries:\n%s", key, len(ran), strings.Join(ran, "\n"))
		}
	}
	if n := len(rt.messages(c, str(conv["id"]))); n != 8 {
		t.Fatalf("the message sent twice with one key is taken once: 4 exchanges, got %d messages", n)
	}

	rt.crash()
	rt.launch()
	cc := c
	cc.headers = map[string]string{"Idempotency-Key": "k-1"}
	if code, out := rt.do(cc, "POST", path, map[string]any{"content": "again", "wait": 30}); code != 200 || str(out["reply"]) != "Echo: again" {
		t.Fatalf("after a crash: %d %v", code, out)
	}
	if n := len(rt.messages(c, str(conv["id"]))); n != 8 {
		t.Fatalf("a key is remembered across a crash: got %d messages", n)
	}
}
