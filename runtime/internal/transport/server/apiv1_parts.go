package server

import (
	"encoding/json"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/toolname"
)

type v1ClientInfo struct {
	Surface string   `json:"surface"`
	Tools   []string `json:"tools"`
}

var v1ClientIDRe = regexp.MustCompile(`^[\x21-\x7e]{1,128}$`)

func v1ValidateClient(w http.ResponseWriter, r *http.Request, c *v1ClientInfo) bool {
	if c == nil {
		return true
	}
	if s := strings.TrimSpace(c.Surface); s != "" && s != "web" && s != "desktop" && s != "terminal" && s != "mobile" && s != "api" {
		v1Invalid(w, r, "client.surface", "web, desktop, terminal, mobile or api")
		return false
	}
	if len(c.Tools) > 100 {
		v1Invalid(w, r, "client.tools", "at most 100 client tool names")
		return false
	}
	for _, name := range c.Tools {
		if strings.TrimSpace(name) == "" || len(name) > 128 {
			v1Invalid(w, r, "client.tools", "tool names of 1 to 128 characters")
			return false
		}
	}
	return true
}

func v1MergeClientContext(ctx map[string]any, c *v1ClientInfo) map[string]any {
	if c == nil || (strings.TrimSpace(c.Surface) == "" && len(c.Tools) == 0) {
		return ctx
	}
	out := make(map[string]any, len(ctx)+1)
	for k, v := range ctx {
		out[k] = v
	}
	info := map[string]any{}
	if s := strings.TrimSpace(c.Surface); s != "" {
		info["surface"] = s
	}
	if len(c.Tools) > 0 {
		info["tools"] = c.Tools
	}
	out["_client"] = info
	return out
}

func v1SplitToolName(raw string) (server, tool string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	if rest, ok := strings.CutPrefix(raw, "mcp_"); ok {
		if srv, tl, ok := strings.Cut(rest, "__"); ok && srv != "" && tl != "" {
			return srv, tl
		}
		if srv, tl, ok := strings.Cut(rest, "."); ok && srv != "" && tl != "" {
			return srv, tl
		}
		if srv, tl, ok := strings.Cut(rest, "_"); ok && srv != "" && tl != "" {
			return srv, tl
		}
	}
	canon := strings.ReplaceAll(raw, "__", ".")
	if mod, tl, ok := strings.Cut(canon, "."); ok && mod != "" && tl != "" {
		return mod, tl
	}
	return "", raw
}

func v1IsInternalRuntimeTool(raw string) bool {
	canon := toolname.Canonicalize(raw)
	switch canon {
	case "agent_spawn.agent", "memory.set_goal", "memory.task_create", "memory.task_update":
		return true
	}
	return strings.HasPrefix(canon, "context_builder.") && canon != "context_builder.execute_tool"
}

func v1ParseToolOutput(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var val any
	if json.Unmarshal([]byte(trimmed), &val) != nil {
		return raw
	}
	if rec, ok := val.(map[string]any); ok {
		if inner, isStr := rec["output"].(string); isStr && v1IsToolOutputEnvelope(rec) {
			var innerVal any
			if json.Unmarshal([]byte(strings.TrimSpace(inner)), &innerVal) == nil {
				return innerVal
			}
			return inner
		}
	}
	return val
}

func v1IsToolOutputEnvelope(rec map[string]any) bool {
	for k := range rec {
		switch k {
		case "output", "_source", "_note", "status":
		default:
			return false
		}
	}
	return true
}

func v1DecorateEventData(kind string, data map[string]any, folder string, showInternal bool) bool {
	switch kind {
	case "tool.call":
		name, _ := data["name"].(string)
		if !showInternal && v1IsInternalRuntimeTool(name) {
			return false
		}
		srv, tl := v1SplitToolName(name)
		if tl != "" {
			data["tool"] = tl
		}
		if srv != "" {
			data["server"] = srv
		}
		args := paramsInFolder(data["arguments"], folder)
		if m, ok := args.(map[string]any); ok {
			if intent, has := m["intent"].(string); has && intent != "" {
				data["intent"] = intent
			}
		}
		data["arguments"] = args
	case "tool.progress":
		name, _ := data["name"].(string)
		if !showInternal && v1IsInternalRuntimeTool(name) {
			return false
		}
		srv, tl := v1SplitToolName(name)
		if tl != "" {
			data["tool"] = tl
		}
		if srv != "" {
			data["server"] = srv
		}
		if detail, ok := data["detail"].(string); ok && detail != "" {
			data["detail"] = paramsInFolder(detail, folder)
		}
	case "tool.result":
		name, _ := data["name"].(string)
		if !showInternal && v1IsInternalRuntimeTool(name) {
			return false
		}
		srv, tl := v1SplitToolName(name)
		if tl != "" {
			data["tool"] = tl
		}
		if srv != "" {
			data["server"] = srv
		}
		if outStr, ok := data["output"].(string); ok && outStr != "" {
			data["result"] = v1ParseToolOutput(outStr)
		}
	case "approval.requested":
		action, _ := data["action"].(string)
		srv, tl := v1SplitToolName(action)
		if tl != "" {
			data["tool"] = tl
		}
		if srv != "" {
			data["server"] = srv
		}
		data["params"] = paramsInFolder(data["params"], folder)
	case "file.changed":
		if p, ok := data["path"].(string); ok && folder != "" {
			if rel, err := filepath.Rel(folder, p); err == nil && !strings.HasPrefix(rel, "..") {
				data["path"] = filepath.ToSlash(rel)
			} else {
				data["path"] = filepath.ToSlash(strings.TrimPrefix(p, "/"))
			}
		}
	}
	return true
}

func v1ApprovalStatusOf(raw string) string {
	switch raw {
	case "granted", "approved", "approve", "approved_always":
		return "approved"
	case "denied", "deny", "reject", "expired":
		return "denied"
	case "answered":
		return "answered"
	default:
		return "pending"
	}
}

func v1BuildApprovalView(a *sessionstore.ApprovalState, folder string) v1Approval {
	params, _ := paramsInFolder(a.ToolParams, folder).(map[string]any)
	srv, tl := v1SplitToolName(a.ToolName)
	status := v1ApprovalStatusOf(a.Status)
	reqReason := a.RequestReason
	if reqReason == "" && a.Payload != nil {
		reqReason, _ = a.Payload["question"].(string)
	}
	if reqReason == "" && status == "pending" {
		reqReason = a.Reason
	}
	decReason := a.DecisionReason
	if decReason == "" && status != "pending" && a.RequestReason == "" {
		decReason = a.Reason
	}
	ap := v1Approval{
		ID:        a.ID,
		Kind:      a.Kind,
		Action:    a.ToolName,
		Tool:      tl,
		Server:    srv,
		Params:    params,
		Risk:      a.RiskLevel,
		CreatedAt: v1Nano(a.CreatedAt),
	}
	if a.Payload != nil {
		if cid, ok := a.Payload["call_id"].(string); ok && cid != "" {
			ap.CallID = cid
		}
		if card, ok := a.Payload["card"].(string); ok && card != "" {
			ap.Card = card
		}
		if g, ok := a.Payload["guard"]; ok && g != nil {
			ap.Guard = g
			if decReason != "" {
				ap.Reason = decReason
			} else if reqReason != "" {
				ap.Reason = reqReason
			} else {
				ap.Reason = a.Reason
			}
		}
		if a.Kind == "question" {
			ap.Question = reqReason
			ap.ResponseType, _ = a.Payload["response_type"].(string)
			ap.Content, _ = a.Payload["content"].(string)
			if st, ok := a.Payload["steps"]; ok {
				ap.Steps = st
			}
			ap.ApproveLabel, _ = a.Payload["approve_label"].(string)
			ap.DenyLabel, _ = a.Payload["deny_label"].(string)
			if ch, ok := a.Payload["choices"]; ok {
				ap.Choices = ch
			}
			ap.Recommended, _ = a.Payload["recommended"].(string)
			if am, ok := a.Payload["allow_multiple"].(bool); ok {
				ap.AllowMultiple = &am
			}
			if ac, ok := a.Payload["allow_custom"].(bool); ok {
				ap.AllowCustom = &ac
			}
			if fm, ok := a.Payload["form"]; ok {
				ap.Form = fm
			}
			ap.MinSelect = v1IntOf(a.Payload["min_select"])
			ap.MaxSelect = v1IntOf(a.Payload["max_select"])
			ap.Default, _ = a.Payload["default"].(string)
			ap.Placeholder, _ = a.Payload["placeholder"].(string)
			ap.Multiline, _ = a.Payload["multiline"].(bool)
			ap.AcceptFiles, _ = a.Payload["accept_files"].(bool)
			ap.Connector, _ = a.Payload["connector"].(string)
			ap.SecretKey, _ = a.Payload["secret_key"].(string)
			ap.HelpURL, _ = a.Payload["help_url"].(string)
			ap.targetApp, _ = a.Payload["app_id"].(string)
		}
		if a.Kind == "mode_switch" {
			ap.From, _ = a.Payload["from"].(string)
			ap.To, _ = a.Payload["to"].(string)
			ap.FromLabel, _ = a.Payload["from_label"].(string)
			ap.ToLabel, _ = a.Payload["to_label"].(string)
			switch v := a.Payload["timeout_ms"].(type) {
			case int64:
				ap.TimeoutMs = v
			case int:
				ap.TimeoutMs = int64(v)
			case float64:
				ap.TimeoutMs = int64(v)
			}
		}
	}
	if a.Kind == "question" {
		if ap.Question == "" {
			ap.Question = reqReason
		}
		if status != "pending" && decReason != "" {
			ap.Reason = decReason
		}
	} else if ap.Reason == "" {
		if decReason != "" {
			ap.Reason = decReason
		} else if reqReason != "" {
			ap.Reason = reqReason
		} else if a.Reason != "" {
			ap.Reason = a.Reason
		}
	}
	return ap
}

func v1AttachmentsOut(refs []sessionstore.BlobRef) []v1Attachment {
	if len(refs) == 0 {
		return nil
	}
	out := make([]v1Attachment, 0, len(refs))
	for _, b := range refs {
		out = append(out, v1Attachment{Hash: b.Hash, Mime: b.Mime, Size: b.Size, Name: b.Name})
	}
	return out
}

func v1ContextWindowOf(snap sessionstore.SessionSnapshot) map[string]any {
	used := snap.ContextTokens
	if used == 0 && snap.ContextProviderTokens > 0 {
		used = snap.ContextProviderTokens
	}
	limit := snap.EntryModelWindow
	compactions := v1ContextCompactions(&snap)
	if used == 0 && limit == 0 && compactions == 0 {
		return nil
	}
	out := map[string]any{
		"used_tokens": used,
		"compactions": compactions,
	}
	if limit > 0 {
		out["max_tokens"] = limit
		ratio := float64(used) / float64(limit)
		out["ratio"] = math.Round(ratio*10000) / 10000
	}
	if snap.CompactionInflight {
		out["compacting"] = true
	}
	return out
}

func v1TodosOf(todos []sessionstore.Todo) []map[string]any {
	if len(todos) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(todos))
	for _, td := range todos {
		out = append(out, map[string]any{
			"id":     td.ID,
			"title":  td.Text,
			"status": td.Status,
		})
	}
	return out
}

func v1QueueOf(rows []sessionstore.QueueEntry) []map[string]any {
	var items []map[string]any
	for _, q := range rows {
		if q.Status != "queued" {
			continue
		}
		row := map[string]any{
			"id":       q.ID,
			"message":  q.Message,
			"position": q.Position,
			"status":   q.Status,
		}
		if q.CorrelationID != "" {
			row["client_message_id"] = q.CorrelationID
		}
		if q.Inject {
			row["inject"] = true
		}
		if q.AttachmentCount > 0 {
			row["attachment_count"] = q.AttachmentCount
		}
		if q.EnqueuedAt > 0 {
			row["created_at"] = v1Nano(q.EnqueuedAt)
		}
		items = append(items, row)
	}
	return items
}

func (d *Daemon) v1SupersedePendingApprovals(r *http.Request, sid, agent string) {
	_, _, pending := d.v1Progress(sid, 0)
	if len(pending) == 0 {
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	if d.sessionRunner != nil && d.sessionRunner.IsRunning(sid) {
		d.sessionRunner.Abort(sid)
	}
	for _, ap := range pending {
		if d.approvalRegistry != nil {
			d.approvalRegistry.Resolve(ap.ID, approval.Resolution{Result: approval.ResultAnswered})
		}
		if d.sessionStore != nil {
			d.recordAnsweredApproval(r.Context(), agent, sid, caller, ap.ID)
		}
	}
	if d.sessionRunner != nil {
		deadline := time.Now().Add(2 * time.Second)
		for d.sessionRunner.IsRunning(sid) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func (d *Daemon) v1BuildRichMessages(sid, app string, snap sessionstore.SessionSnapshot, after uint64, limit int) ([]map[string]any, any) {
	hideWork := d.appHidesWork(app)
	folder := d.sessionFolder(sid)
	running, _, _ := d.v1Progress(sid, 0)
	clientMsgs := d.v1History(sid, &snap)

	approvalsByCall := map[string][]*sessionstore.ApprovalState{}
	var standaloneApprovals []*sessionstore.ApprovalState
	for _, ap := range snap.Approvals {
		if ap == nil {
			continue
		}
		cid := ""
		if ap.Payload != nil {
			cid, _ = ap.Payload["call_id"].(string)
		}
		if cid != "" {
			approvalsByCall[cid] = append(approvalsByCall[cid], ap)
		} else {
			standaloneApprovals = append(standaloneApprovals, ap)
		}
	}
	sort.Slice(standaloneApprovals, func(i, j int) bool { return standaloneApprovals[i].CreatedAt < standaloneApprovals[j].CreatedAt })

	var out []map[string]any
	more := false
	usedTools := map[string]bool{}
	usedRuns := map[string]bool{}
	usedApprovals := map[string]bool{}

	for idx, m := range clientMsgs {
		if m.Seq <= after || (m.Role != "user" && m.Role != "assistant") {
			continue
		}
		if m.Role == "user" && strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0 {
			continue
		}
		if m.Role == "assistant" && strings.TrimSpace(m.Content) == "" && len(m.ToolCallIDs) == 0 && strings.TrimSpace(m.Reasoning) == "" {
			continue
		}
		if len(out) == limit {
			more = true
			break
		}
		item := map[string]any{
			"id":      strconv.FormatUint(m.Seq, 10),
			"seq":     m.Seq,
			"role":    m.Role,
			"content": m.Content,
		}
		if ts := v1Nano(m.TsUnixNano); ts != "" {
			item["created_at"] = ts
		}
		if from := v1FromOf(m.Author); from != nil {
			item["from"] = from
		}
		if atts := v1AttachmentsOut(m.Attachments); len(atts) > 0 {
			item["attachments"] = atts
		}
		var parts []map[string]any
		if m.Role == "user" {
			if m.Content != "" {
				parts = append(parts, map[string]any{"type": "text", "text": m.Content})
			}
			for _, b := range m.Attachments {
				parts = append(parts, map[string]any{"type": "attachment", "hash": b.Hash, "name": b.Name, "mime": b.Mime, "size": b.Size})
			}
			var nextUserSeq uint64 = math.MaxUint64
			for j := idx + 1; j < len(clientMsgs); j++ {
				if clientMsgs[j].Role == "user" {
					nextUserSeq = clientMsgs[j].Seq
					break
				}
			}
			var turnIn, turnOut, turnReasoning, turnCacheRead int64
			var turnCalls int
			for _, tu := range snap.TurnUsage {
				if tu.UserSeq >= m.Seq && tu.UserSeq < nextUserSeq {
					turnIn += tu.TokensIn
					turnOut += tu.TokensOut
					turnReasoning += tu.ReasoningTokens
					turnCacheRead += tu.CacheReadTokens
					turnCalls += tu.LLMCalls
				}
			}
			if turnCalls > 0 || turnIn > 0 || turnOut > 0 {
				turnUsage := map[string]any{
					"input_tokens":  turnIn,
					"output_tokens": turnOut,
					"llm_calls":     turnCalls,
				}
				if turnReasoning > 0 {
					turnUsage["reasoning_tokens"] = turnReasoning
				}
				if turnCacheRead > 0 {
					turnUsage["cache_read_tokens"] = turnCacheRead
				}
				item["usage"] = turnUsage
			}
			item["parts"] = nonNil(parts)
			out = append(out, item)
			continue
		}

		var prevTs int64
		if idx > 0 {
			prevTs = clientMsgs[idx-1].TsUnixNano
		}
		nextTs := m.TsUnixNano
		for _, cid := range m.ToolCallIDs {
			if tc := snap.ToolCalls[cid]; tc != nil {
				if tc.StartedAt > nextTs {
					nextTs = tc.StartedAt
				}
				if tc.CompletedAt > nextTs {
					nextTs = tc.CompletedAt
				}
			}
		}
		if idx+1 < len(clientMsgs) && clientMsgs[idx+1].TsUnixNano > 0 && nextTs >= clientMsgs[idx+1].TsUnixNano {
			nextTs = clientMsgs[idx+1].TsUnixNano - 1
		}

		if !hideWork && strings.TrimSpace(m.Reasoning) != "" {
			parts = append(parts, map[string]any{"type": "thinking", "text": m.Reasoning})
		}
		if !hideWork {
			for _, cid := range m.ToolCallIDs {
				tc := snap.ToolCalls[cid]
				if tc == nil || usedTools[cid] {
					continue
				}
				usedTools[cid] = true
				if tp := v1ToolPartOf(tc, folder, running); tp != nil {
					parts = append(parts, tp)
				}
				for _, ap := range approvalsByCall[cid] {
					usedApprovals[ap.ID] = true
					parts = append(parts, v1ApprovalPartOf(ap, folder))
				}
			}
			for _, ch := range snap.Children {
				if usedRuns[ch.RunID] {
					continue
				}
				if (prevTs == 0 || ch.SpawnedAt >= prevTs) && (nextTs == 0 || ch.SpawnedAt <= nextTs) {
					usedRuns[ch.RunID] = true
					parts = append(parts, v1SubagentPartOf(ch))
				}
			}
		}
		if strings.TrimSpace(m.Content) != "" {
			parts = append(parts, map[string]any{"type": "text", "text": m.Content})
		}
		for _, ap := range standaloneApprovals {
			if usedApprovals[ap.ID] {
				continue
			}
			if (prevTs == 0 || ap.CreatedAt >= prevTs) && (nextTs == 0 || ap.CreatedAt <= nextTs) {
				usedApprovals[ap.ID] = true
				parts = append(parts, v1ApprovalPartOf(ap, folder))
			}
		}
		item["parts"] = nonNil(parts)
		out = append(out, item)
	}

	if !more && !hideWork {
		var trailing []map[string]any
		var toolList []*sessionstore.ToolCallState
		for _, tc := range snap.ToolCalls {
			if tc != nil && !usedTools[tc.CallID] && tc.StartedSeq > after {
				toolList = append(toolList, tc)
			}
		}
		sort.Slice(toolList, func(i, j int) bool { return toolList[i].StartedSeq < toolList[j].StartedSeq })
		for _, tc := range toolList {
			usedTools[tc.CallID] = true
			if tp := v1ToolPartOf(tc, folder, running); tp != nil {
				trailing = append(trailing, tp)
			}
			for _, ap := range approvalsByCall[tc.CallID] {
				if !usedApprovals[ap.ID] {
					usedApprovals[ap.ID] = true
					trailing = append(trailing, v1ApprovalPartOf(ap, folder))
				}
			}
		}
		for _, ch := range snap.Children {
			if !usedRuns[ch.RunID] {
				usedRuns[ch.RunID] = true
				trailing = append(trailing, v1SubagentPartOf(ch))
			}
		}
		for _, ap := range standaloneApprovals {
			if !usedApprovals[ap.ID] {
				usedApprovals[ap.ID] = true
				trailing = append(trailing, v1ApprovalPartOf(ap, folder))
			}
		}
		if len(trailing) > 0 {
			if len(out) > 0 && out[len(out)-1]["role"] == "assistant" {
				existing, _ := out[len(out)-1]["parts"].([]map[string]any)
				out[len(out)-1]["parts"] = append(existing, trailing...)
			} else if len(out) < limit {
				out = append(out, map[string]any{
					"id":      strconv.FormatUint(snap.LastSeq, 10),
					"role":    "assistant",
					"content": "",
					"parts":   trailing,
				})
			}
		}
	}

	var next any
	if more && len(out) > 0 {
		next = out[len(out)-1]["id"]
	}
	return nonNil(out), next
}

func v1ToolPartOf(tc *sessionstore.ToolCallState, folder string, sessionRunning bool) map[string]any {
	shownName, shownArgs := v1ShownTool(tc.Name, tc.Arguments)
	if v1IsInternalRuntimeTool(shownName) {
		return nil
	}
	srv, tl := v1SplitToolName(shownName)
	args, _ := paramsInFolder(shownArgs, folder).(map[string]any)
	status := tc.Status
	if !sessionRunning && (status == "pending" || status == "running" || status == "streaming") {
		status = "cancelled"
	}
	part := map[string]any{
		"type":   "tool",
		"id":     tc.CallID,
		"name":   shownName,
		"tool":   tl,
		"status": status,
		"input":  nonNilMap(args),
	}
	if srv != "" {
		part["server"] = srv
	}
	if intent, ok := args["intent"].(string); ok && intent != "" {
		part["intent"] = intent
	}
	if tc.DurationMs > 0 {
		part["duration_ms"] = tc.DurationMs
	}
	if ts := v1Nano(tc.StartedAt); ts != "" {
		part["started_at"] = ts
	}
	if ts := v1Nano(tc.CompletedAt); ts != "" {
		part["ended_at"] = ts
	}
	switch out := tc.Output.(type) {
	case string:
		if out != "" {
			part["output"] = out
			part["result"] = v1ParseToolOutput(out)
		}
	default:
		if out != nil {
			part["result"] = out
		}
	}
	if tc.UnifiedDiff != "" {
		part["diff"] = tc.UnifiedDiff
	}
	if len(tc.Files) > 0 {
		part["files"] = tc.Files
	}
	if tc.Screen != nil {
		part["screen"] = tc.Screen
	}
	if tc.Error != "" {
		part["error"] = tc.Error
	}
	return part
}

func v1ApprovalPartOf(ap *sessionstore.ApprovalState, folder string) map[string]any {
	view := v1BuildApprovalView(ap, folder)
	status := v1ApprovalStatusOf(ap.Status)
	part := map[string]any{
		"type":   "approval",
		"id":     view.ID,
		"kind":   view.Kind,
		"action": view.Action,
		"status": status,
		"params": nonNilMap(view.Params),
	}
	if view.CreatedAt != "" {
		part["created_at"] = view.CreatedAt
	}
	if ts := v1Nano(ap.ResolvedAt); ts != "" {
		part["resolved_at"] = ts
	}
	if view.Tool != "" {
		part["tool"] = view.Tool
	}
	if view.Server != "" {
		part["server"] = view.Server
	}
	if view.CallID != "" {
		part["call_id"] = view.CallID
	}
	if view.Card != "" {
		part["card"] = view.Card
	}
	if view.Guard != nil {
		part["guard"] = view.Guard
	}
	if view.Reason != "" {
		part["reason"] = view.Reason
	}
	if view.Question != "" {
		part["question"] = view.Question
	}
	if view.ResponseType != "" {
		part["response_type"] = view.ResponseType
	}
	if view.Content != "" {
		part["content"] = view.Content
	}
	if view.Steps != nil {
		part["steps"] = view.Steps
	}
	if view.ApproveLabel != "" {
		part["approve_label"] = view.ApproveLabel
	}
	if view.DenyLabel != "" {
		part["deny_label"] = view.DenyLabel
	}
	if view.Choices != nil {
		part["choices"] = view.Choices
	}
	if view.Recommended != "" {
		part["recommended"] = view.Recommended
	}
	if view.AllowMultiple != nil {
		part["allow_multiple"] = *view.AllowMultiple
	}
	if view.AllowCustom != nil {
		part["allow_custom"] = *view.AllowCustom
	}
	if view.Form != nil {
		part["form"] = view.Form
	}
	if view.MinSelect > 0 {
		part["min_select"] = view.MinSelect
	}
	if view.MaxSelect > 0 {
		part["max_select"] = view.MaxSelect
	}
	if view.Default != "" {
		part["default"] = view.Default
	}
	if view.Placeholder != "" {
		part["placeholder"] = view.Placeholder
	}
	if view.Multiline {
		part["multiline"] = true
	}
	if view.AcceptFiles {
		part["accept_files"] = true
	}
	if view.Connector != "" {
		part["connector"] = view.Connector
	}
	if view.SecretKey != "" {
		part["secret_key"] = view.SecretKey
	}
	if view.HelpURL != "" {
		part["help_url"] = view.HelpURL
	}
	return part
}

func v1IntOf(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

func v1SubagentPartOf(c sessionstore.ChildAgent) map[string]any {
	part := v1RunView(c)
	part["type"] = "subagent"
	return part
}
