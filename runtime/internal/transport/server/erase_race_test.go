package server

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestErase_ABackgroundWriteThatReadTheSessionBeforeTheEraseDoesNotBringItBack(t *testing.T) {
	bus, paths := newCompactorTestBusWithPaths(t)
	sid := "erase-race-1"
	seedWithApp(t, bus, sid, "app1", 4)
	d := &Daemon{sessionStore: bus, sessionPaths: paths, logger: discardLog()}

	st, err := bus.State(sid)
	if err != nil {
		t.Fatal(err)
	}
	snap := st.Snapshot()

	if err := d.eraseSession(context.Background(), "app1", sid); err != nil {
		t.Fatal(err)
	}
	_, err = bus.Append(context.Background(), sessionstore.Event{
		Type: sessionstore.EventMessageTokens, SessionID: sid, AppID: snap.AppID, UserID: snap.UserID,
		MsgTokens: &sessionstore.MessageTokensPayload{Seq: 1, Tokens: 9, Model: "m"},
	})
	if err == nil {
		t.Fatal("a late background write to an erased conversation was accepted")
	}
	_ = bus.FlushPending(context.Background())
	time.Sleep(20 * time.Millisecond)
	if owner, _, err := d.sessionOwnerApp(sid); err == nil {
		t.Fatalf("the erased conversation answers again, owned by %q", owner)
	}
	if _, err := os.Stat(paths.SessionDir(sid)); !os.IsNotExist(err) {
		t.Fatalf("the erased conversation's folder came back: %v", err)
	}
}
