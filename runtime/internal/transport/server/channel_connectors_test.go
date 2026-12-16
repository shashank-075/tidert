package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/connector"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func newChannelConnectorDaemon(t *testing.T, toolsByApp map[string][]string) *Daemon {
	t.Helper()
	d := newAgentMsgTestDaemon(t)
	if err := d.gdb.AutoMigrate(&models.ChannelMemberSession{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	mkSession(t, d, "chan-sess", "alice", "channel-x")
	mkSession(t, d, "member-sess", "alice", "tide-code")
	mkSession(t, d, "solo-sess", "alice", "tide-code")
	if err := d.gdb.Create(&models.ChannelMemberSession{
		ChannelSession: "chan-sess", Handle: "code", Principal: "alice",
		MemberApp: "tide-code", MemberSession: "member-sess", CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed member: %v", err)
	}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			AppID string `json:"app_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		tools := []map[string]any{}
		for _, n := range toolsByApp[req.AppID] {
			tools = append(tools, map[string]any{"name": n, "description": n})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tools": tools})
	}))
	t.Cleanup(hub.Close)
	t.Setenv("TIDE_CONNECTORS_URL", hub.URL)
	t.Setenv("TIDE_CONNECTORS_SECRET", "s")
	client, ok := connector.NewClient()
	if !ok {
		t.Fatal("connector client not configured")
	}
	d.hubToolCat = newHubToolCatalog(client)
	return d
}

func TestChannelAppForSession(t *testing.T) {
	d := newChannelConnectorDaemon(t, nil)
	if got := d.channelAppForSession("member-sess"); got != "channel-x" {
		t.Fatalf("member session → channel app, got %q", got)
	}
	if got := d.channelAppForSession("solo-sess"); got != "" {
		t.Fatalf("a normal session has no channel, got %q", got)
	}
	if got := d.channelAppForSession(""); got != "" {
		t.Fatalf("empty session → empty, got %q", got)
	}
	if got := d.connectorScopesForSession("solo-sess"); got != nil {
		t.Fatalf("normal session must add no connector scope, got %v", got)
	}
	if got := d.connectorScopesForSession("member-sess"); len(got) != 1 || got[0] != "channel-x" {
		t.Fatalf("member session scope, got %v", got)
	}
}

func TestConnectorAppForCall_NormalSessionUnchanged(t *testing.T) {
	d := newChannelConnectorDaemon(t, map[string][]string{
		"tide-code": {"gmail.send"},
		"channel-x": {"slack.post"},
	})
	ctx := context.Background()
	for _, action := range []string{"gmail.send", "slack.post", "unknown.tool"} {
		if got := d.connectorAppForCall(ctx, "solo-sess", "tide-code", "alice", action); got != "tide-code" {
			t.Fatalf("normal session %s must stay on its app, got %q", action, got)
		}
	}
}

func TestConnectorAppForCall_MemberPrefersOwnAppThenChannel(t *testing.T) {
	d := newChannelConnectorDaemon(t, map[string][]string{
		"tide-code": {"gmail.send"},
		"channel-x": {"slack.post", "gmail.send"},
	})
	ctx := context.Background()
	if got := d.connectorAppForCall(ctx, "member-sess", "tide-code", "alice", "gmail.send"); got != "tide-code" {
		t.Fatalf("a tool the member app grants stays on the member app, got %q", got)
	}
	if got := d.connectorAppForCall(ctx, "member-sess", "tide-code", "alice", "slack.post"); got != "channel-x" {
		t.Fatalf("a tool only the channel grants runs under the channel app, got %q", got)
	}
	if got := d.connectorAppForCall(ctx, "member-sess", "tide-code", "alice", "unknown.tool"); got != "tide-code" {
		t.Fatalf("an ungranted tool keeps the member app, got %q", got)
	}
}

func TestConnectorAppForCall_NoHubKeepsApp(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	if got := d.connectorAppForCall(context.Background(), "x", "app", "alice", "gmail.send"); got != "app" {
		t.Fatalf("without a hub the app is unchanged, got %q", got)
	}
}

func TestGetChannelMembers_ExactMappingOwnerOnly(t *testing.T) {
	h, sid := newPinsTestHarness(t)
	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Get("/api/apps/{app_id}/sessions/{session_id}/channel/members", h.daemon.getChannelMembers)
	})
	if err := h.daemon.gdb.AutoMigrate(&models.ChannelMemberSession{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, row := range []models.ChannelMemberSession{
		{ChannelSession: sid, Handle: "code", Principal: "alice", MemberApp: "tide-code", MemberSession: "m-code", CreatedAt: time.Now().UTC()},
		{ChannelSession: sid, Handle: "chat", Principal: "alice", MemberApp: "chat", MemberSession: "m-chat", CreatedAt: time.Now().UTC()},
		{ChannelSession: "other-thread", Handle: "code", Principal: "alice", MemberApp: "tide-code", MemberSession: "m-thread", CreatedAt: time.Now().UTC()},
	} {
		if err := h.daemon.gdb.Create(&row).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	base := "/api/apps/chat/sessions/" + sid + "/channel/members"
	code, out := h.do(t, "GET", base, "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("owner read: %d %v", code, out)
	}
	raw, _ := out["members"].([]any)
	got := map[string]string{}
	for _, m := range raw {
		mm, _ := m.(map[string]any)
		got[mm["handle"].(string)] = mm["member_session"].(string)
	}
	if len(got) != 2 || got["code"] != "m-code" || got["chat"] != "m-chat" {
		t.Fatalf("only this channel session's members expected, got %v", got)
	}
	if code, _ := h.do(t, "GET", base, "bob", nil); code == http.StatusOK {
		t.Fatalf("another user must not read the mapping")
	}
}

func installChannelWithRole(t *testing.T, h *appMgrHarness, dir, version, role string) {
	t.Helper()
	yaml := "app:\n  app_id: team-x\n  name: Team X\n  version: \"" + version + "\"\n\nchannel:\n  entry: chat\n  members:\n    - handle: chat\n      app_id: chat\n      role: \"" + role + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": dir}); code != http.StatusOK {
		t.Fatalf("install channel %s: %d %v", version, code, out)
	}
}

func TestChannelBriefingForSession_FollowsCurrentRole(t *testing.T) {
	h := newTeamsTestHarness(t)
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	dir := filepath.Join(t.TempDir(), "team-x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	installChannelWithRole(t, h, dir, "1.0.0", "ROLE-ONE")
	code, sess := h.do(t, "POST", "/api/apps/team-x/sessions", "alice", map[string]any{})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create channel session: %d %v", code, sess)
	}
	sid, _ := sess["session_id"].(string)
	if sid == "" {
		if data, ok := sess["data"].(map[string]any); ok {
			sid, _ = data["session_id"].(string)
		}
	}
	if err := h.daemon.gdb.AutoMigrate(&models.ChannelMemberSession{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := h.daemon.gdb.Create(&models.ChannelMemberSession{
		ChannelSession: sid, Handle: "chat", Principal: "alice", MemberApp: "chat", MemberSession: "member-1", CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	got, ok := h.daemon.channelBriefingForSession("member-1")
	if !ok || !strings.Contains(got, "ROLE-ONE") {
		t.Fatalf("briefing must carry the current role, ok=%v got %q", ok, got)
	}
	installChannelWithRole(t, h, dir, "1.0.1", "ROLE-TWO")
	got, ok = h.daemon.channelBriefingForSession("member-1")
	if !ok || !strings.Contains(got, "ROLE-TWO") || strings.Contains(got, "ROLE-ONE") {
		t.Fatalf("an edited role must reach the running member, ok=%v got %q", ok, got)
	}
	if _, ok := h.daemon.channelBriefingForSession("not-a-member"); ok {
		t.Fatal("a normal session must keep its stored briefing")
	}
}

func installChannelWithModel(t *testing.T, h *appMgrHarness, dir, version, model, mode string) {
	t.Helper()
	yaml := "app:\n  app_id: team-x\n  name: Team X\n  version: \"" + version + "\"\n\nchannel:\n  entry: chat\n  members:\n    - handle: chat\n      app_id: chat\n"
	if model != "" {
		yaml += "      model: \"" + model + "\"\n"
	}
	if mode != "" {
		yaml += "      mode: \"" + mode + "\"\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": dir}); code != http.StatusOK {
		t.Fatalf("install channel %s: %d %v", version, code, out)
	}
}

func TestChannelDeliver_RunsMemberInItsModeAndModel(t *testing.T) {
	h := newTeamsTestHarness(t)
	modes := make(chan string, 8)
	h.daemon.sessionRunner = newSessionRunner(func(_ context.Context, in harness.TurnInput) error {
		modes <- in.Mode
		return nil
	}, turnSafetyCutoff, h.daemon.logger)
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	if err := h.daemon.gdb.AutoMigrate(&models.ChannelMemberSession{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "team-x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	installChannelWithModel(t, h, dir, "1.0.0", "model-one", "plan")
	_, ch := h.do(t, "POST", "/api/apps/team-x/sessions", "alice", map[string]any{})
	chSid, _ := ch["session_id"].(string)
	if chSid == "" {
		if data, ok := ch["data"].(map[string]any); ok {
			chSid, _ = data["session_id"].(string)
		}
	}
	ctx := context.Background()
	if err := h.daemon.channelDeliverToMember(ctx, chSid, "chat", "hello", "", "", 2, ""); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	select {
	case m := <-modes:
		if m != "plan" {
			t.Fatalf("member turn must run in its channel mode, got %q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("member turn never ran")
	}

	var row models.ChannelMemberSession
	if err := h.daemon.gdb.First(&row, "channel_session = ? AND handle = ?", chSid, "chat").Error; err != nil {
		t.Fatal(err)
	}
	override := func() string {
		st, err := h.daemon.sessionStore.State(row.MemberSession)
		if err != nil || st == nil {
			t.Fatalf("member state: %v", err)
		}
		snap := st.Snapshot()
		for _, v := range snap.ModelOverrides {
			return v
		}
		return ""
	}
	if got := override(); got != "model-one" {
		t.Fatalf("member session must run the channel model, got %q", got)
	}

	installChannelWithModel(t, h, dir, "1.0.1", "model-two", "")
	h.daemon.applyChannelMemberModel(ctx, chSid, "chat", row.MemberSession, "chat", "alice", "", "model-two")
	if got := override(); got != "model-two" {
		t.Fatalf("a changed channel model must reach the member, got %q", got)
	}
	h.daemon.applyChannelMemberModel(ctx, chSid, "chat", row.MemberSession, "chat", "alice", "", "")
	if got := override(); got != "" {
		t.Fatalf("resetting to the app default must clear the channel model, got %q", got)
	}
}

func TestCreateChannelSession_ReturnsFirstMessageSeqWithClientID(t *testing.T) {
	h := newTeamsTestHarness(t)
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	if err := h.daemon.gdb.AutoMigrate(&models.ChannelMemberSession{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "team-x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	installChannelWithRole(t, h, dir, "1.0.0", "r")
	code, out := h.do(t, "POST", "/api/apps/team-x/sessions", "alice", map[string]any{
		"message": "@chat hello", "client_message_id": "cid-123",
	})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create: %d %v", code, out)
	}
	fm, _ := out["first_message"].(map[string]any)
	seq, _ := fm["seq"].(float64)
	if seq <= 0 {
		t.Fatalf("a channel's first message must return its seq, got %v", out)
	}
	sid, _ := out["session_id"].(string)
	var found bool
	for i := 0; i < 100 && !found; i++ {
		_ = filepath.WalkDir(h.daemon.sessionPaths.Root, func(p string, e os.DirEntry, err error) error {
			if err == nil && e != nil && !e.IsDir() && e.Name() == "events.jsonl" && strings.Contains(p, sid) {
				raw, _ := os.ReadFile(p)
				found = strings.Contains(string(raw), `"cid-123"`)
			}
			return nil
		})
		if !found {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !found {
		t.Fatal("the channel message must keep the client message id")
	}
}

func TestChannelPosts_KeepTheSessionListUpdatedAtCurrent(t *testing.T) {
	h := newTeamsTestHarness(t)
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	if err := h.daemon.gdb.AutoMigrate(&models.ChannelMemberSession{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "team-x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	installChannelWithRole(t, h, dir, "1.0.0", "r")
	_, ch := h.do(t, "POST", "/api/apps/team-x/sessions", "alice", map[string]any{})
	chSid, _ := ch["session_id"].(string)
	if chSid == "" {
		t.Fatalf("no channel session: %v", ch)
	}
	ctx := context.Background()
	metaTs := func() int64 {
		m, err := sessionstore.ReadMeta(h.daemon.sessionPaths.MetaFile(chSid))
		if err != nil || m == nil {
			t.Fatalf("read meta: %v", err)
		}
		return m.UpdatedAtNano
	}
	lastTs := func() int64 {
		st, err := h.daemon.sessionStore.State(chSid)
		if err != nil || st == nil {
			t.Fatalf("state: %v", err)
		}
		st.RLock()
		defer st.RUnlock()
		return st.LastEventTsNano
	}

	if _, err := h.daemon.channelPostMsg(ctx, chSid, "@chat hello", "", "", ""); err != nil {
		t.Fatalf("post: %v", err)
	}
	if got, want := metaTs(), lastTs(); got != want {
		t.Fatalf("a user post must refresh the listed updated_at: meta %d, last event %d", got, want)
	}

	var row models.ChannelMemberSession
	if err := h.daemon.gdb.First(&row, "channel_session = ? AND handle = ?", chSid, "chat").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := h.daemon.sessionStore.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventAssistantMessage, SessionID: row.MemberSession, AppID: "chat", UserID: "alice",
		Message: &sessionstore.MessagePayload{Role: "assistant", Content: "agent reply"},
	}); err != nil {
		t.Fatal(err)
	}
	before := metaTs()
	h.daemon.channelMirrorMemberReply(ctx, row.MemberSession)
	if got, want := metaTs(), lastTs(); got != want || got <= before {
		t.Fatalf("a mirrored agent reply must refresh the listed updated_at: meta %d (was %d), last event %d", got, before, want)
	}
}

func TestChannelPost_SkillReachesOnlyTheAddressedMembersTurn(t *testing.T) {
	h := newTeamsTestHarness(t)
	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Post("/api/apps/{app_id}/sessions/{session_id}/channel/post", h.daemon.postChannelMessage)
	})
	type run struct{ app, skill string }
	runs := make(chan run, 8)
	h.daemon.sessionRunner = newSessionRunner(func(_ context.Context, in harness.TurnInput) error {
		runs <- run{in.AppID, in.Skill}
		return nil
	}, turnSafetyCutoff, h.daemon.logger)
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	if err := h.daemon.gdb.AutoMigrate(&models.ChannelMemberSession{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "team-x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	installChannelWithRole(t, h, dir, "1.0.0", "r")
	_, ch := h.do(t, "POST", "/api/apps/team-x/sessions", "alice", map[string]any{})
	chSid, _ := ch["session_id"].(string)

	if code, out := h.do(t, "POST", "/api/apps/team-x/sessions/"+chSid+"/channel/post", "alice", map[string]any{
		"text": "@chat draft the release notes", "skill": "release-notes",
	}); code != http.StatusOK {
		t.Fatalf("post: %d %v", code, out)
	}
	select {
	case r := <-runs:
		if r.app != "chat" || r.skill != "release-notes" {
			t.Fatalf("the addressed member must run with the skill, got %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("member turn never ran")
	}

	if _, err := h.daemon.channelPostMsg(context.Background(), chSid, "@chat thanks", "", "", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-runs:
		if r.skill != "" {
			t.Fatalf("a post without a skill must not carry one, got %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second member turn never ran")
	}
}

func TestChannelPost_SkillWaitsForABusyMemberInsteadOfBeingDropped(t *testing.T) {
	h := newTeamsTestHarness(t)
	release := make(chan struct{})
	skills := make(chan string, 8)
	var first sync.Once
	h.daemon.sessionRunner = newSessionRunner(func(_ context.Context, in harness.TurnInput) error {
		skills <- in.Skill
		first.Do(func() { <-release })
		return nil
	}, turnSafetyCutoff, h.daemon.logger)
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	if err := h.daemon.gdb.AutoMigrate(&models.ChannelMemberSession{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "team-x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	installChannelWithRole(t, h, dir, "1.0.0", "r")
	_, ch := h.do(t, "POST", "/api/apps/team-x/sessions", "alice", map[string]any{})
	chSid, _ := ch["session_id"].(string)
	ctx := context.Background()

	if _, err := h.daemon.channelPostMsg(ctx, chSid, "@chat start", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := <-skills; got != "" {
		t.Fatalf("first turn has no skill, got %q", got)
	}
	if _, err := h.daemon.channelPostMsg(ctx, chSid, "@chat now use it", "", "", "release-notes"); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case got := <-skills:
		if got != "release-notes" {
			t.Fatalf("the queued turn must keep the skill, got %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the skill message was dropped instead of queued")
	}
}

func TestCreateSession_CloudRefusesAWorkdirOutsideTheCallersArea(t *testing.T) {
	h := newTeamsTestHarness(t)
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	outside := t.TempDir()

	h.daemon.cfg = &config.Config{}
	if code, out := h.do(t, "POST", "/api/apps/chat/sessions", "alice", map[string]any{"workdir": outside}); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("a local host keeps accepting a chosen folder: %d %v", code, out)
	}

	h.daemon.cfg.Server.Cloud = true
	code, out := h.do(t, "POST", "/api/apps/chat/sessions", "alice", map[string]any{"workdir": filepath.Join(outside, "other")})
	if code != http.StatusForbidden || out["error"] == nil && out["code"] == nil {
		t.Fatalf("a cloud host must refuse a folder outside the caller's area: %d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(outside, "other")); !os.IsNotExist(err) {
		t.Fatalf("the refused folder must not be created, stat err=%v", err)
	}
	if code, out := h.do(t, "POST", "/api/apps/chat/sessions", "alice", map[string]any{}); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("a cloud session without a chosen folder still works: %d %v", code, out)
	}
}

func TestDeleteQueueEntry_CancelsAQueuedMidTurnInject(t *testing.T) {
	h := newTeamsTestHarness(t)
	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Delete("/api/apps/{app_id}/sessions/{session_id}/queue/{entry_id}", h.daemon.deleteQueueEntry)
	})
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	_, created := h.do(t, "POST", "/api/apps/chat/sessions", "alice", map[string]any{})
	sid, _ := created["session_id"].(string)
	if err := h.daemon.enqueueInject(sid, "chat", "alice", "cid-keep", "keep me", "", 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.daemon.enqueueInject(sid, "chat", "alice", "cid-drop", "drop me", "", 0, nil, nil); err != nil {
		t.Fatal(err)
	}

	code, out := h.do(t, "DELETE", "/api/apps/chat/sessions/"+sid+"/queue/cid-drop", "alice", nil)
	if code != http.StatusOK || out["cancelled"] != true {
		t.Fatalf("a queued inject must be cancellable: %d %v", code, out)
	}
	st, _ := h.daemon.sessionStore.State(sid)
	st.RLock()
	var left []string
	for _, e := range st.Queue {
		left = append(left, e.CorrelationID)
	}
	st.RUnlock()
	if len(left) != 1 || left[0] != "cid-keep" {
		t.Fatalf("only the cancelled inject leaves the queue, left %v", left)
	}

	if !h.daemon.drainMidTurnInject(context.Background(), sid, "chat") {
		t.Fatal("the remaining inject must still drain")
	}
	st.RLock()
	defer st.RUnlock()
	for _, m := range st.Messages {
		if m.Content == "drop me" {
			t.Fatal("a cancelled inject must never reach the agent")
		}
	}
	if code, out := h.do(t, "DELETE", "/api/apps/chat/sessions/"+sid+"/queue/unknown", "alice", nil); code != http.StatusOK || out["cancelled"] != false {
		t.Fatalf("an unknown entry stays a no-op: %d %v", code, out)
	}
}
