package meta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

type AppCaller interface {
	Call(ctx context.Context, callerAppID, calledAppID, prompt, userID string) (string, error)
}

const runParallelMaxActions = 256

type ctxKey int

const parallelDepthKey ctxKey = iota

const maxParallelDepth = 1

func parallelDepth(ctx context.Context) int {
	d, _ := ctx.Value(parallelDepthKey).(int)
	return d
}

var parallelWrapperKeys = []string{"tasks", "actions", "calls", "tools", "invocations", "steps", "items", llm.ArgsArrayKey}

func extractParallelActions(args map[string]any) []any {
	if args == nil {
		return nil
	}
	for _, k := range parallelWrapperKeys {
		if arr, ok := asActionArray(args[k]); ok {
			return arr
		}
	}
	for _, v := range args {
		if arr, ok := asActionArray(v); ok {
			if obj, ok := arr[0].(map[string]any); ok && parallelToolName(obj) != "" {
				return arr
			}
		}
	}
	if len(args) == 1 {
		for _, v := range args {
			if arr, ok := asActionArray(v); ok {
				return arr
			}
		}
	}
	return nil
}

func asActionArray(v any) ([]any, bool) {
	switch t := v.(type) {
	case []any:
		return t, len(t) > 0
	case string:
		s := strings.TrimSpace(t)
		if strings.HasPrefix(s, "[") {
			var arr []any
			if json.Unmarshal([]byte(s), &arr) == nil && len(arr) > 0 {
				return arr, true
			}
		}
	}
	return nil, false
}

func parallelToolName(obj map[string]any) string {
	for _, k := range []string{"tool", "name", "action", "tool_name"} {
		if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func parallelArgs(obj map[string]any) any {
	for _, k := range []string{"args", "params", "arguments", "input", "parameters"} {
		if v, ok := obj[k]; ok {
			return v
		}
	}
	return nil
}

func (m *MetaDispatcher) handleRunParallel(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if parallelDepth(ctx) >= maxParallelDepth {
		return errored("run_parallel: nested run_parallel is not allowed; flatten the actions into a single call")
	}

	raw := extractParallelActions(call.Args)
	if len(raw) == 0 {
		return errored(`run_parallel: provide a non-empty list of {tool, args}, e.g. {"tasks":[{"tool":"filesystem.read","args":{"path":"a.go"}}]} (a bare array also works)`)
	}
	if len(raw) > runParallelMaxActions {
		return errored(fmt.Sprintf("run_parallel: too many actions (%d > %d)", len(raw), runParallelMaxActions))
	}

	n := len(raw)
	names := make([]string, n)
	outcomes := make([]runtime.ToolOutcome, n)
	filled := make([]bool, n)

	type childResult struct {
		idx     int
		outcome runtime.ToolOutcome
	}
	resCh := make(chan childResult, n)

	childCtx := context.WithValue(ctx, parallelDepthKey, parallelDepth(ctx)+1)

	launched := 0
	for i := range raw {
		obj, ok := raw[i].(map[string]any)
		if !ok {
			outcomes[i] = errored(fmt.Sprintf("run_parallel: item %d is not an object — expected {tool, args}", i))
			filled[i] = true
			continue
		}
		name := parallelToolName(obj)
		names[i] = name
		if name == "" {
			outcomes[i] = errored(fmt.Sprintf("run_parallel: item %d must name a tool (key \"tool\")", i))
			filled[i] = true
			continue
		}
		params, perr := coerceParams(parallelArgs(obj))
		if perr != nil {
			outcomes[i] = errored(fmt.Sprintf("run_parallel: item %d `args` is not valid JSON — %s", i, perr.Error()))
			filled[i] = true
			continue
		}
		launched++
		go func(i int, name string, params map[string]any) {
			defer func() {
				if r := recover(); r != nil {
					if m.Logger != nil {
						m.Logger.Error("run_parallel: action panicked",
							slog.String("action", name),
							slog.Any("panic", r),
							slog.String("stack", string(debug.Stack())))
					}
					resCh <- childResult{i, runtime.ToolOutcome{
						Status: "errored",
						Error:  fmt.Sprintf("run_parallel: action %q panicked: %v", name, r),
					}}
				}
			}()
			child := runtime.ToolInvocation{
				CallID:     fmt.Sprintf("%s:%d", call.CallID, i),
				Name:       ResolveAlias(Canonicalize(name)),
				Args:       params,
				AppID:      call.AppID,
				AgentID:    call.AgentID,
				UserID:     call.UserID,
				SessionID:  call.SessionID,
				AgentRunID: call.AgentRunID,
				UserJWT:    call.UserJWT,
			}
			if !strings.Contains(child.Name, ".") {
				if idx := m.resolveIndex(call); idx != nil {
					fqns := idx.FQNList()
					child.Name = toolname.QualifyBareName(child.Name, fqns)
					if !strings.Contains(child.Name, ".") {
						child.Name = toolname.ResolveMangled(child.Name, fqns)
					}
				}
			}
			if blocked := m.gateTarget(childCtx, child); blocked != nil {
				resCh <- childResult{i, *blocked}
				return
			}
			resCh <- childResult{i, m.Dispatch(childCtx, child)}
		}(i, name, params)
	}

	for got := 0; got < launched; {
		select {
		case r := <-resCh:
			outcomes[r.idx] = r.outcome
			filled[r.idx] = true
			got++
			if m.Progress != nil {
				m.Progress(ctx, sessionstore.Event{
					Type:          sessionstore.EventToolProgress,
					SessionID:     call.SessionID,
					AppID:         call.AppID,
					UserID:        call.UserID,
					CorrelationID: call.CallID,
					Tool: &sessionstore.ToolPayload{
						CallID:   fmt.Sprintf("%s:%d", call.CallID, r.idx),
						Name:     ResolveAlias(Canonicalize(names[r.idx])),
						Status:   r.outcome.Status,
						Error:    r.outcome.Error,
						Metadata: map[string]any{"index": r.idx, "total": n, "completed": got},
					},
				})
			}
		case <-childCtx.Done():
			for j := range outcomes {
				if !filled[j] {
					outcomes[j] = runtime.ToolOutcome{
						Status: "errored",
						Error:  "run_parallel: cancelled before completion: " + childCtx.Err().Error(),
					}
					filled[j] = true
				}
			}
			got = launched
		}
	}

	results := make([]map[string]any, n)
	var files []sessionstore.BlobRef
	for i := range outcomes {
		files = append(files, outcomes[i].Files...)
		results[i] = map[string]any{
			"name":   names[i],
			"status": outcomes[i].Status,
		}
		if outcomes[i].Error != "" {
			results[i]["error"] = outcomes[i].Error
		}
		var content string
		for _, p := range outcomes[i].Parts {
			content += p.Text
		}
		if content != "" {
			results[i]["content"] = content
		}
	}
	out := jsonOutcome(map[string]any{"results": results})
	out.Files = files
	return out
}

// handleRequestConnection shows a "connect <service>" card and waits: the
// person signs in through the provider's popup, the client links the connector
// to the agent being built, then resolves the card. Same wait as ask_user.
func (m *MetaDispatcher) handleRequestConnection(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	connector, _ := call.Args["connector"].(string)
	connector = strings.TrimSpace(connector)
	reason, _ := call.Args["reason"].(string)
	if connector == "" {
		return errored("request_connection: 'connector' is required (an id from catalog.search_connectors)")
	}
	if m.AskUser == nil {
		return errored("request_connection not wired (no AskUserBridge)")
	}
	if strings.TrimSpace(reason) == "" {
		reason = "Connect " + connector
	}
	reply, err := m.AskUser.Ask(ctx, AskUserRequest{
		SessionID:    call.SessionID,
		AppID:        call.AppID,
		UserID:       call.UserID,
		TurnID:       call.AgentRunID,
		Question:     reason,
		ResponseType: "connect",
		Connector:    connector,
	})
	if err != nil {
		return errored("request_connection: " + err.Error())
	}
	return jsonOutcome(map[string]any{"connector": connector, "result": reply})
}

var secretKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)

// handleRequestSecret shows a masked field for one app secret (an API key, a
// token) and waits. The client writes the value straight to the secret store
// of the agent being built; only whether it was saved comes back here.
func (m *MetaDispatcher) handleRequestSecret(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	key, _ := call.Args["key"].(string)
	key = strings.ToUpper(strings.TrimSpace(key))
	label, _ := call.Args["label"].(string)
	reason, _ := call.Args["reason"].(string)
	helpURL, _ := call.Args["help_url"].(string)
	if !secretKeyRe.MatchString(key) {
		return errored("request_secret: 'key' must be an UPPER_SNAKE_CASE name like STRIPE_API_KEY")
	}
	if m.AskUser == nil {
		return errored("request_secret not wired (no AskUserBridge)")
	}
	if strings.TrimSpace(label) == "" {
		label = key
	}
	reply, err := m.AskUser.Ask(ctx, AskUserRequest{
		SessionID:    call.SessionID,
		AppID:        call.AppID,
		UserID:       call.UserID,
		TurnID:       call.AgentRunID,
		Question:     strings.TrimSpace(reason),
		ResponseType: "secret",
		SecretKey:    key,
		Placeholder:  strings.TrimSpace(label),
		HelpURL:      strings.TrimSpace(helpURL),
	})
	if err != nil {
		return errored("request_secret: " + err.Error())
	}
	return jsonOutcome(map[string]any{"key": key, "result": reply})
}

func (m *MetaDispatcher) handleAskUser(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	question, _ := call.Args["question"].(string)
	if question == "" {
		return errored("ask_user: 'question' is required")
	}
	if m.AskUser == nil {
		return errored("ask_user not wired (no AskUserBridge)")
	}
	content, _ := call.Args["content"].(string)
	responseType, _ := call.Args["response_type"].(string)
	responseType = strings.ToLower(strings.TrimSpace(responseType))
	if responseType != "approval" && responseType != "plan" {
		responseType = "answer"
	}
	// A plan submission carries structured steps and is itself an approval:
	// the user approves it or asks for changes.
	steps := mapSliceArg(call.Args["steps"])
	timeout, _ := call.Args["timeout"].(float64)
	choices := stringSliceArg(call.Args["choices"])
	recommended, _ := call.Args["recommended"].(string)
	allowMultiple := boolArg(call.Args["allow_multiple"])
	form := normalizeAskUserForm(mapSliceArg(call.Args["form"]))
	allowCustom := true
	if _, ok := call.Args["allow_custom"]; ok {
		allowCustom = boolArg(call.Args["allow_custom"])
	}
	defaultAns, _ := call.Args["default"].(string)
	placeholder, _ := call.Args["placeholder"].(string)
	multiline := boolArg(call.Args["multiline"])
	minSelect, _ := call.Args["min_select"].(float64)
	maxSelect, _ := call.Args["max_select"].(float64)

	req := AskUserRequest{
		SessionID:     call.SessionID,
		AppID:         call.AppID,
		UserID:        call.UserID,
		TurnID:        call.AgentRunID,
		Question:      question,
		Content:       content,
		ResponseType:  responseType,
		Choices:       choices,
		Recommended:   recommended,
		AllowMultiple: allowMultiple,
		AllowCustom:   allowCustom,
		MinSelect:     int(minSelect),
		MaxSelect:     int(maxSelect),
		Default:       defaultAns,
		Placeholder:   placeholder,
		Multiline:     multiline,
		Form:          form,
		Steps:         steps,
		TimeoutSecs:   timeout,
		ApproveLabel:  buttonLabel(call.Args["approve_label"]),
		DenyLabel:     buttonLabel(call.Args["deny_label"]),
		AcceptFiles:   boolArg(call.Args["accept_files"]),
	}
	reply, err := m.AskUser.Ask(ctx, req)
	var settled AskUserOutcome
	if errors.As(err, &settled) {
		return jsonOutcome(map[string]any{"status": settled.Status, "question": question, "user_response": settled.Message})
	}
	if err != nil {
		return errored("ask_user: " + err.Error())
	}

	out := map[string]any{
		"status":        "answered",
		"question":      question,
		"raw_response":  coerceAskUserReply(req, reply),
		"user_response": formatAskUserResponse(req, reply),
	}
	if content != "" {
		out["content_was_edited"] = reply != "" && strings.TrimSpace(reply) != strings.TrimSpace(content)
		if reply != "" {
			out["edited_content"] = reply
		}
	}
	return jsonOutcome(out)
}

// buttonLabel keeps a button label short and on one line.
func buttonLabel(v any) string {
	s, _ := v.(string)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40])
	}
	return s
}

func formatAskUserResponse(req AskUserRequest, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(req.Form) > 0 {
		var fields map[string]any
		if err := json.Unmarshal([]byte(raw), &fields); err == nil && len(fields) > 0 {
			keys := make([]string, 0, len(fields))
			for k := range fields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var b strings.Builder
			b.WriteString("User submitted form:")
			for _, k := range keys {
				fmt.Fprintf(&b, "\n  - %s: %v", k, fields[k])
			}
			return b.String()
		}
	}
	if len(req.Choices) > 0 && strings.HasPrefix(raw, "[") {
		var picked []string
		if err := json.Unmarshal([]byte(raw), &picked); err == nil {
			if len(picked) == 1 {
				return picked[0]
			}
			return "User selected: " + strings.Join(picked, ", ")
		}
	}
	if len(req.Choices) > 0 && req.AllowMultiple {
		parts := strings.Split(raw, ",")
		picked := parts[:0]
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				picked = append(picked, s)
			}
		}
		if len(picked) > 1 {
			return "User selected: " + strings.Join(picked, ", ")
		}
	}
	return raw
}

func coerceAskUserReply(req AskUserRequest, raw string) string {
	if len(req.Form) == 0 {
		return raw
	}
	var vals map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &vals); err != nil || len(vals) == 0 {
		return raw
	}
	for _, f := range req.Form {
		name, _ := f["name"].(string)
		v, ok := vals[name]
		if name == "" || !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(fmt.Sprint(f["type"]))) {
		case "number", "float", "range", "rating":
			if n, ok := toFloat(v); ok {
				vals[name] = n
			}
		case "int", "integer":
			if n, ok := toFloat(v); ok {
				vals[name] = int64(n)
			}
		case "boolean", "bool", "confirm", "toggle":
			vals[name] = toBool(v)
		}
	}
	if b, err := json.Marshal(vals); err == nil {
		return string(b)
	}
	return raw
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "yes", "1", "on", "y":
			return true
		}
	}
	return false
}

func normalizeAskUserForm(form []map[string]any) []map[string]any {
	for i, f := range form {
		if f == nil {
			continue
		}
		name, _ := f["name"].(string)
		if strings.TrimSpace(name) == "" {
			if lbl, _ := f["label"].(string); strings.TrimSpace(lbl) != "" {
				name = slugify(lbl)
			}
			if name == "" {
				name = fmt.Sprintf("field%d", i+1)
			}
			f["name"] = name
		}
		t, _ := f["type"].(string)
		canon := canonFieldType(t)
		if canon == "" {
			if _, ok := f["options"]; ok {
				canon = "select"
			}
		}
		if canon != "" {
			f["type"] = canon
		}
		if opts, ok := f["options"]; ok {
			f["options"] = askOptionStrings(opts)
		}
		if lbl, ok := f["label"]; ok {
			if _, isText := lbl.(string); !isText {
				f["label"] = askOptionText(lbl)
			}
		}
	}
	return form
}

// askOptionStrings makes a field's options the list of texts every screen expects, whatever shape the
// model gave them in: {"url": …} or {"label", "value"} gives its value, a number its digits.
func askOptionStrings(v any) []string {
	list, ok := v.([]any)
	if !ok {
		if s := askOptionText(v); s != "" {
			return []string{s}
		}
		return []string{}
	}
	out := make([]string, 0, len(list))
	for _, it := range list {
		if s := askOptionText(it); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func askOptionText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64, int, int64, bool:
		return strings.TrimSpace(fmt.Sprint(x))
	case map[string]any:
		for _, k := range []string{"value", "url", "image_url", "image", "src", "link", "label", "name", "title"} {
			if s := askOptionText(x[k]); s != "" {
				return s
			}
		}
	}
	return ""
}

func canonFieldType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "text", "string", "str", "input", "line":
		return "text"
	case "textarea", "multiline", "text_area", "long_text", "longtext", "paragraph":
		return "textarea"
	case "number", "float", "double", "decimal":
		return "number"
	case "int", "integer":
		return "integer"
	case "bool", "boolean", "toggle", "confirm", "yesno", "yes_no":
		return "boolean"
	case "select", "choice", "dropdown", "enum", "picklist", "radio", "single":
		return "select"
	case "multiselect", "multi_select", "multi-select", "multichoice", "checkboxes", "tags", "multi":
		return "multiselect"
	case "date", "datetime", "day":
		return "date"
	case "time", "hour", "heure":
		return "time"
	case "phone", "tel", "telephone", "mobile", "whatsapp", "phone_number":
		return "phone"
	case "location", "address", "place", "position", "geo", "map", "adresse":
		return "location"
	case "hours", "opening_hours", "schedule", "horaires", "business_hours":
		return "hours"
	case "email", "mail":
		return "email"
	case "url", "link", "uri":
		return "url"
	case "password", "secret", "masked":
		return "password"
	case "range", "slider":
		return "range"
	case "rating", "stars", "score":
		return "rating"
	case "photo", "image", "image_choice", "photo_choice", "picture":
		return "photo"
	default:
		return ""
	}
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	pendingSep := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if pendingSep && b.Len() > 0 {
				b.WriteByte('_')
			}
			pendingSep = false
			b.WriteRune(r)
		} else {
			pendingSep = true
		}
	}
	return b.String()
}

func stringSliceArg(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return nil
		}
		if strings.HasPrefix(s, "[") {
			var arr []any
			if json.Unmarshal([]byte(s), &arr) == nil {
				return stringSliceArg(arr)
			}
		}
		return []string{s}
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			} else if e != nil {
				out = append(out, fmt.Sprintf("%v", e))
			}
		}
		return out
	}
	return nil
}

func boolArg(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(t))
		return b
	}
	return false
}

func mapSliceArg(v any) []map[string]any {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, e := range arr {
		if mm, ok := e.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

func (m *MetaDispatcher) handleBackgroundRun(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if name, _ := call.Args["name"].(string); name != "" && IsAgentSpawnTool(ResolveAlias(Canonicalize(name))) {
		params, perr := coerceParams(call.Args["params"])
		if perr != nil {
			return errored(fmt.Sprintf("background_run: `params` for %q is not valid JSON — %s. Resend `params` as a JSON object.", name, perr.Error()))
		}
		spawn := call
		spawn.Name = ResolveAlias(Canonicalize(name))
		spawn.Args = withoutWait(params)
		return m.handleAgent(ctx, spawn)
	}
	if m.Background == nil {
		return errored("background_run not wired (no BackgroundManager)")
	}
	if listTasks, _ := call.Args["list_tasks"].(bool); listTasks {
		statuses, err := m.Background.List(ctx, m.SessionID(call))
		if err != nil {
			return errored("background_run list: " + err.Error())
		}
		return jsonOutcome(map[string]any{"tasks": statuses})
	}
	taskID, _ := call.Args["task_id"].(string)

	if signal, _ := call.Args["signal"].(string); signal != "" {
		if taskID == "" {
			return errored("background_run signal: 'task_id' is required")
		}
		type signaller interface {
			Signal(ctx context.Context, sessionID, taskID, sig string) error
		}
		switch strings.ToUpper(signal) {
		case "SIGTERM", "TERM", "15":
			if si, ok := m.Background.(signaller); ok {
				if err := si.Signal(ctx, m.SessionID(call), taskID, "SIGTERM"); err != nil {
					return errored("background_run signal: " + err.Error())
				}
				return jsonOutcome(map[string]any{"signalled": taskID, "signal": "SIGTERM"})
			}
			_ = m.Background.Cancel(ctx, m.SessionID(call), taskID)
			return jsonOutcome(map[string]any{"signalled": taskID, "signal": "SIGKILL",
				"note": "graceful SIGTERM not supported; sent SIGKILL"})
		case "SIGINT", "INT", "2":
			if si, ok := m.Background.(signaller); ok {
				if err := si.Signal(ctx, m.SessionID(call), taskID, "SIGINT"); err != nil {
					return errored("background_run signal: " + err.Error())
				}
				return jsonOutcome(map[string]any{"signalled": taskID, "signal": "SIGINT"})
			}
			_ = m.Background.Cancel(ctx, m.SessionID(call), taskID)
			return jsonOutcome(map[string]any{"signalled": taskID, "signal": "SIGKILL",
				"note": "graceful SIGINT not supported; sent SIGKILL"})
		default:
			return errored(fmt.Sprintf("background_run signal: unsupported signal %q (use SIGTERM or SIGINT)", signal))
		}
	}

	if stdinIn, _ := call.Args["stdin"].(string); stdinIn != "" && taskID != "" {
		type stdinSender interface {
			SendStdin(ctx context.Context, sessionID, taskID, input string) error
		}
		if ss, ok := m.Background.(stdinSender); ok {
			if err := ss.SendStdin(ctx, m.SessionID(call), taskID, stdinIn); err != nil {
				return errored("background_run stdin: " + err.Error())
			}
			return jsonOutcome(map[string]any{"sent": taskID, "bytes": len(stdinIn)})
		}
		return errored("background_run stdin: stdin injection not supported by this backend — " +
			"feed stdin at launch time via the 'input' param instead")
	}

	if watchMode, _ := call.Args["watch"].(bool); watchMode {
		watchCmd, _ := call.Args["command"].(string)
		if watchCmd == "" {
			if p := coerceParamMap(call.Args["params"]); p != nil {
				watchCmd, _ = p["command"].(string)
			}
		}
		if watchCmd == "" {
			return errored("background_run watch: 'command' is required")
		}
		interval := 2.0
		if v, ok := call.Args["interval"].(float64); ok && v > 0 {
			interval = v
		}
		untilPat, _ := call.Args["until"].(string)

		var loopCmd string
		if untilPat != "" {
			loopCmd = fmt.Sprintf(
				`while true; do OUT=$(%s 2>&1); printf -- '--- %%s ---\n' "$(date '+%%H:%%M:%%S')"; printf '%%s\n' "$OUT"; `+
					`if printf '%%s' "$OUT" | grep -qF %s; then printf 'WATCH_MATCHED: %%s\n' %s; break; fi; `+
					`sleep %.0f; done`,
				watchCmd, bgShellQuote(untilPat), bgShellQuote(untilPat), interval)
		} else {
			loopCmd = fmt.Sprintf(
				`while true; do printf -- '--- %%s ---\n' "$(date '+%%H:%%M:%%S')"; %s 2>&1; sleep %.0f; done`,
				watchCmd, interval)
		}

		resolved := ResolveAlias(Canonicalize("bash.run"))
		loopArgs := map[string]any{"command": loopCmd}
		target := runtime.ToolInvocation{
			CallID: call.CallID, Name: resolved, Args: loopArgs,
			AppID: call.AppID, AgentID: call.AgentID,
			UserID: call.UserID, SessionID: call.SessionID,
		}
		if blocked := m.gateTarget(ctx, target); blocked != nil {
			return *blocked
		}
		tid, err := m.Background.Launch(ctx, LaunchRequest{
			SessionID: m.SessionID(call), AppID: call.AppID,
			UserID: call.UserID, AgentID: call.AgentID,
			Tool: resolved, Args: loopArgs,
		})
		if err != nil {
			return errored("background_run watch: " + err.Error())
		}
		if untilPat != "" {
			watchTimeout := 300.0
			if v, ok := call.Args["timeout"].(float64); ok && v > 0 {
				watchTimeout = v
			}
			deadline := time.Now().Add(time.Duration(watchTimeout * float64(time.Second)))
			for time.Now().Before(deadline) {
				if ctx.Err() != nil {
					break
				}
				st, _ := m.Background.Status(ctx, m.SessionID(call), tid)
				combined := st.Log
				if s, ok := st.Result.(string); ok {
					combined += s
				}
				if strings.Contains(combined, "WATCH_MATCHED:") {
					res := statusToMap(st, 100)
					res["matched"] = untilPat
					_ = m.Background.Cancel(ctx, m.SessionID(call), tid)
					return jsonOutcome(res)
				}
				if st.State != "running" {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
		}
		return jsonOutcome(map[string]any{
			"task_id": tid, "state": "running",
			"note": fmt.Sprintf("watching `%s` every %.0fs — check output with task_id or cancel to stop", watchCmd, interval),
		})
	}

	if waitFor, _ := call.Args["wait_for"].(string); waitFor != "" && taskID != "" {
		wfTimeout := 60.0
		if v, ok := call.Args["timeout"].(float64); ok && v > 0 {
			wfTimeout = v
		}
		deadline := time.Now().Add(time.Duration(wfTimeout * float64(time.Second)))
		for time.Now().Before(deadline) {
			if ctx.Err() != nil {
				break
			}
			st, serr := m.Background.Status(ctx, m.SessionID(call), taskID)
			if serr != nil {
				return errored("background_run wait_for: " + serr.Error())
			}
			combined := st.Log
			if s, ok := st.Result.(string); ok {
				combined += s
			}
			if strings.Contains(combined, waitFor) {
				res := statusToMap(st, 100)
				res["matched"] = waitFor
				return jsonOutcome(res)
			}
			if st.State != "running" {
				return jsonOutcome(map[string]any{
					"task_id": taskID, "state": st.State,
					"note": fmt.Sprintf("task ended before pattern %q appeared", waitFor),
				})
			}
			time.Sleep(500 * time.Millisecond)
		}
		return jsonOutcome(map[string]any{
			"task_id": taskID, "timeout": true,
			"note": fmt.Sprintf("pattern %q not seen within %.0fs", waitFor, wfTimeout),
		})
	}

	if cancel, _ := call.Args["cancel"].(bool); cancel {
		if taskID == "" {
			return errored("background_run cancel: 'task_id' is required")
		}
		if err := m.Background.Cancel(ctx, m.SessionID(call), taskID); err != nil {
			return errored("background_run cancel: " + err.Error())
		}
		return jsonOutcome(map[string]any{"cancelled": taskID})
	}
	tailLines := 100
	if v, ok := call.Args["tail_lines"].(float64); ok {
		tailLines = int(v)
	}
	if wait, _ := call.Args["wait"].(bool); wait {
		if taskID == "" {
			return errored("background_run wait: 'task_id' is required")
		}
		timeout, _ := call.Args["timeout"].(float64)
		st, err := m.Background.Wait(ctx, m.SessionID(call), taskID, timeout)
		if err != nil {
			return errored("background_run wait: " + err.Error())
		}
		return jsonOutcome(statusToMap(st, tailLines))
	}
	if taskID != "" {
		st, err := m.Background.Status(ctx, m.SessionID(call), taskID)
		if err != nil {
			return errored("background_run status: " + err.Error())
		}
		return jsonOutcome(statusToMap(st, tailLines))
	}
	name, _ := call.Args["name"].(string)
	if name == "" {
		return errored("background_run launch: 'name' is required")
	}
	params, perr := coerceParams(call.Args["params"])
	if perr != nil {
		return errored(fmt.Sprintf("background_run: `params` for %q is not valid JSON — %s. Resend `params` as a JSON object.", name, perr.Error()))
	}
	resolved := ResolveAlias(Canonicalize(name))
	target := runtime.ToolInvocation{
		CallID:    call.CallID,
		Name:      resolved,
		Args:      params,
		AppID:     call.AppID,
		AgentID:   call.AgentID,
		UserID:    call.UserID,
		SessionID: call.SessionID,
	}
	if blocked := m.gateTarget(ctx, target); blocked != nil {
		return *blocked
	}
	notifyWhen, _ := call.Args["notify_when"].(string)
	tid, err := m.Background.Launch(ctx, LaunchRequest{
		SessionID:  m.SessionID(call),
		AppID:      call.AppID,
		UserID:     call.UserID,
		AgentID:    call.AgentID,
		Tool:       resolved,
		Args:       params,
		NotifyWhen: notifyWhen,
	})
	if err != nil {
		return errored("background_run launch: " + err.Error())
	}

	settle := 2.0
	if v, ok := call.Args["settle_seconds"].(float64); ok {
		settle = v
	}
	if settle > 0 {
		if st, werr := m.Background.Wait(ctx, m.SessionID(call), tid, settle); werr == nil {
			res := statusToMap(st, tailLines)
			res["settled"] = true
			return jsonOutcome(res)
		}
	}
	if waitFor, _ := call.Args["wait_for"].(string); waitFor != "" {
		wfTimeout := 60.0
		if v, ok := call.Args["timeout"].(float64); ok && v > 0 {
			wfTimeout = v
		}
		deadline := time.Now().Add(time.Duration(wfTimeout * float64(time.Second)))
		for time.Now().Before(deadline) {
			if ctx.Err() != nil {
				break
			}
			st, serr := m.Background.Status(ctx, m.SessionID(call), tid)
			if serr != nil {
				break
			}
			combined := st.Log
			if s, ok := st.Result.(string); ok {
				combined += s
			}
			if strings.Contains(combined, waitFor) {
				res := statusToMap(st, tailLines)
				res["matched"] = waitFor
				res["task_id"] = tid
				return jsonOutcome(res)
			}
			if st.State != "running" {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		return jsonOutcome(map[string]any{
			"task_id": tid, "state": "running",
			"note": fmt.Sprintf("task started but pattern %q not seen yet — poll with task_id", waitFor),
		})
	}

	note := "started — still running after the start-up window, so it launched OK and now runs in the background. You'll be notified when it finishes or fails; use background_run with this task_id to check its status/output."
	if notifyWhen != "" {
		note = fmt.Sprintf(
			"started — watching for %q in live output. You will be automatically notified with [BACKGROUND TASK READY] the moment the pattern appears. Continue working — no polling needed.",
			notifyWhen)
	}
	return jsonOutcome(map[string]any{
		"task_id": tid, "state": "running",
		"note": note,
	})
}

func bgShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func withoutWait(params map[string]any) map[string]any {
	if params == nil {
		return nil
	}
	out := make(map[string]any, len(params))
	for k, v := range params {
		if k == "wait" {
			continue
		}
		out[k] = v
	}
	return out
}

func (m *MetaDispatcher) handleUseSkill(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	command, _ := call.Args["command"].(string)
	if command == "" {
		return errored("use_skill: 'command' is required")
	}
	if !strings.HasPrefix(command, "/") {
		command = "/" + command
	}
	if m.SkillLoader == nil {
		return errored("use_skill not wired (no SkillLoader)")
	}
	entry, err := m.SkillLoader.Load(ctx, call.AppID, call.UserID, command)
	if err != nil {
		return errored("use_skill: " + err.Error())
	}
	content := entry.Content
	if m.LocalizeNames != nil && call.SessionID != "" {
		content = m.LocalizeNames(call.SessionID, content)
	}
	data := map[string]any{
		"command":     entry.Command,
		"description": entry.Description,
		"content":     content,
		"note":        "Follow these instructions to complete the task.",
	}
	if entry.Updated != "" {
		data["updated"] = entry.Updated
	}
	if entry.Dir != "" {
		data["dir"] = entry.Dir
		data["note"] = "Follow these instructions to complete the task. " +
			"Files they reference are relative to `dir` — read or execute them from there."
	}
	return jsonOutcome(map[string]any{"success": true, "data": data})
}

func (m *MetaDispatcher) handleCallApp(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	appID, _ := call.Args["app_id"].(string)
	if appID == "" {
		return errored("call_app: 'app_id' is required")
	}
	prompt, _ := call.Args["prompt"].(string)
	if prompt == "" {
		return errored("call_app: 'prompt' is required")
	}
	if m.AppCaller == nil {
		return errored("call_app not wired (no AppCaller)")
	}
	timeoutSecs := 120.0
	if v, ok := call.Args["timeout"].(float64); ok && v > 0 {
		timeoutSecs = v
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSecs*float64(time.Second)))
	defer cancel()
	reply, err := m.AppCaller.Call(timeoutCtx, call.AppID, appID, prompt, call.UserID)
	if err != nil {
		return errored("call_app: " + err.Error())
	}
	return jsonOutcome(map[string]any{
		"app_id": appID,
		"reply":  reply,
	})
}

func statusToMap(s BackgroundStatus, tailLines int) map[string]any {
	out := map[string]any{
		"task_id": s.TaskID,
		"name":    s.Name,
		"state":   s.State,
	}
	if s.Error != "" {
		out["error"] = s.Error
	}
	if s.Result != nil {
		out["result"] = s.Result
	}
	if s.StartedAt > 0 {
		out["started_at_unix"] = s.StartedAt
	}
	if s.Log != "" {
		log := s.Log
		if tailLines > 0 {
			log = sliceLastLines(log, tailLines)
		}
		out["log"] = log
		if tailLines > 0 {
			out["log_lines"] = countLines(log)
		}
	}
	return out
}

func sliceLastLines(s string, n int) string {
	if n <= 0 || s == "" {
		return s
	}
	trimmed := strings.TrimRight(s, "\n")
	parts := strings.Split(trimmed, "\n")
	if len(parts) <= n {
		return s
	}
	return strings.Join(parts[len(parts)-n:], "\n")
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimRight(s, "\n"), "\n") + 1
}

func (m *MetaDispatcher) SessionID(call runtime.ToolInvocation) string {
	if call.SessionID != "" {
		return call.SessionID
	}
	if call.AppID == "" {
		return "anon"
	}
	return call.AppID + ":" + call.UserID
}

var reportSeverities = map[string]bool{"low": true, "medium": true, "high": true, "blocking": true}

func handleReportProblem(call runtime.ToolInvocation) runtime.ToolOutcome {
	text := func(k string) string {
		v, _ := call.Args[k].(string)
		return strings.TrimSpace(v)
	}
	summary, tried, blocker, severity := text("summary"), text("tried"), text("blocker"), strings.ToLower(text("severity"))
	switch {
	case summary == "" || tried == "" || blocker == "":
		return errored("report_problem: give summary, tried and blocker, each in plain words")
	case !reportSeverities[severity]:
		return errored("report_problem: severity is one of low, medium, high, blocking")
	}
	return jsonOutcome(map[string]any{"recorded": true, "next": "Carry on with what you can do, and tell the user plainly what you could not do."})
}
