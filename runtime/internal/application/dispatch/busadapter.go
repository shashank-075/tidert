package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/domain/ports"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

type BlobPutter interface {
	Put(ctx context.Context, mime string, r io.Reader) (sessionstore.BlobRef, error)
}

type BusAdapter struct {
	Bus ports.ServiceBus

	Pipelines PipelineSource

	NowFn func() time.Time

	Blobs BlobPutter

	FileChangeNotifier tool.FileChangeNotifier

	ModuleConfigs ModuleConfigSource

	ModuleConstraints ModuleConstraintSource

	// UserAuth gives the token of the calling user to a server that takes one
	// (MCP), wherever the module runs. nil: no server takes user tokens.
	UserAuth service.AuthResolver

	Embedder pkgmodule.Embedder
	Reranker pkgmodule.Reranker

	// Progress shows how far a call has gone, for the modules of this process.
	Progress func(sessionID, appID, userID, callID, tool string, p pkgmodule.Progress)

	EventBus ports.EventBus

	AppsRoot string

	AppReloader tool.AppReloader

	// ConnectorAppFor picks the app a connector call is made for (the Hub gates by
	// user+app). nil keeps the session's own app.
	ConnectorAppFor func(ctx context.Context, sessionID, appID, userID, action string) string

	// AfterSuccess may return a note appended to a successful tool result, for the agent to read.
	AfterSuccess func(ctx context.Context, call harness.ToolInvocation, moduleID, action string) string
}

type ModuleConfigSource interface {
	ModuleConfig(appID, userID, moduleID string) map[string]any
}

type ModuleConstraintSource interface {
	ModuleConstraints(appID, moduleID string) map[string]any
}

var legacyWorkspaceFileTools = map[string]bool{
	"read": true, "write": true, "edit": true, "multi_edit": true,
	"glob": true, "grep": true, "delete": true,
}

func aliasLegacyToolModule(moduleID, action string) string {
	if moduleID == "workspace" && legacyWorkspaceFileTools[action] {
		return "filesystem"
	}
	return moduleID
}

func aliasMCPTool(moduleID, action string) (string, string) {
	if strings.HasPrefix(moduleID, "mcp_") {
		return "mcp", moduleID + "__" + action
	}
	return moduleID, action
}

func (a *BusAdapter) callBus(ctx context.Context, appID, moduleID, actionName string, raw []byte) (tool.Result, error) {
	terminal := func(ctx context.Context) (tool.Result, error) {
		if id, ok := tool.IdentityFromContext(ctx); ok && a.UserAuth != nil && moduleID == mcpModuleID && id.UserID != "" {
			ac, challenge, err := a.UserAuth.ResolveAuth(ctx, id.UserID, id.AppID, moduleID, actionName)
			switch {
			case err != nil:
				return tool.Result{Success: false, Error: "auth resolution failed: " + err.Error()}, nil
			case challenge != nil:
				return challenge.Result(), nil
			case ac != nil:
				ctx = pkgmodule.WithAuthContext(ctx, ac.Module())
			}
		}
		return a.Bus.Call(ctx, moduleID, actionName, raw)
	}
	if a.Pipelines != nil {
		if p := a.Pipelines.PipelineFor(appID, moduleID); p != nil {
			return p.Run(ctx, raw, terminal)
		}
	}
	return terminal(ctx)
}

const (
	connectorModuleID = "connector"
	mcpModuleID       = "mcp"
)

func NewBusAdapter(bus ports.ServiceBus) *BusAdapter {
	if bus == nil {
		return nil
	}
	return &BusAdapter{Bus: bus}
}

func (a *BusAdapter) Dispatch(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	start := a.now()

	moduleID, actionName, ok := splitFQN(call.Name)
	if !ok {
		return errored(call.Name, "tool name must be of the form 'module.action'", start, a.now())
	}
	moduleID = aliasLegacyToolModule(moduleID, actionName)
	moduleID, actionName = aliasMCPTool(moduleID, actionName)

	raw, err := json.Marshal(call.Args)
	if err != nil {
		return errored(call.Name, "marshal args: "+err.Error(), start, a.now())
	}

	if a.Bus == nil {
		return errored(call.Name, "service bus is nil", start, a.now())
	}

	if a.ModuleConstraints != nil {
		if cs := a.ModuleConstraints.ModuleConstraints(call.AppID, moduleID); len(cs) > 0 {
			if err := pkgmodule.CheckCallConstraints(ctx, cs, moduleID, actionName, raw); err != nil {
				return errored(call.Name, err.Error(), start, a.now())
			}
		}
	}

	identityApp := call.AppID
	if moduleID == connectorModuleID && a.ConnectorAppFor != nil {
		if picked := a.ConnectorAppFor(ctx, call.SessionID, call.AppID, call.UserID, actionName); picked != "" {
			identityApp = picked
		}
	}
	ctx = pkgmodule.WithCallID(ctx, call.CallID)
	ctx = tool.WithIdentity(ctx, tool.Identity{
		AppID: identityApp, SessionID: call.SessionID, UserID: call.UserID,
		AgentID: call.AgentID, ModuleID: moduleID, ToolName: actionName,
	})

	if a.ModuleConfigs != nil {
		if cfg := a.ModuleConfigs.ModuleConfig(call.AppID, call.UserID, moduleID); len(cfg) > 0 {
			ctx = pkgmodule.WithModuleConfig(ctx, cfg)
		}
	}
	if a.AppsRoot != "" && call.AppID != "" {
		ctx = pkgmodule.WithAppDir(ctx, filepath.Join(a.AppsRoot, call.AppID))
	}
	if a.Embedder != nil {
		ctx = pkgmodule.WithEmbedder(ctx, a.Embedder)
	}
	if a.Reranker != nil {
		ctx = pkgmodule.WithReranker(ctx, a.Reranker)
	}

	if a.Progress != nil && call.SessionID != "" && call.CallID != "" {
		ctx = pkgmodule.WithProgress(ctx, func(p pkgmodule.Progress) {
			a.Progress(call.SessionID, call.AppID, call.UserID, call.CallID, call.Name, p)
		})
	}

	if a.FileChangeNotifier != nil {
		ctx = tool.WithFileChangeNotifier(ctx, a.FileChangeNotifier)
	}

	if a.EventBus != nil {
		ctx = tool.WithEventBus(ctx, a.EventBus)
	}

	if a.AppReloader != nil {
		ctx = tool.WithAppReloader(ctx, a.AppReloader)
	}

	res, busErr := a.callBus(ctx, call.AppID, moduleID, actionName, raw)
	for fixes := 0; fixes < 3 && (busErr != nil || !res.Success); fixes++ {
		msg := res.Error
		if busErr != nil {
			msg = busErr.Error() + " " + msg
		}
		if !strings.Contains(msg, "cannot unmarshal") || !fixArgType(call.Args, msg) {
			break
		}
		fixed, err := json.Marshal(call.Args)
		if err != nil {
			break
		}
		res, busErr = a.callBus(ctx, call.AppID, moduleID, actionName, fixed)
	}
	end := a.now()

	if busErr != nil {
		msg := busErr.Error()
		if res.Error != "" && !strings.Contains(msg, res.Error) {
			msg = msg + ": " + res.Error
		}
		return errored(call.Name, msg, start, end)
	}

	if !res.Success {
		errMsg := res.Error
		if errMsg == "" {
			errMsg = "tool reported failure without error message"
		}
		return harness.ToolOutcome{
			Status:     "errored",
			Error:      "tool=" + call.Name + ": " + errMsg,
			Parts:      a.partsFromResult(ctx, res),
			DurationMs: end.Sub(start).Milliseconds(),
			Diff:       res.Diff,
			Metadata:   res.Metadata,
		}
	}

	parts := a.partsFromResult(ctx, res)
	if a.AfterSuccess != nil {
		if note := a.AfterSuccess(WithCallStart(ctx, start), call, moduleID, actionName); note != "" {
			parts = append(parts, sessionstore.MessagePart{Type: sessionstore.PartTypeText, Text: note})
		}
	}
	files, lost := a.storeFiles(ctx, res.Files)
	return harness.ToolOutcome{
		Status:     "completed",
		Parts:      append(parts, lost...),
		Files:      files,
		DurationMs: end.Sub(start).Milliseconds(),
		Diff:       res.Diff,
		Metadata:   res.Metadata,
	}
}

func splitFQN(name string) (module, action string, ok bool) {
	dot := strings.IndexByte(name, '.')
	if dot <= 0 || dot == len(name)-1 {
		return "", "", false
	}
	return name[:dot], name[dot+1:], true
}

func errored(toolName, msg string, start, end time.Time) harness.ToolOutcome {
	return harness.ToolOutcome{
		Status:     "errored",
		Error:      "tool=" + toolName + ": " + msg,
		DurationMs: end.Sub(start).Milliseconds(),
	}
}

func (a *BusAdapter) partsFromResult(ctx context.Context, res tool.Result) []sessionstore.MessagePart {
	if len(res.OutputParts) == 0 {
		return []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: renderData(res.Data)}}
	}
	textPart := func(s string) sessionstore.MessagePart {
		return sessionstore.MessagePart{Type: sessionstore.PartTypeText, Text: s}
	}
	out := make([]sessionstore.MessagePart, 0, len(res.OutputParts))
	for _, op := range res.OutputParts {
		switch op.Kind {
		case tool.OutputText, "":
			if op.Text != "" {
				out = append(out, textPart(op.Text))
			}
		case tool.OutputImage, tool.OutputAudio, tool.OutputVideo, tool.OutputFile:
			if a.Blobs == nil || len(op.Bytes) == 0 {
				out = append(out, textPart(fmt.Sprintf("[%s %q (%d bytes) — not viewable here]", op.Kind, op.Name, len(op.Bytes))))
				continue
			}
			ref, err := a.Blobs.Put(ctx, op.Mime, bytes.NewReader(op.Bytes))
			if err != nil {
				out = append(out, textPart(fmt.Sprintf("[%s %q — could not be stored: %v]", op.Kind, op.Name, err)))
				continue
			}
			out = append(out, sessionstore.MessagePart{Type: blobPartType(op.Kind), Blob: &ref})
		default:
			if op.Text != "" {
				out = append(out, textPart(op.Text))
			}
		}
	}
	if len(out) == 0 {
		out = append(out, textPart(renderData(res.Data)))
	}
	return out
}

// storeFiles keeps the files a tool gives to the user. The model is told of one that could not be kept.
func (a *BusAdapter) storeFiles(ctx context.Context, files []tool.File) (kept []sessionstore.BlobRef, lost []sessionstore.MessagePart) {
	for _, f := range files {
		err := errors.New("this runtime stores no file")
		if a.Blobs != nil {
			var ref sessionstore.BlobRef
			if ref, err = a.Blobs.Put(ctx, f.MIME, bytes.NewReader(f.Bytes)); err == nil {
				ref.Name = f.Name
				kept = append(kept, ref)
				continue
			}
		}
		lost = append(lost, sessionstore.MessagePart{Type: sessionstore.PartTypeText, Text: fmt.Sprintf("[%q was not given to the user: %v]", f.Name, err)})
	}
	return kept, lost
}

func blobPartType(kind string) string {
	switch kind {
	case tool.OutputImage:
		return sessionstore.PartTypeImage
	case tool.OutputAudio:
		return sessionstore.PartTypeAudio
	case tool.OutputVideo:
		return sessionstore.PartTypeVideo
	default:
		return sessionstore.PartTypeFile
	}
}

func renderData(data any) string {
	if data == nil {
		return ""
	}
	switch v := data.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	}
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", data)
	}
	return string(b)
}

func (a *BusAdapter) now() time.Time {
	if a == nil || a.NowFn == nil {
		return time.Now()
	}
	return a.NowFn()
}

var _ harness.ToolDispatcher = (*BusAdapter)(nil)
