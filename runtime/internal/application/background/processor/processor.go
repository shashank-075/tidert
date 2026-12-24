package processor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/background/adapter"
	"github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/background/daemonclient"
	"github.com/tidert/tidert/runtime/internal/application/background/runner"
	"github.com/tidert/tidert/runtime/internal/application/background/store"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type TriggerSpec struct {
	AppID        string                    `json:"app_id"`
	Provider     string                    `json:"provider"`
	Adapter      string                    `json:"adapter"`
	DefaultAgent string                    `json:"default_agent,omitempty"`
	SecretFilter bool                      `json:"secret_filter"`
	Activation   channels.ActivationConfig `json:"activation"`

	Schedule string         `json:"schedule,omitempty"`
	Config   map[string]any `json:"config,omitempty"`

	BoundUserID  string `json:"bound_user_id,omitempty"`
	CredentialID string `json:"credential_id,omitempty"`
}

func (s TriggerSpec) moduleConfig() channels.ModuleConfig {
	sf := s.SecretFilter
	return channels.ModuleConfig{DefaultAgent: s.DefaultAgent, SecretFilterEnabled: &sf}
}

const maxAttempts = 24

// replyTimeout bounds WaitForReply for channel activations with reply: auto.
// Piece-heavy flows (HubSpot/Slack + multi-agent) routinely need several minutes.
const replyTimeout = 300 * time.Second

const streamTimeout = 300 * time.Second

const approvalPollEvery = 1500 * time.Millisecond

const maxButtonChoices = 25

type ChannelProcessor struct {
	pauseAfter   int
	pause        func(ctx context.Context, triggerID string, failures int, reason string)
	store        *store.Store
	client       *daemonclient.Client
	registry     *adapter.Registry
	invoker      channels.PrepareInvoker
	log          *slog.Logger
	approvalPoll time.Duration
}

func New(st *store.Store, client *daemonclient.Client, registry *adapter.Registry, invoker channels.PrepareInvoker, log *slog.Logger) *ChannelProcessor {
	if log == nil {
		log = slog.Default()
	}
	return &ChannelProcessor{store: st, client: client, registry: registry, invoker: invoker, log: log, approvalPoll: approvalPollEvery}
}

func (p *ChannelProcessor) Process(ctx context.Context, job store.Job) (err error) {
	started := time.Now()
	rr := runInfo{jobID: job.ID, appID: job.AppID, triggerID: job.TriggerID, provider: job.Provider, attempt: job.Attempts}
	defer func() { p.recordRun(rr, started, err) }()

	if job.Attempts > maxAttempts {
		return fmt.Errorf("giving up after %d attempts: %s", job.Attempts, job.LastError)
	}

	var ev adapter.Event
	if e := json.Unmarshal([]byte(job.PayloadJSON), &ev); e != nil {
		return fmt.Errorf("decode event: %w", e)
	}
	spec, err := p.loadSpec(ctx, job)
	if err != nil {
		return err
	}
	rr.provider, rr.adapter = ev.Provider, ev.Adapter

	cev := channels.Event{
		EventID:  job.ID,
		Provider: ev.Provider,
		Adapter:  ev.Adapter,
		Source:   ev.Source,
		Message:  ev.Message,
		Payload:  channels.SanitizePayload(ev.Payload),
		Metadata: ev.Metadata,
	}
	act, err := channels.Process(ctx, cev, spec.Activation, spec.moduleConfig(), p.invoker)
	if err != nil {
		return runner.Retry(err, backoff(job.Attempts))
	}
	if act.Filtered {
		rr.filtered = true
		p.log.Info("background: event filtered", "provider", ev.Provider, "reason", act.FilterReason)
		return nil
	}

	if act.Deliver != nil && act.Reply != channels.ReplyAuto {
		rr.pushed = true
		rr.replyChars, rr.replyPreview = len(act.Message), runPreview(act.Message)
		p.deliverReply(ctx, ev, act, spec, act.Message)
		p.log.Info("background: raw push delivered", "provider", ev.Provider, "to", act.Deliver.Adapter)
		return nil
	}

	ls := act.ToLaunchSpec(spec.AppID)
	rr.ownerUserID = ls.OwnerUserID
	if len(ev.Attachments) > 0 {
		ls.Attachments = p.resolveAttachments(ctx, ev, ls.AppID)
	}
	ls.Attachments = append(ls.Attachments, inputAttachments(spec.Activation.Attachments)...)
	ls.Attachments = append(ls.Attachments, p.configAttachments(ctx, spec.Config, ls.AppID, ev.Provider)...)
	// Workspace conventions (report folder + outbox) are injected as a proper
	// context directive by the runtime for background apps (see biBackgroundWorkspace),
	// not appended to the message here.
	if ls.WaitForReply || ls.StreamReply {
		ls.ReplyTimeout = replyTimeout
		if stop := p.keepTyping(ctx, ev); stop != nil {
			defer stop()
		}
		sid := ls.SessionID
		if sid == "" {
			sid = "bg-" + job.ID
		}
		if stop := p.pumpApprovals(daemonclient.WithActAs(ctx, ls.OwnerUserID), ev, ls.AppID, sid); stop != nil {
			defer stop()
		}
	}
	res, err := p.client.Launch(ctx, ls, "bg-"+job.ID)
	if err != nil {
		// A turn that failed (quota, provider error) carries a real reason. Tell
		// the user in-channel instead of leaving them with silence; recordRun (via
		// the deferred close) saves the real reason for the Executions view.
		var tf *daemonclient.ErrTurnFailed
		if errors.As(err, &tf) && (ls.WaitForReply || ls.StreamReply) {
			p.deliverReply(ctx, ev, act, spec, "⚠️ "+tf.UserFacing())
		}
		return daemonclient.Classify(err, job.Attempts)
	}
	rr.sessionID = res.SessionID
	p.log.Info("background: launched", "app", spec.AppID, "session", res.SessionID,
		"agent", act.Agent, "created", res.Created, "idempotent", res.Idempotent)

	switch {
	case ls.StreamReply && !res.Idempotent:

		p.log.Info("background: streaming turn", "session", res.SessionID, "after_seq", res.UserSeq, "adapter", ev.Adapter)
		sctx, cancel := context.WithTimeout(daemonclient.WithActAs(ctx, ls.OwnerUserID), streamTimeout)
		defer cancel()
		n := 0
		serr := p.client.StreamReplies(sctx, ls.AppID, res.SessionID, res.UserSeq, func(item daemonclient.StreamItem) {
			n++
			rr.replyChars += len(item.Text)
			if t := strings.TrimSpace(item.Text); t != "" {
				rr.replyPreview = runPreview(t)
			}
			p.deliverReply(ctx, ev, act, spec, item.Text)
		})
		p.log.Info("background: stream done", "session", res.SessionID, "items", n, "err", errStr(serr))
		// A streamed turn that failed (quota, provider error) records the real
		// reason and tells the user, instead of ending silently mid-stream.
		var tf *daemonclient.ErrTurnFailed
		if errors.As(serr, &tf) {
			rr.turnErr = tf
			p.deliverReply(ctx, ev, act, spec, "⚠️ "+tf.UserFacing())
		}
	case res.Reply != "":

		rr.replyChars, rr.replyPreview = len(res.Reply), runPreview(res.Reply)
		p.deliverReply(ctx, ev, act, spec, res.Reply)
	case !res.Idempotent:
		octx, cancel := context.WithTimeout(daemonclient.WithActAs(ctx, ls.OwnerUserID), replyTimeout)
		if turnErr, aerr := p.client.AwaitTurnOutcome(octx, ls.AppID, res.SessionID, res.UserSeq); aerr == nil && turnErr != "" {
			rr.turnErr = errors.New(turnErr)
		}
		cancel()
	}
	// The turn has completed by here (streamed to done, replied, or awaited).
	// Deliver anything the agent left in the outbox, then remove it. No-op when
	// the channel can't send files or the folder is empty.
	if res.SessionID != "" && !res.Idempotent {
		p.deliverOutbox(ctx, ev, act, spec, res.SessionID, ls.OwnerUserID)
	}
	return nil
}

type runInfo struct {
	jobID, appID, triggerID, provider, adapter, sessionID, replyPreview string
	ownerUserID                                                         string
	attempt, replyChars                                                 int
	filtered, pushed                                                    bool
	turnErr                                                             error
}

func (p *ChannelProcessor) recordRun(rr runInfo, started time.Time, err error) {
	if p.store == nil {
		return
	}
	outcome, errStr := "ok", ""
	switch {
	case err != nil:
		errStr = clipStr(err.Error(), 2000)
		var rt *runner.Retryable
		if errors.As(err, &rt) {
			outcome = "retrying"
		} else {
			outcome = "failed"
		}
	case rr.turnErr != nil:
		outcome = "failed"
		errStr = clipStr(rr.turnErr.Error(), 2000)
	case rr.filtered:
		outcome = "filtered"
	case rr.pushed:
		outcome = "pushed"
	}
	rec := store.Run{
		JobID: rr.jobID, AppID: rr.appID, TriggerID: rr.triggerID,
		UserID:   rr.ownerUserID,
		Provider: rr.provider, Adapter: rr.adapter, Attempt: rr.attempt,
		Outcome: outcome, SessionID: rr.sessionID,
		ReplyChars: rr.replyChars, ReplyPreview: rr.replyPreview, Error: errStr,
		StartedAt: started.UTC(), EndedAt: time.Now().UTC(),
		DurationMs: time.Since(started).Milliseconds(),
	}
	rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e := p.store.RecordRun(rctx, rec); e != nil {
		p.log.Warn("background: record run failed", "job", rr.jobID, "err", e.Error())
	}
	if outcome == "failed" && p.pauseAfter > 0 && p.pause != nil && rr.triggerID != "" {
		if n, e := p.store.ConsecutiveFailures(rctx, rr.triggerID, p.pauseAfter); e == nil && n >= p.pauseAfter {
			p.pause(rctx, rr.triggerID, n, errStr)
		}
	}
}

func runPreview(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 280 {
		return string(r[:280]) + "…"
	}
	return s
}

func inputAttachments(refs []channels.AttachmentRef) []daemonclient.BlobRef {
	if len(refs) == 0 {
		return nil
	}
	out := make([]daemonclient.BlobRef, 0, len(refs))
	for _, a := range refs {
		if a.Hash != "" {
			out = append(out, daemonclient.BlobRef{Hash: a.Hash, Mime: a.Mime, Size: a.Size})
		}
	}
	return out
}

// maxOutboundBytes caps a single delivered file (Telegram bots accept up to
// 50 MB for documents; stay safely under it).
const maxOutboundBytes = 45 << 20

// deliveryTarget resolves the adapter + reply handle used to send something back
// for this event (mirrors deliverReply's resolution).
func deliveryTarget(ev adapter.Event, act channels.Activation) (string, map[string]any) {
	if act.Deliver != nil {
		return act.Deliver.Adapter, act.Deliver.Ref
	}
	return ev.Adapter, ev.ReplyRef
}

// deliverOutbox sends every file the agent left in the outbox folder through the
// channel, then removes it. Additive: a no-op when the channel can't send files
// or the folder is empty, so the text-reply path is unaffected.
func (p *ChannelProcessor) deliverOutbox(ctx context.Context, ev adapter.Event, act channels.Activation, spec TriggerSpec, sessionID, owner string) {
	if sessionID == "" || p.registry == nil {
		return
	}
	name, ref := deliveryTarget(ev, act)
	ad := p.registry.Get(name)
	fs, ok := ad.(adapter.FileSender)
	if !ok {
		return
	}
	octx := daemonclient.WithActAs(ctx, owner)
	entries, err := p.client.WorkspaceList(octx, spec.AppID, sessionID, channels.OutboxDir)
	if err != nil || len(entries) == 0 {
		return
	}
	for _, e := range entries {
		if e.Type != "file" {
			continue
		}
		data, rerr := p.client.WorkspaceReadFile(octx, spec.AppID, sessionID, e.Path)
		if rerr != nil {
			// Couldn't read it this time — leave it for the next run rather than
			// dropping it, and don't spam the user on a transient read error.
			continue
		}
		if len(data) == 0 {
			continue
		}

		// Attempt delivery. On any hard failure (too large, adapter error) tell
		// the user instead of failing silently, then remove the file so it
		// neither piles up in the workspace nor retries forever.
		failReason := ""
		if len(data) > maxOutboundBytes {
			failReason = fmt.Sprintf("it's too large (%d MB, max %d MB)", len(data)>>20, maxOutboundBytes>>20)
			p.log.Warn("background: outbox file too large to send", "file", e.Path, "bytes", len(data))
		} else {
			ct := mime.TypeByExtension(path.Ext(e.Name))
			if ct == "" {
				ct = "application/octet-stream"
			}
			if serr := fs.SendFile(octx, ref, adapter.OutboundFile{Filename: e.Name, ContentType: ct, Data: data}); serr != nil {
				failReason = "the channel rejected it"
				p.log.Warn("background: outbox send failed", "adapter", name, "file", e.Path, "err", serr.Error())
			}
		}

		if failReason != "" {
			if serr := ad.Send(octx, ref, "⚠️ I couldn't send the file "+e.Name+" — "+failReason+"."); serr != nil {
				p.log.Warn("background: outbox failure notice failed", "adapter", name, "err", serr.Error())
			}
		} else {
			p.log.Info("background: outbox delivered", "adapter", name, "file", e.Name)
		}
		if derr := p.client.WorkspaceDeleteFile(octx, spec.AppID, sessionID, e.Path); derr != nil {
			p.log.Warn("background: outbox delete failed", "file", e.Path, "err", derr.Error())
		}
	}
}

func clipStr(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (p *ChannelProcessor) deliverReply(ctx context.Context, ev adapter.Event, act channels.Activation, spec TriggerSpec, text string) {
	if p.registry == nil || strings.TrimSpace(text) == "" {
		return
	}
	adapterName, ref := ev.Adapter, ev.ReplyRef
	if act.Deliver != nil {
		adapterName, ref = act.Deliver.Adapter, act.Deliver.Ref
	}
	if adapterName == "" || len(ref) == 0 {
		return
	}
	ad := p.registry.Get(adapterName)
	if ad == nil {
		p.log.Warn("background: no adapter for delivery", "adapter", adapterName)
		return
	}
	if spec.SecretFilter {
		text = channels.FilterSecrets(text)
	}
	if err := ad.Send(ctx, ref, text); err != nil {

		p.log.Warn("background: delivery send failed", "adapter", adapterName, "err", err.Error())
		return
	}
	p.log.Info("background: delivered", "adapter", adapterName, "chars", len(text))
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (p *ChannelProcessor) resolveAttachments(ctx context.Context, ev adapter.Event, appID string) []daemonclient.BlobRef {
	if p.registry == nil {
		return nil
	}
	fetcher, ok := p.registry.Get(ev.Adapter).(adapter.MediaFetcher)
	if !ok {
		return nil
	}
	out := make([]daemonclient.BlobRef, 0, len(ev.Attachments))
	for _, att := range ev.Attachments {
		data, mime, err := fetcher.FetchMedia(ctx, att)
		if err != nil {
			p.log.Warn("background: fetch media failed", "provider", ev.Provider, "file", att.Filename, "err", err.Error())
			continue
		}
		if len(data) == 0 {
			continue
		}
		if mime == "" {
			mime = att.ContentType
		}
		ref, err := p.client.UploadBlob(ctx, appID, mime, data)
		if err != nil {
			p.log.Warn("background: upload media failed", "provider", ev.Provider, "err", err.Error())
			continue
		}
		out = append(out, ref)
	}
	return out
}

// configAttachments uploads a static, YAML-declared attachment on every fire
// - the counterpart to resolveAttachments (adapter-received media) for
// triggers with no inbound event of their own to carry a file (cron has no
// equivalent of a Telegram-sent photo). Uploads through the same public
// blob endpoint any chat client already uses (UploadBlob), so there's
// nothing new for the daemon to serve - it already accepts and stores this.
// cfg["attachment_uploads"] lives under the untyped ProviderConfig.Config
// map (not the typed ActivationConfig), deliberately: it survives the JSON
// round-trip through api_apps_bg.go's pushTriggersAs on an already-deployed
// daemon binary that doesn't know this key exists, where a new field on the
// typed Activation struct would silently be dropped until that daemon is
// rebuilt. Re-uploading identical bytes every fire is cheap and safe - the
// blob store is content-addressed (same hash short-circuits to a no-op).
func (p *ChannelProcessor) configAttachments(ctx context.Context, cfg map[string]any, appID, provider string) []daemonclient.BlobRef {
	raw, ok := cfg["attachment_uploads"].([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]daemonclient.BlobRef, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		b64, _ := m["data_base64"].(string)
		if b64 == "" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			p.log.Warn("background: config attachment has invalid base64", "provider", provider, "err", err.Error())
			continue
		}
		if len(data) == 0 {
			continue
		}
		mime, _ := m["mime"].(string)
		if mime == "" {
			mime = "application/octet-stream"
		}
		ref, err := p.client.UploadBlob(ctx, appID, mime, data)
		if err != nil {
			p.log.Warn("background: upload config attachment failed", "provider", provider, "err", err.Error())
			continue
		}
		out = append(out, ref)
	}
	return out
}

func (p *ChannelProcessor) keepTyping(ctx context.Context, ev adapter.Event) func() {
	if p.registry == nil || len(ev.ReplyRef) == 0 {
		return nil
	}
	typer, ok := p.registry.Get(ev.Adapter).(adapter.Typer)
	if !ok {
		return nil
	}
	stop := make(chan struct{})
	go func() {
		defer safego.Recover("channel.keepTyping")
		t := time.NewTicker(6 * time.Second)
		defer t.Stop()
		_ = typer.Typing(ctx, ev.ReplyRef)
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				_ = typer.Typing(ctx, ev.ReplyRef)
			}
		}
	}()
	return func() { close(stop) }
}

func (p *ChannelProcessor) pumpApprovals(ctx context.Context, ev adapter.Event, appID, sessionID string) func() {
	if p.registry == nil || len(ev.ReplyRef) == 0 {
		return nil
	}
	prompter, ok := p.registry.Get(ev.Adapter).(adapter.Prompter)
	if !ok {
		return nil
	}
	pctx, cancel := context.WithCancel(ctx)
	var (
		mu      sync.Mutex
		handled = map[string]bool{}
		wg      sync.WaitGroup
	)
	pollEvery := p.approvalPoll
	if pollEvery <= 0 {
		pollEvery = approvalPollEvery
	}
	go func() {
		defer safego.Recover("channel.pumpApprovals")
		t := time.NewTicker(pollEvery)
		defer t.Stop()
		for {
			select {
			case <-pctx.Done():
				return
			case <-t.C:
			}
			aps, err := p.client.PendingApprovals(pctx, appID, sessionID)
			if err != nil {
				continue
			}
			for _, ap := range aps {
				if ap.ApprovalID == "" {
					continue
				}
				mu.Lock()
				seen := handled[ap.ApprovalID]
				if !seen {
					handled[ap.ApprovalID] = true
				}
				mu.Unlock()
				if seen {
					continue
				}
				wg.Add(1)
				go func(ap daemonclient.Approval) {
					defer safego.Recover("channel.handleApproval")
					defer wg.Done()
					p.handleApproval(pctx, prompter, ev.ReplyRef, appID, sessionID, ap)
				}(ap)
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}

func (p *ChannelProcessor) handleApproval(ctx context.Context, prompter adapter.Prompter, replyRef map[string]any, appID, sessionID string, ap daemonclient.Approval) {
	req, ok := buildPromptRequest(replyRef, ap)
	if !ok {
		p.log.Info("background: approval not expressible in channel, deferring to web/CLI",
			"kind", ap.Kind, "approval", ap.ApprovalID)
		return
	}
	resp, err := prompter.Prompt(ctx, req)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("background: approval prompt failed", "approval", ap.ApprovalID, "err", err.Error())
		}
		return
	}
	action, reason := mapPromptResponse(ap, resp)
	if err := p.client.ResolveApproval(ctx, appID, sessionID, ap.ApprovalID, action, reason); err != nil {
		p.log.Warn("background: resolve approval failed", "approval", ap.ApprovalID, "err", err.Error())
		return
	}
	p.log.Info("background: approval resolved in channel",
		"kind", ap.Kind, "approval", ap.ApprovalID, "action", action, "by", resp.UserID)
}

func buildPromptRequest(replyRef map[string]any, ap daemonclient.Approval) (adapter.PromptRequest, bool) {
	switch ap.Kind {
	case "question":
		if truthy(ap.Payload["allow_multiple"]) || hasForm(ap.Payload) {
			return adapter.PromptRequest{}, false
		}
		choices := stringSlice(ap.Payload["choices"])
		if len(choices) > maxButtonChoices {
			return adapter.PromptRequest{}, false
		}
		req := adapter.PromptRequest{
			ReplyRef: replyRef,
			Title:    "❓ Question",
			Body:     questionBody(ap),
		}
		for _, ch := range choices {
			req.Options = append(req.Options, adapter.PromptOption{ID: ch, Label: truncate(ch, 80), Style: "secondary"})
		}

		if len(choices) == 0 || truthy(ap.Payload["allow_custom"]) {
			req.AllowText = true
			req.TextLabel = "Votre réponse"
			req.TextPlaceholder = strVal(ap.Payload["placeholder"])
			req.Multiline = truthy(ap.Payload["multiline"])
		}
		return req, true
	default:
		return adapter.PromptRequest{
			ReplyRef: replyRef,
			Title:    "🔒 Approbation requise",
			Body:     toolBody(ap),
			Options: []adapter.PromptOption{
				{ID: "grant", Label: "✅ Approuver", Style: "primary"},
				{ID: "deny", Label: "❌ Refuser", Style: "danger"},
			},
		}, true
	}
}

func mapPromptResponse(ap daemonclient.Approval, resp adapter.PromptResponse) (action, reason string) {
	if strings.TrimSpace(resp.Text) != "" {
		return "grant", resp.Text
	}
	if ap.Kind == "question" {
		return "grant", resp.OptionID
	}
	action = resp.OptionID
	if action == "" {
		action = "deny"
	}
	reason = "via channel"
	if resp.UserID != "" {
		reason = "via channel (user " + resp.UserID + ")"
	}
	return action, reason
}

func toolBody(ap daemonclient.Approval) string {
	var b strings.Builder
	if ap.ToolName != "" {
		fmt.Fprintf(&b, "**Outil :** `%s`", ap.ToolName)
	}
	if ap.RiskLevel != "" {
		fmt.Fprintf(&b, "  · risque **%s**", ap.RiskLevel)
	}
	if ap.Reason != "" {
		b.WriteByte('\n')
		b.WriteString(ap.Reason)
	}
	p := ap.ToolParams
	if path := strVal(p["path"]); path != "" {
		fmt.Fprintf(&b, "\n📄 `%s`", baseName(path))
	}
	if code, lang := codeParam(p); code != "" {
		fmt.Fprintf(&b, "\n```%s\n%s\n```", lang, clipCode(code, 24, 1400))
	} else if kv := scalarParams(p); kv != "" {
		fmt.Fprintf(&b, "\n%s", kv)
	}
	if b.Len() == 0 {
		return "L'agent demande l'autorisation d'exécuter une action."
	}
	return sanitizeForChannel(b.String())
}

func sanitizeForChannel(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func baseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func codeParam(p map[string]any) (string, string) {
	if c := strVal(p["content"]); c != "" {
		return c, langFromPath(strVal(p["path"]))
	}
	if c := strVal(p["command"]); c != "" {
		return c, "bash"
	}
	if c := strVal(p["text"]); c != "" {
		return c, ""
	}
	return "", ""
}

func langFromPath(path string) string {
	dot := strings.LastIndexByte(path, '.')
	if dot < 0 {
		return ""
	}
	switch strings.ToLower(path[dot+1:]) {
	case "py":
		return "python"
	case "go":
		return "go"
	case "js", "mjs", "cjs":
		return "javascript"
	case "ts", "tsx":
		return "typescript"
	case "json":
		return "json"
	case "yaml", "yml":
		return "yaml"
	case "sh", "bash":
		return "bash"
	case "md":
		return "markdown"
	case "html", "htm":
		return "html"
	case "css":
		return "css"
	case "sql":
		return "sql"
	case "rs":
		return "rust"
	case "java":
		return "java"
	case "rb":
		return "ruby"
	case "php":
		return "php"
	case "toml":
		return "toml"
	default:
		return ""
	}
}

func clipCode(s string, maxLines, maxChars int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	hidden := 0
	if len(lines) > maxLines {
		hidden = len(lines) - maxLines
		lines = lines[:maxLines]
	}
	out := strings.Join(lines, "\n")
	if len([]rune(out)) > maxChars {
		out = truncate(out, maxChars)
	}
	if hidden > 0 {
		out += fmt.Sprintf("\n… (+%d lignes)", hidden)
	}
	return out
}

func scalarParams(p map[string]any) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		switch k {
		case "path", "content", "command", "text":
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		var vs string
		if s, ok := p[k].(string); ok {
			vs = s
		} else {
			raw, _ := json.Marshal(p[k])
			vs = string(raw)
		}
		fmt.Fprintf(&b, "• %s: %s\n", k, truncate(vs, 120))
	}
	return strings.TrimRight(b.String(), "\n")
}

func questionBody(ap daemonclient.Approval) string {
	body := ap.Reason
	if c := strVal(ap.Payload["content"]); c != "" && c != body {
		if body != "" {
			body += "\n\n"
		}
		body += c
	}
	if body == "" {
		body = "L'agent te pose une question."
	}
	return body
}

func truthy(v any) bool { b, _ := v.(bool); return b }

func hasForm(p map[string]any) bool {
	if p == nil {
		return false
	}
	switch f := p["form"].(type) {
	case []any:
		return len(f) > 0
	case map[string]any:
		return len(f) > 0
	}
	return false
}

func strVal(v any) string { s, _ := v.(string); return s }

func stringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		if s, ok := e.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func (p *ChannelProcessor) loadSpec(ctx context.Context, job store.Job) (TriggerSpec, error) {
	if job.TriggerID == "" {
		return TriggerSpec{}, errors.New("job has no trigger")
	}
	tr, err := p.store.GetTrigger(ctx, job.TriggerID)
	if err != nil {
		return TriggerSpec{}, fmt.Errorf("load trigger %q: %w", job.TriggerID, err)
	}
	var spec TriggerSpec
	if err := json.Unmarshal([]byte(tr.ConfigJSON), &spec); err != nil {
		return TriggerSpec{}, fmt.Errorf("decode trigger config: %w", err)
	}
	if spec.AppID == "" {
		spec.AppID = job.AppID
	}
	return spec, nil
}

func backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := time.Duration(attempts) * 5 * time.Second
	if d > 30*time.Second {
		return 30 * time.Second
	}
	return d
}

func (p *ChannelProcessor) SetAutoPause(after int, pause func(ctx context.Context, triggerID string, failures int, reason string)) {
	p.pauseAfter, p.pause = after, pause
}
