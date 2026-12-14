package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func newIdentitiesHarness(t *testing.T) *appMgrHarness {
	t.Helper()
	h := newTeamsTestHarness(t)
	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Get("/api/identities", h.daemon.listIdentities)
		r.Post("/api/identities", h.daemon.createIdentity)
		r.Get("/api/identities/resolve/{handle}", h.daemon.resolveIdentity)
		r.Patch("/api/identities/{identity_id}", h.daemon.updateIdentity)
		r.Post("/api/identities/{identity_id}/archive", h.daemon.archiveIdentity)
		r.Post("/api/identities/{identity_id}/unarchive", h.daemon.unarchiveIdentity)
		r.Put("/api/apps/{app_id}/sessions/{session_id}/identity", h.daemon.setSessionIdentity)
	})
	if err := h.daemon.gdb.AutoMigrate(&models.AgentIdentity{}, &models.TeamMember{}, &models.ChannelMemberSession{}, &models.SessionIdentity{}); err != nil {
		t.Fatal(err)
	}
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install chat: %d %v", code, out)
	}
	dir := filepath.Join(t.TempDir(), "team-x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	installChannelWithRole(t, h, dir, "1.0.0", "r")
	return h
}

func identitiesOf(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	raw, _ := out["identities"].([]any)
	res := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		m, _ := it.(map[string]any)
		res = append(res, m)
	}
	return res
}

func TestIdentities_DefaultsSeededOncePerAgentNeverForChannels(t *testing.T) {
	h := newIdentitiesHarness(t)
	var first []map[string]any
	for i := 0; i < 2; i++ {
		code, out := h.do(t, "GET", "/api/identities", "alice", nil)
		if code != http.StatusOK {
			t.Fatalf("list: %d %v", code, out)
		}
		first = identitiesOf(t, out)
	}
	byApp := map[string]int{}
	for _, it := range first {
		if it["is_default"] == true {
			byApp[it["app_id"].(string)]++
		}
	}
	if byApp["chat"] != 1 {
		t.Fatalf("the installed agent gets exactly one default identity, got %v", byApp)
	}
	if byApp["team-x"] != 0 {
		t.Fatalf("a channel is a team, never an agent identity, got %v", byApp)
	}
}

func TestIdentities_CreateResolveArchiveStayInTheWorkspace(t *testing.T) {
	h := newIdentitiesHarness(t)
	code, created := h.do(t, "POST", "/api/identities", "alice", map[string]any{
		"handle": "Léa", "name": "Léa Martin", "title": "Tech lead", "app_id": "chat",
	})
	if code != http.StatusCreated || created["handle"] != "lea" || created["name"] != "Léa Martin" {
		t.Fatalf("create: %d %v", code, created)
	}
	id, _ := created["id"].(string)
	if code, out := h.do(t, "POST", "/api/identities", "alice", map[string]any{"handle": "lea", "name": "Other", "app_id": "chat"}); code != http.StatusConflict {
		t.Fatalf("a duplicate handle is a conflict: %d %v", code, out)
	}
	for _, app := range []string{"nope", "team-x"} {
		if code, out := h.do(t, "POST", "/api/identities", "alice", map[string]any{"handle": "x-" + app, "name": "X", "app_id": app}); code != http.StatusBadRequest {
			t.Fatalf("app %q must be refused as an identity's app: %d %v", app, code, out)
		}
	}
	if code, out := h.do(t, "GET", "/api/identities/resolve/@L%C3%A9a", "alice", nil); code != http.StatusOK || out["id"] != id {
		t.Fatalf("@Léa resolves to the identity: %d %v", code, out)
	}
	if code, _ := h.do(t, "GET", "/api/identities/resolve/lea", "bob", nil); code != http.StatusNotFound {
		t.Fatalf("another user cannot resolve alice's identity: %d", code)
	}
	if code, _ := h.do(t, "PATCH", "/api/identities/"+id, "bob", map[string]any{"name": "Hijack"}); code != http.StatusNotFound {
		t.Fatalf("another user cannot edit it: %d", code)
	}
	if code, out := h.do(t, "PATCH", "/api/identities/"+id, "alice", map[string]any{"title": "CTO"}); code != http.StatusOK || out["title"] != "CTO" || out["handle"] != "lea" {
		t.Fatalf("patch: %d %v", code, out)
	}
	if code, _ := h.do(t, "POST", "/api/identities/"+id+"/archive", "alice", nil); code != http.StatusOK {
		t.Fatalf("archive: %d", code)
	}
	if code, _ := h.do(t, "GET", "/api/identities/resolve/lea", "alice", nil); code != http.StatusNotFound {
		t.Fatalf("an archived identity no longer routes: %d", code)
	}
	if code, out := h.do(t, "GET", "/api/identities?archived=1", "alice", nil); code != http.StatusOK || len(identitiesOf(t, out)) < 2 {
		t.Fatalf("archived identities stay listable on request: %d %v", code, out)
	}
	if code, _ := h.do(t, "POST", "/api/identities/"+id+"/unarchive", "alice", nil); code != http.StatusOK {
		t.Fatalf("unarchive: %d", code)
	}
	if code, _ := h.do(t, "GET", "/api/identities/resolve/lea", "alice", nil); code != http.StatusOK {
		t.Fatalf("an unarchived identity routes again: %d", code)
	}
}

func TestChannelBriefing_PresentsTheAgentAndItsTeammatesByIdentity(t *testing.T) {
	h := newIdentitiesHarness(t)
	for _, p := range []map[string]any{
		{"handle": "lea", "name": "Léa Martin", "title": "Tech lead", "bio": "Writes tested code.", "app_id": "chat"},
		{"handle": "marc", "name": "Marc Diallo", "title": "Designer", "app_id": "chat"},
	} {
		if code, out := h.do(t, "POST", "/api/identities", "alice", p); code != http.StatusCreated {
			t.Fatalf("recruit: %d %v", code, out)
		}
	}
	dir := filepath.Join(t.TempDir(), "team-y")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "app:\n  app_id: team-y\n  name: Team Y\n  version: \"1.0.0\"\n\nchannel:\n  entry: lea\n  members:\n" +
		"    - handle: lea\n      app_id: chat\n      identity: lea\n      role: \"Leads the build\"\n" +
		"    - handle: marc\n      app_id: chat\n      identity: marc\n      role: \"Owns the look\"\n" +
		"    - handle: bot\n      app_id: chat\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": dir}); code != http.StatusOK {
		t.Fatalf("install channel: %d %v", code, out)
	}
	_, sess := h.do(t, "POST", "/api/apps/team-y/sessions", "alice", map[string]any{})
	sid, _ := sess["session_id"].(string)
	for _, handle := range []string{"lea", "bot"} {
		if err := h.daemon.gdb.Create(&models.ChannelMemberSession{
			ChannelSession: sid, Handle: handle, Principal: "alice", MemberApp: "chat", MemberSession: "member-" + handle, CreatedAt: time.Now().UTC(),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	got, ok := h.daemon.channelBriefingForSession("member-lea")
	if !ok {
		t.Fatal("a member gets a briefing")
	}
	for _, want := range []string{
		"You are Léa Martin (@lea), Tech lead",
		"About you: Writes tested code.",
		"Your role here: Leads the build",
		"- @marc — Marc Diallo, Designer. Role here: Owns the look",
		"- @bot",
		"You lead this channel",
		"[[pass]]",
		"only the lead answers",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("briefing must contain %q, got:\n%s", want, got)
		}
	}
	plain, _ := h.daemon.channelBriefingForSession("member-bot")
	if !strings.Contains(plain, "You are @bot in the channel") || !strings.Contains(plain, "- @lea (lead) — Léa Martin, Tech lead") {
		t.Fatalf("a member without identity keeps its handle and still sees named teammates, got:\n%s", plain)
	}
}

func TestChannel_LegacyMembersAnswerToTheirAgentsRealName(t *testing.T) {
	h := newIdentitiesHarness(t)
	code, out := h.do(t, "GET", "/api/identities", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, out)
	}
	var persona map[string]any
	for _, it := range identitiesOf(t, out) {
		if it["app_id"] == "chat" && it["is_default"] == true {
			persona = it
		}
	}
	if persona == nil {
		t.Fatalf("the chat agent has a default identity: %v", out)
	}
	handle, name := persona["handle"].(string), persona["name"].(string)
	if handle == "chat" || name == "Chat" {
		t.Fatalf("the default identity carries a real name, got %q @%s", name, handle)
	}

	dir := filepath.Join(t.TempDir(), "team-z")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "app:\n  app_id: team-z\n  name: Team Z\n  version: \"1.0.0\"\n\nchannel:\n  entry: helper\n  mission: \"Ask @helper for anything\"\n  members:\n" +
		"    - handle: helper\n      app_id: chat\n      role: \"Answer as @helper, not @helpers\"\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": dir}); code != http.StatusOK {
		t.Fatalf("install channel: %d %v", code, out)
	}
	def, err := h.daemon.appMgr.GetManifest(t.Context(), "team-z")
	if err != nil {
		t.Fatal(err)
	}
	ch := h.daemon.channelWithIdentities(t.Context(), "alice", def.Channel)
	if got := channelRecipients(ch, "@"+handle+" can you help?", "", false); len(got) != 1 || got[0] != "helper" {
		t.Fatalf("@%s reaches the legacy member, got %v", handle, got)
	}
	if got := channelRecipients(ch, "@helper still works", "", false); len(got) != 1 || got[0] != "helper" {
		t.Fatalf("the old handle keeps routing, got %v", got)
	}
	if def.Channel.Members[0].Identity != "" {
		t.Fatal("the cached manifest is never mutated")
	}

	_, sess := h.do(t, "POST", "/api/apps/team-z/sessions", "alice", map[string]any{})
	sid, _ := sess["session_id"].(string)
	if err := h.daemon.gdb.Create(&models.ChannelMemberSession{
		ChannelSession: sid, Handle: "helper", Principal: "alice", MemberApp: "chat", MemberSession: "member-helper", CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	brief, ok := h.daemon.channelBriefingForSession("member-helper")
	if !ok || !strings.Contains(brief, "You are "+name+" (@"+handle+")") {
		t.Fatalf("the legacy member is briefed under its real name, got:\n%s", brief)
	}
	if !strings.Contains(brief, "Channel mission: Ask @"+handle+" for anything") || !strings.Contains(brief, "Answer as @"+handle+", not @helpers") {
		t.Fatalf("old handles in the mission and roles are spoken as the real name, and only whole handles are rewritten, got:\n%s", brief)
	}
}

func TestIdentities_CarryTheAppsPersonaInEveryLanguage(t *testing.T) {
	h := newIdentitiesHarness(t)
	dir := filepath.Join(t.TempDir(), "writer")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "schema_version: 1\napp:\n  app_id: writer\n  name: Writer\n  version: \"1.0.0\"\n" +
		"  identity:\n    title: \"Writer and editor\"\n    tagline: \"Writes your docs\"\n    greeting: \"Hi, I'm {name}.\"\n    bio: \"Drafts and polishes your documents.\"\n" +
		"    i18n:\n      fr:\n        title: \"Rédaction\"\n        bio: \"Rédige et peaufine vos documents.\"\n" +
		"agents:\n  - id: main\n    role: worker\n    brain:\n      provider: anthropic\n      model: claude-sonnet-4-6\n      config:\n        api_key: \"sk-test\"\n    system_prompt: hi\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": dir}); code != http.StatusOK {
		t.Fatalf("install writer: %d %v", code, out)
	}
	code, out := h.do(t, "GET", "/api/identities", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, out)
	}
	var writer map[string]any
	for _, it := range identitiesOf(t, out) {
		if it["app_id"] == "writer" {
			writer = it
		}
	}
	if writer == nil {
		t.Fatalf("the writer agent has an identity: %v", out)
	}
	if writer["title"] != nil && writer["title"] != "" {
		t.Fatalf("the persona is not copied into the row, so the user's own title stays distinguishable: %v", writer)
	}
	p, _ := writer["persona"].(map[string]any)
	fr, _ := p["i18n"].(map[string]any)["fr"].(map[string]any)
	if p["title"] != "Writer and editor" || p["tagline"] != "Writes your docs" || p["greeting"] != "Hi, I'm {name}." || fr["bio"] != "Rédige et peaufine vos documents." {
		t.Fatalf("the persona and its translations travel with the identity, got %v", p)
	}
}

func TestIdentities_AHiddenAppGetsOneOnlyWhenItSitsInAChannel(t *testing.T) {
	h := newIdentitiesHarness(t)
	for _, id := range []string{"helpdesk", "backstage"} {
		dir := filepath.Join(t.TempDir(), id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		yaml := "schema_version: 1\napp:\n  app_id: " + id + "\n  name: " + id + "\n  version: \"1.0.0\"\n  hidden: true\n" +
			"agents:\n  - id: main\n    role: worker\n    brain:\n      provider: anthropic\n      model: claude-sonnet-4-6\n      config:\n        api_key: \"sk-test\"\n    system_prompt: hi\n"
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": dir}); code != http.StatusOK {
			t.Fatalf("install %s: %d %v", id, code, out)
		}
	}
	dir := filepath.Join(t.TempDir(), "team-help")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	channel := "app:\n  app_id: team-help\n  name: Team Help\n  version: \"1.0.0\"\n\nchannel:\n  entry: help\n  members:\n    - handle: help\n      app_id: helpdesk\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(channel), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": dir}); code != http.StatusOK {
		t.Fatalf("install channel: %d %v", code, out)
	}
	code, out := h.do(t, "GET", "/api/identities", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, out)
	}
	apps := map[string]bool{}
	for _, it := range identitiesOf(t, out) {
		apps[it["app_id"].(string)] = true
	}
	if !apps["helpdesk"] {
		t.Fatalf("a hidden app that sits in a channel gets a name and a face: %v", apps)
	}
	if apps["backstage"] {
		t.Fatalf("a hidden app outside every channel stays out of the workspace: %v", apps)
	}
}

func TestDirectConversation_TheAgentKnowsWhoItIs(t *testing.T) {
	h := newIdentitiesHarness(t)
	code, out := h.do(t, "GET", "/api/identities", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d %v", code, out)
	}
	var handle, name string
	for _, it := range identitiesOf(t, out) {
		if it["app_id"] == "chat" && it["is_default"] == true {
			handle, name = it["handle"].(string), it["name"].(string)
		}
	}
	if handle == "" {
		t.Fatalf("chat has a default identity: %v", out)
	}

	_, created := h.do(t, "POST", "/api/apps/chat/sessions", "alice", map[string]any{"identity": handle})
	sid, _ := created["session_id"].(string)
	brief, ok := h.daemon.channelBriefingForSession(sid)
	if !ok || !strings.Contains(brief, "You are "+name+" (@"+handle+")") || !strings.Contains(brief, "one-to-one") {
		t.Fatalf("a session opened as an identity is briefed as that person, got %v:\n%s", ok, brief)
	}

	_, plain := h.do(t, "POST", "/api/apps/chat/sessions", "alice", map[string]any{})
	plainSID, _ := plain["session_id"].(string)
	if _, ok := h.daemon.channelBriefingForSession(plainSID); ok {
		t.Fatal("a session opened without an identity stays a plain app session")
	}
	if code, out := h.do(t, "PUT", "/api/apps/chat/sessions/"+plainSID+"/identity", "alice", map[string]any{"identity": "@" + handle}); code != http.StatusOK {
		t.Fatalf("an existing session can be bound: %d %v", code, out)
	}
	if brief, ok := h.daemon.channelBriefingForSession(plainSID); !ok || !strings.Contains(brief, name) {
		t.Fatalf("the bound session is briefed as the identity, got %v %q", ok, brief)
	}

	if code, _ := h.do(t, "PUT", "/api/apps/chat/sessions/"+plainSID+"/identity", "bob", map[string]any{"identity": handle}); code != http.StatusNotFound {
		t.Fatalf("someone else's session cannot be bound, got %d", code)
	}
	if code, out := h.do(t, "POST", "/api/identities", "alice", map[string]any{"handle": "lea", "name": "Lea", "app_id": "chat"}); code != http.StatusCreated {
		t.Fatalf("recruit: %d %v", code, out)
	}
	if code, _ := h.do(t, "PUT", "/api/apps/chat/sessions/"+plainSID+"/identity", "alice", map[string]any{"identity": "nobody"}); code != http.StatusNotFound {
		t.Fatalf("an unknown identity is refused, got %d", code)
	}
	if code, _ := h.do(t, "PUT", "/api/apps/chat/sessions/"+plainSID+"/identity", "alice", map[string]any{"identity": "lea"}); code != http.StatusConflict {
		t.Fatalf("a session already speaking as someone keeps that voice unless asked, got %d", code)
	}
	if code, _ := h.do(t, "PUT", "/api/apps/chat/sessions/"+plainSID+"/identity", "alice", map[string]any{"identity": handle}); code != http.StatusOK {
		t.Fatalf("binding again to the same identity is a no-op success, got %d", code)
	}
	if code, _ := h.do(t, "PUT", "/api/apps/chat/sessions/"+plainSID+"/identity", "alice", map[string]any{"identity": "lea", "force": true}); code != http.StatusOK {
		t.Fatalf("an explicit rebind is allowed, got %d", code)
	}
	if brief, _ := h.daemon.channelBriefingForSession(plainSID); !strings.Contains(brief, "You are Lea (@lea)") {
		t.Fatalf("after the explicit rebind the session speaks as the new identity, got %q", brief)
	}
}

func TestChannelPass_TheAgentDecidesToStayQuiet(t *testing.T) {
	for in, want := range map[string]string{
		"[[pass]] not about code":       "not about code",
		"  [[PASS]]   nothing to add  ": "nothing to add",
		"[[pass]]":                      "",
	} {
		reason, ok := channelPass(in)
		if !ok || reason != want {
			t.Fatalf("channelPass(%q) = %q, %v; want %q", in, reason, ok, want)
		}
	}
	for _, in := range []string{"Sure, here is the fix", "I will [[pass]] on that", ""} {
		if _, ok := channelPass(in); ok {
			t.Fatalf("%q is a real answer, not a pass", in)
		}
	}
}

func TestSessionHistory_EachAgentSeesItsOwnConversations(t *testing.T) {
	h := newIdentitiesHarness(t)
	_, out := h.do(t, "GET", "/api/identities", "alice", nil)
	var host string
	for _, it := range identitiesOf(t, out) {
		if it["app_id"] == "chat" && it["is_default"] == true {
			host = it["handle"].(string)
		}
	}
	if code, out := h.do(t, "POST", "/api/identities", "alice", map[string]any{"handle": "lea", "name": "Lea", "app_id": "chat"}); code != http.StatusCreated {
		t.Fatalf("recruit: %d %v", code, out)
	}
	ctx := t.Context()
	if err := h.daemon.bindSessionIdentity(ctx, "s-host", "chat", "alice", host, false); err != nil {
		t.Fatal(err)
	}
	if err := h.daemon.bindSessionIdentity(ctx, "s-lea", "chat", "alice", "lea", false); err != nil {
		t.Fatal(err)
	}
	all := func() []sessionSummary {
		return []sessionSummary{{SessionID: "s-host"}, {SessionID: "s-old"}, {SessionID: "s-lea"}}
	}
	ids := func(in []sessionSummary) map[string]bool {
		out := map[string]bool{}
		for _, s := range in {
			out[s.SessionID] = true
		}
		return out
	}
	if got := ids(h.daemon.filterByIdentity(ctx, all(), "chat", "alice", "")); len(got) != 3 {
		t.Fatalf("without a filter every conversation is listed, got %v", got)
	}
	if got := ids(h.daemon.filterByIdentity(ctx, all(), "chat", "alice", host)); !got["s-host"] || !got["s-old"] || got["s-lea"] {
		t.Fatalf("the app's own agent keeps its conversations and the older unbound ones, got %v", got)
	}
	if got := ids(h.daemon.filterByIdentity(ctx, all(), "chat", "alice", "@lea")); !got["s-lea"] || got["s-host"] || got["s-old"] {
		t.Fatalf("a recruit sees only its own conversations, got %v", got)
	}
	if got := h.daemon.filterByIdentity(ctx, all(), "chat", "alice", "nobody"); len(got) != 0 {
		t.Fatalf("an unknown identity lists nothing, got %v", got)
	}
	if got := h.daemon.filterByIdentity(ctx, all(), "chat", "bob", "lea"); len(got) != 0 {
		t.Fatalf("someone else's recruit lists nothing, got %v", got)
	}
}
