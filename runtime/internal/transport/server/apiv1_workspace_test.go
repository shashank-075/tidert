package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1Workspace_InspectFilesGitAndForkPreserveUserRepoWorkdir(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Updates(map[string]any{
		"owner_scope": publicapi.OperatorScope,
		"agents":      `["shop"]`,
	})
	serverAuth := map[string]string{"Authorization": "Bearer " + sk}

	// Non-allow_workdir token cannot access /v1/workspace
	rec, restrictedMint := x.do(t, "POST", "/v1/users/restricted-dev/token", serverAuth, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint restricted: %d %v", rec.Code, restrictedMint)
	}
	restrictedAuth := map[string]string{"Authorization": "Bearer " + restrictedMint["token"].(string)}
	rec, meRestricted := x.do(t, "GET", "/v1/me", restrictedAuth, "")
	if rec.Code != http.StatusOK || meRestricted["allow_workdir"] == true {
		t.Fatalf("expected restricted token to omit allow_workdir: %d %v", rec.Code, meRestricted)
	}

	parentDir := t.TempDir()
	repoDir := filepath.Join(parentDir, "demo-repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git", "refs", "heads", "feat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "HEAD"), []byte("ref: refs/heads/feat/v1-studio\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "refs", "heads", "feat/v1-studio"), []byte("a1b2c3d4e5f60718293a4b5c6d7e8f9012345678\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "package.json"), []byte(`{"name":"demo-repo"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "src", "index.ts"), []byte("export const version = '1.0.0'\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec, forbidden := x.do(t, "GET", "/v1/workspace?workdir="+url.QueryEscape(repoDir), restrictedAuth, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-allow_workdir token, got %d: %v", rec.Code, forbidden)
	}

	// Mint local IDE operator token with allow_workdir=true
	rec, ideMint := x.do(t, "POST", "/v1/users/local-dev/token", serverAuth, `{"allow_workdir":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint allow_workdir: %d %v", rec.Code, ideMint)
	}
	ideAuth := map[string]string{"Authorization": "Bearer " + ideMint["token"].(string)}

	rec, meIDE := x.do(t, "GET", "/v1/me", ideAuth, "")
	if rec.Code != http.StatusOK || meIDE["allow_workdir"] != true {
		t.Fatalf("expected allow_workdir=true on /v1/me, got %d %v", rec.Code, meIDE)
	}

	// Browse parent folder and verify demo-repo is detected as Git + code project
	rec, parentInspect := x.do(t, "GET", "/v1/workspace?workdir="+url.QueryEscape(parentDir), ideAuth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect parent: %d %v", rec.Code, parentInspect)
	}
	rawDirs, _ := parentInspect["directories"].([]any)
	if len(rawDirs) != 1 {
		t.Fatalf("expected 1 child directory, got %v", parentInspect["directories"])
	}
	dirEntry, _ := rawDirs[0].(map[string]any)
	if dirEntry["name"] != "demo-repo" || dirEntry["is_git_repo"] != true || dirEntry["is_project"] != true {
		t.Fatalf("unexpected child directory entry: %v", dirEntry)
	}

	// Inspect repoDir and check Git branch + HEAD short SHA
	rec, repoInspect := x.do(t, "GET", "/v1/workspace?workdir="+url.QueryEscape(repoDir), ideAuth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect repo: %d %v", rec.Code, repoInspect)
	}
	gitInfo, _ := repoInspect["git"].(map[string]any)
	if gitInfo == nil || gitInfo["is_repo"] != true || gitInfo["branch"] != "feat/v1-studio" || gitInfo["head"] != "a1b2c3d" {
		t.Fatalf("unexpected git info: %v", repoInspect["git"])
	}

	// List files before any conversation exists
	rec, wsFiles := x.do(t, "GET", "/v1/workspace/files?workdir="+url.QueryEscape(repoDir), ideAuth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("workspace files: %d %v", rec.Code, wsFiles)
	}
	fileRows, _ := wsFiles["data"].([]any)
	if len(fileRows) != 2 {
		t.Fatalf("expected 2 workspace files, got %d: %v", len(fileRows), wsFiles)
	}

	// Read file content before any conversation exists, and reject traversal
	rec, fileContent := x.do(t, "GET", "/v1/workspace/files/content?workdir="+url.QueryEscape(repoDir)+"&path=src/index.ts", ideAuth, "")
	if rec.Code != http.StatusOK || fileContent["content"] != "export const version = '1.0.0'\n" {
		t.Fatalf("workspace file content: %d %v", rec.Code, fileContent)
	}
	rec, _ = x.do(t, "GET", "/v1/workspace/files/content?workdir="+url.QueryEscape(repoDir)+"&path=../outside.txt", ideAuth, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on traversal path, got %d", rec.Code)
	}

	// Verify rich messages expose numeric seq and fork preserves user repoDir without copying into ~/.tide/workdirs
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "local-dev")
	owner := embedUserPrefix + u.ID
	sid := "conv-repo-fork-01"
	ctx := context.Background()
	if _, err := bus.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "shop", UserID: owner,
		Meta: &sessionstore.MetaPayload{Title: "Repo work", Workdir: repoDir},
	}); err != nil {
		t.Fatal(err)
	}
	u1Seq, err := bus.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventUserMessage, SessionID: sid, AppID: "shop", UserID: owner,
		Message: &sessionstore.MessagePayload{Role: "user", Content: "First prompt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bus.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventAssistantMessage, SessionID: sid, AppID: "shop", UserID: owner,
		Message: &sessionstore.MessagePayload{Role: "assistant", Content: "First reply"},
	}); err != nil {
		t.Fatal(err)
	}
	u2Seq, err := bus.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventUserMessage, SessionID: sid, AppID: "shop", UserID: owner,
		Message: &sessionstore.MessagePayload{Role: "user", Content: "Second prompt to edit"},
	})
	if err != nil {
		t.Fatal(err)
	}

	rec, richRes := x.do(t, "GET", "/v1/conversations/"+sid+"/messages?include=parts", ideAuth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("rich messages: %d %v", rec.Code, richRes)
	}
	richMsgs, _ := richRes["data"].([]any)
	if len(richMsgs) != 3 {
		t.Fatalf("expected 3 rich messages, got %d", len(richMsgs))
	}
	firstMsg, _ := richMsgs[0].(map[string]any)
	if uint64(firstMsg["seq"].(float64)) != u1Seq {
		t.Fatalf("expected numeric seq=%d on first rich message, got %v", u1Seq, firstMsg["seq"])
	}
	thirdMsg, _ := richMsgs[2].(map[string]any)
	if uint64(thirdMsg["seq"].(float64)) != u2Seq {
		t.Fatalf("expected numeric seq=%d on third rich message, got %v", u2Seq, thirdMsg["seq"])
	}

	// Verify GET /v1/conversations/{id} exposes workdir + git info for allow_workdir callers
	rec, convView := x.do(t, "GET", "/v1/conversations/"+sid, ideAuth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get conversation: %d %v", rec.Code, convView)
	}
	convGit, _ := convView["git"].(map[string]any)
	if convGit == nil || convGit["branch"] != "feat/v1-studio" || convGit["head"] != "a1b2c3d" {
		t.Fatalf("expected git branch on conversation view, got %v", convView["git"])
	}
}

func TestAPI_ForkSession_PreservesExplicitUserRepositoryWorkdir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := newAPIHarness(t)
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sid := "repo-session-01"
	if _, err := h.bus.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "app-1", UserID: "user-A",
		Meta: &sessionstore.MetaPayload{Title: "Repo coding", Workdir: repoDir},
	}); err != nil {
		t.Fatal(err)
	}
	seedConversation(t, h, sid, 2)

	code, body := h.do(t, "POST", "/api/apps/app-1/sessions/"+sid+"/fork?before_seq=4", "user-A", `{}`)
	if code != http.StatusCreated {
		t.Fatalf("fork: %d %s", code, body)
	}
	var forked map[string]any
	decodeBody(t, body, &forked)
	newSid := forked["new_session_id"].(string)

	st, err := h.bus.State(newSid)
	if err != nil {
		t.Fatal(err)
	}
	snap := st.Snapshot()
	canonRepo, _ := filepath.EvalSymlinks(repoDir)
	if canonRepo == "" {
		canonRepo = repoDir
	}
	if snap.Workdir != repoDir && snap.Workdir != canonRepo {
		t.Fatalf("expected explicit user repo workdir %q to be preserved across fork, got %q", canonRepo, snap.Workdir)
	}
	msgs := sessionstore.ClientMessages(snap.Messages)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages before seq 4 (turn 1 only), got %d", len(msgs))
	}
}

func TestV1Workspace_AHiddenDirectoryIsNeverAWorkingDirectory(t *testing.T) {
	x := newV1Harness(t)
	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Updates(map[string]any{
		"owner_scope": publicapi.OperatorScope,
		"agents":      `["shop"]`,
	})
	rec, minted := x.do(t, "POST", "/v1/users/local-dev/token", map[string]string{"Authorization": "Bearer " + sk}, `{"allow_workdir":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint: %d %v", rec.Code, minted)
	}
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}

	home := t.TempDir()
	ssh := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(ssh, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ssh, "id_ed25519"), []byte("PRIVATE KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "keys")
	if err := os.Symlink(ssh, link); err != nil {
		t.Fatal(err)
	}
	for _, wd := range []string{ssh, link} {
		for _, path := range []string{"/v1/workspace?workdir=" + url.QueryEscape(wd), "/v1/workspace/files/content?workdir=" + url.QueryEscape(wd) + "&path=id_ed25519"} {
			rec, out := x.do(t, "GET", path, auth, "")
			if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "PRIVATE KEY") {
				t.Fatalf("%s opened a hidden directory: %d %v", path, rec.Code, out)
			}
		}
		if rec, out := x.do(t, "POST", "/v1/workspace/git-init", auth, `{"workdir":"`+filepath.ToSlash(wd)+`"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("git-init opened a hidden directory: %d %v", rec.Code, out)
		}
	}
	if rec, out := x.do(t, "GET", "/v1/workspace?workdir="+url.QueryEscape(home), auth, ""); rec.Code != http.StatusOK {
		t.Fatalf("a plain directory was refused: %d %v", rec.Code, out)
	}
}

func TestV1Workspace_GitInitCreatesRepositoryIdempotently(t *testing.T) {
	x := newV1Harness(t)
	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Updates(map[string]any{
		"owner_scope": publicapi.OperatorScope,
		"agents":      `["shop"]`,
	})
	serverAuth := map[string]string{"Authorization": "Bearer " + sk}

	rec, ideMint := x.do(t, "POST", "/v1/users/local-dev/token", serverAuth, `{"allow_workdir":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint allow_workdir: %d %v", rec.Code, ideMint)
	}
	ideAuth := map[string]string{"Authorization": "Bearer " + ideMint["token"].(string)}

	plainDir := filepath.Join(t.TempDir(), "fresh-project")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rec, before := x.do(t, "GET", "/v1/workspace?workdir="+url.QueryEscape(plainDir), ideAuth, "")
	if rec.Code != http.StatusOK || before["git"] != nil {
		t.Fatalf("expected plain folder without git info, got %d %v", rec.Code, before)
	}

	rec, initOut := x.do(t, "POST", "/v1/workspace/git-init", ideAuth, `{"workdir":`+`"`+filepath.ToSlash(plainDir)+`"}`)
	if rec.Code != http.StatusCreated || initOut["initialized"] != true {
		t.Fatalf("expected 201 initialized=true, got %d %v", rec.Code, initOut)
	}
	gitMap, _ := initOut["git"].(map[string]any)
	if gitMap == nil || gitMap["is_repo"] != true {
		t.Fatalf("expected git.is_repo=true after init, got %v", initOut)
	}

	rec, againOut := x.do(t, "POST", "/v1/workspace/git-init", ideAuth, `{"workdir":`+`"`+filepath.ToSlash(plainDir)+`"}`)
	if rec.Code != http.StatusOK || againOut["initialized"] != false {
		t.Fatalf("expected 200 initialized=false on repeat call, got %d %v", rec.Code, againOut)
	}
}
