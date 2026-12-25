package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/workdir"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

// Module exposes the Connector Hub's tools to the runtime as a native module,
// delegating list + execution to the Hub (which owns OAuth, gating and file
// staging). It also bridges files to/from the session workspace so bytes never
// pass through the LLM: a tool result carrying a file handle is materialized
// into the workdir, and a `file_path` argument is uploaded to the Hub first.
type Module struct {
	client *Client
}

func NewModule(c *Client) *Module { return &Module{client: c} }

var Guard func(ctx context.Context, id tool.Identity, name string, args map[string]any) (deny string, release func())

// Compile-time guarantee the module satisfies the runtime's module interface.
var _ domainmodule.Module = (*Module)(nil)

func (m *Module) Manifest() domainmodule.Manifest {
	return domainmodule.Manifest{ID: ModuleID, Description: "Connectors"}
}
func (m *Module) Init(ctx context.Context, cfg map[string]any) error { return nil }
func (m *Module) Start(ctx context.Context) error                    { return nil }
func (m *Module) Stop(ctx context.Context) error                     { return nil }

// LiveTools returns the tools usable for the acting (user, app) — the Hub has
// already applied the associated∩connected gate, so the runtime shows the agent
// exactly what it may call. Without identity (no session), returns nothing.
func (m *Module) LiveTools(ctx context.Context) []tool.Spec {
	if m.client == nil {
		return nil // Hub not configured: module is known for compilation, but exposes no live tools.
	}
	id, ok := tool.IdentityFromContext(ctx)
	if !ok || id.UserID == "" || id.AppID == "" {
		return nil
	}
	items, err := m.client.ListTools(ctx, id.UserID, id.AppID)
	if err != nil {
		return nil
	}
	specs := make([]tool.Spec, 0, len(items))
	for _, it := range items {
		specs = append(specs, SpecFor(it))
	}
	return specs
}

// Invoke runs a connector tool on the Hub for the acting identity, bridging files
// both ways through the session workspace.
func (m *Module) Invoke(ctx context.Context, toolName string, params []byte) (tool.Result, error) {
	if m.client == nil {
		return tool.Result{Success: false, Error: "connectors are not configured on this server"}, nil
	}
	id, _ := tool.IdentityFromContext(ctx)
	if id.UserID == "" {
		return tool.Result{Success: false, Error: "no user identity"}, nil
	}

	var args map[string]any
	if len(params) > 0 {
		_ = json.Unmarshal(params, &args)
	}
	if args == nil {
		args = map[string]any{}
	}

	// OUTBOUND file: an agent gives a workspace path; upload it to the Hub and
	// swap in the file_id, so the tool receives a handle, not bytes.
	if err := m.uploadPathArg(ctx, id.UserID, args); err != nil {
		return tool.Result{Success: false, Error: err.Error()}, nil
	}
	// OUTBOUND attachments: same contract for each file in an attachments[] array
	// (e.g. email attachments) — stage each file_path into a file_id.
	if err := m.stageAttachmentPaths(ctx, id.UserID, args); err != nil {
		return tool.Result{Success: false, Error: err.Error()}, nil
	}

	// The runtime may route either the bare action or the full FQN; the Hub
	// knows tools by their bare name (e.g. gmail.search_messages).
	hubName := HubName(toolName)

	var release func()
	if Guard != nil {
		deny, rel := Guard(ctx, id, hubName, args)
		if deny != "" {
			return tool.Result{Success: false, Error: deny}, nil
		}
		release = rel
	}
	res, err := m.client.CallTool(ctx, id.UserID, id.AppID, hubName, args)
	if err != nil {
		if release != nil {
			release()
		}
		return tool.Result{Success: false, Error: err.Error()}, nil
	}
	if !res.OK {
		if release != nil {
			release()
		}
		return tool.Result{Success: false, Error: rewriteFileError(res.Error)}, nil
	}

	// INBOUND file: if the tool returned a file handle, materialize it into the
	// workspace and hand the agent a compact result instead of the handle.
	if out, handled := m.materializeFile(ctx, id.UserID, res.Data); handled {
		return tool.Result{Success: true, Data: out}, nil
	}

	var data any
	if len(res.Data) > 0 {
		_ = json.Unmarshal(res.Data, &data)
	}
	return tool.Result{Success: true, Data: data}, nil
}

// uploadPathArg turns the agent-facing file_path (a workspace file) into a Hub
// file_id, so the tool receives a staged handle and bytes never touch the LLM.
// Generic across every connector: it keys only on the uniform file contract
// (file_path in → file_id), never on a specific connector. No-op when the call
// carries no file.
func (m *Module) uploadPathArg(ctx context.Context, userID string, args map[string]any) error {
	rel := stringArg(args, "file_path")
	// The lenient filename-fallback (models sometimes put the workspace path in
	// "filename") must NEVER fire when the call already carries a remote file_id
	// — that means a reference to a REMOTE object (a Drive file to download, move,
	// export…), not a workspace file to upload. Only tools that accept file bytes
	// get a file_path (see bridgeFileParams), and those never carry a file_id.
	if rel == "" && stringArg(args, "file_id") == "" {
		if fn := stringArg(args, "filename"); fn != "" {
			if abs, err := m.resolveInWorkdir(ctx, fn); err == nil {
				if fi, statErr := os.Stat(abs); statErr == nil && !fi.IsDir() {
					rel = fn
				}
			}
		}
	}
	if rel == "" {
		return nil
	}
	abs, err := m.resolveInWorkdir(ctx, rel)
	if err != nil {
		return err
	}
	f, err := os.Open(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("file_path %q was not found in the workspace — pass the path of a file that exists here (one you created or downloaded)", rel)
		}
		return fmt.Errorf("open %s: %w", rel, err)
	}
	defer f.Close()
	handle, err := m.client.UploadFile(ctx, userID, filepath.Base(abs), "", f)
	if err != nil {
		return err
	}
	delete(args, "file_path")
	args["file_id"] = handle.ID
	if _, hasName := args["filename"]; !hasName {
		args["filename"] = handle.Filename
	}
	return nil
}

// stageAttachmentPaths uploads any attachments[].file_path (a workspace file) to
// the Hub and swaps in a file_id, so a tool with an attachments[] array (e.g.
// email send/reply/forward) can attach real workspace files. Generic: keys only
// on the uniform file_path field, never on a specific connector. No-op when the
// call carries no attachments array.
func (m *Module) stageAttachmentPaths(ctx context.Context, userID string, args map[string]any) error {
	raw, ok := args["attachments"].([]any)
	if !ok {
		return nil
	}
	for _, el := range raw {
		item, ok := el.(map[string]any)
		if !ok {
			continue
		}
		rel := stringArg(item, "file_path")
		if rel == "" {
			continue // already a file_id / drive id / content_b64 — leave it
		}
		abs, err := m.resolveInWorkdir(ctx, rel)
		if err != nil {
			return err
		}
		f, err := os.Open(abs)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("attachment file_path %q was not found in the workspace — pass the path of a file that exists here", rel)
			}
			return fmt.Errorf("open attachment %s: %w", rel, err)
		}
		handle, upErr := m.client.UploadFile(ctx, userID, filepath.Base(abs), "", f)
		f.Close()
		if upErr != nil {
			return upErr
		}
		delete(item, "file_path")
		item["file_id"] = handle.ID
		if _, has := item["filename"]; !has {
			item["filename"] = handle.Filename
		}
	}
	return nil
}

func stringArg(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return strings.TrimSpace(s)
}

// rewriteFileError translates a Hub file-transport error (mentioning the
// file_id / content_b64 handles the agent never sees) into file_path guidance,
// so the agent self-corrects. Generic: matches the shared file contract, never a
// specific connector.
func rewriteFileError(msg string) string {
	if strings.Contains(msg, "content_b64") || strings.Contains(msg, "file_id") {
		return "no file was provided — set file_path to a workspace-relative path of the file to send"
	}
	return msg
}

// fileEnvelope is the shape a file-returning tool produces: {file:{...}}.
type fileEnvelope struct {
	OK   bool       `json:"ok"`
	File FileHandle `json:"file"`
}

// materializeFile downloads a returned file handle into the workspace. Returns
// (compactResult, true) when it handled a file, else (nil, false).
func (m *Module) materializeFile(ctx context.Context, userID string, data json.RawMessage) (any, bool) {
	var env fileEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.File.ID == "" {
		return nil, false
	}
	dest, err := m.resolveInWorkdir(ctx, env.File.Filename)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, true
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, true
	}
	f, err := os.Create(dest)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, true
	}
	defer f.Close()
	if err := m.client.DownloadFile(ctx, userID, env.File.ID, f); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, true
	}
	return map[string]any{
		"ok":       true,
		"saved_to": filepath.Base(dest),
		"filename": env.File.Filename,
		"mime":     env.File.Mime,
		"size":     env.File.Size,
	}, true
}

// resolveInWorkdir maps a (relative) path into the session workspace, refusing
// to escape it. Requires a workdir on the context.
func (m *Module) resolveInWorkdir(ctx context.Context, rel string) (string, error) {
	pp, ok := workdir.PathPolicyFromContext(ctx)
	if !ok || !pp.HasWorkdir() {
		return "", fmt.Errorf("no workspace available for this session")
	}
	clean := strings.TrimPrefix(filepath.Clean("/"+strings.TrimSpace(rel)), "/")
	if clean == "" {
		return "", fmt.Errorf("path escapes the workspace")
	}
	abs, err := workdir.NewPolicy(workdir.Options{Root: pp.Root()}).Enforce(clean)
	if err != nil {
		return "", fmt.Errorf("path escapes the workspace")
	}
	return abs, nil
}
