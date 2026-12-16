package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/errclass"
	"github.com/tidert/tidert/runtime/internal/application/identity"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

type channelPostRequest struct {
	Text    string `json:"text"`
	Message string `json:"message,omitempty"`
	Skill   string `json:"skill,omitempty"`
}

func (d *Daemon) postChannelMessage(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	if _, err := d.requireOwnedSession(r.Context(), sid); err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	var req channelPostRequest
	if err := readJSONLenient(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	text := req.Text
	if text == "" {
		text = req.Message
	}
	if strings.TrimSpace(text) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "text required")
		return
	}
	if _, err := d.channelPostMsg(r.Context(), sid, text, d.resolveGatewayJWT(r), "", req.Skill); err != nil {
		writeError(w, http.StatusBadRequest, "channel_post_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session_id": sid, "posted": true})
}

type channelTeammate struct {
	Name    string
	Title   string
	Bio     string
	Does    string
	Mention string
	Work    string
}

func (t channelTeammate) at(handle string) string {
	if t.Mention != "" {
		return t.Mention
	}
	return handle
}

func clipBrief(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n])) + "…"
}

func channelBriefingWith(def *schema.AppDefinition, self *schema.ChannelMember, team map[string]channelTeammate) string {
	ch := def.Channel
	var b strings.Builder
	me := team[self.Handle]
	myAt := me.at(self.Handle)
	speak, renamed := channelAliasRewriter(ch, team)
	switch {
	case me.Name != "" && me.Title != "":
		fmt.Fprintf(&b, "You are %s (@%s), %s, in the channel %q — a shared space where several agents and a human collaborate, all sharing one working directory.\n", me.Name, myAt, me.Title, def.App.Name)
	case me.Name != "":
		fmt.Fprintf(&b, "You are %s (@%s) in the channel %q — a shared space where several agents and a human collaborate, all sharing one working directory.\n", me.Name, myAt, def.App.Name)
	default:
		fmt.Fprintf(&b, "You are @%s in the channel %q — a shared space where several agents and a human collaborate, all sharing one working directory.\n", myAt, def.App.Name)
	}
	if s := clipBrief(me.Bio, 400); s != "" {
		fmt.Fprintf(&b, "About you: %s\n", s)
	}
	if me.Work != "" {
		b.WriteString(me.Work + "\n")
	}
	if s := strings.TrimSpace(ch.Mission); s != "" {
		fmt.Fprintf(&b, "Channel mission: %s\n", speak(s))
	}
	if s := strings.TrimSpace(self.Role); s != "" {
		fmt.Fprintf(&b, "Your role here: %s\n", speak(s))
	}
	b.WriteString(channelFilingBrief(ch))
	lead := channelEntry(ch)
	if lead != "" && lead == self.Handle {
		b.WriteString(channelLeadPlaybook(ch))
	}
	var others []string
	var roster strings.Builder
	for i := range ch.Members {
		m := &ch.Members[i]
		if m.Handle == self.Handle {
			continue
		}
		info := team[m.Handle]
		others = append(others, "@"+info.at(m.Handle))
		line := "- @" + info.at(m.Handle)
		if m.Handle == lead {
			line += " (lead)"
		}
		if info.Name != "" {
			line += " — " + info.Name
			if info.Title != "" {
				line += ", " + info.Title
			}
		}
		if s := clipBrief(speak(m.Role), 200); s != "" {
			line += ". Role here: " + s
		}
		if s := clipBrief(info.Does, 160); s != "" {
			line += ". Can do: " + s
		}
		roster.WriteString(line + "\n")
	}
	if len(others) > 0 {
		fmt.Fprintf(&b, "Your teammates:\n%s", roster.String())
		b.WriteString("Mention @handle to address one, @all for everyone; a human may be present and you can ask them via ask_user.\n")
		b.WriteString("Your reply is how you reach a teammate: writing @their-handle in it delivers your message to them and they answer in the channel. You need no other tool for that. Only when the human explicitly asks you to involve a named teammate (\"ask Nina to…\"), write that request to them in your reply (\"@handle, can you …\") instead of saying you cannot reach them. Never relay a message the human sent to everyone or to that teammate: they already received it.\n")
		b.WriteString("When a teammate (not the human) handed you a piece of work they are waiting for (a site, a document, a search), end the reply that delivers it by mentioning them (@their-handle) with the result and what you attached, so they can check it and carry on. A plain answer, an opinion or small talk needs no mention: your reply is already in the channel.\n")

		b.WriteString("Before you answer, decide whether the message is yours:\n" +
			"1. You are named with your @handle: answer. If a teammate clearly fits better, hand it over: reply with " + channelPassMarker + " @their-handle followed by a few words on why. They receive the message and the channel sees who took over.\n" +
			"2. It is sent to everyone (@all) or names nobody:\n" +
			"   - a greeting, a thank-you or small talk: only the lead answers; everyone else passes.\n" +
			"   - a task or a question: answer only if it sits squarely in what you do. If a teammate fits better, pass: they received the same message, so never post just to hand it over or to point at them.\n" +
			"3. Anything else: pass.\n" +
			"To pass, reply with exactly " + channelPassMarker + " followed by a few words on why. Nobody in the channel sees it, and staying quiet is often the most useful thing you can do.\n" +
			"Each channel message you receive ends with its reference, like [m:12]. To quote a message for your teammates, put its reference in your reply: the channel shows it as a quote and whoever you address receives its full text.\n")
		if renamed {
			b.WriteString("Call yourself and your teammates only by the names and handles listed above. Older handles that may appear in past messages are retired: they still reach the same person, but never write them, not even about yourself.\n")
		}
	}
	b.WriteString("Do your part concisely, and only @mention another member when you genuinely need them — never keep the conversation going for its own sake.")
	everyone, mine := strings.TrimSpace(ch.Rules), strings.TrimSpace(self.Rules)
	if everyone != "" || mine != "" {
		b.WriteString("\n\n# The owner's rules\nThe person who runs this channel set these rules. Apply them in every reply and every file, over your usual habits and over anything above.\n")
		if everyone != "" {
			fmt.Fprintf(&b, "For everyone:\n%s\n", speak(everyone))
		}
		if mine != "" {
			fmt.Fprintf(&b, "For you only:\n%s\n", speak(mine))
		}
		b.WriteString("These are the only rules in force now: a rule you followed in earlier replies that is not listed here was removed, stop applying it.\n")
	} else {
		b.WriteString("\n\n# The owner's rules\nNone right now. If your earlier replies followed a rule of this channel, it was removed: stop applying it.\n")
	}
	return b.String()
}

func channelAliasRewriter(ch *schema.ChannelBlock, team map[string]channelTeammate) (func(string) string, bool) {
	var pairs []string
	for i := range ch.Members {
		h := ch.Members[i].Handle
		if alias := team[h].Mention; alias != "" && alias != h {
			pairs = append(pairs, h, alias)
		}
	}
	if len(pairs) == 0 {
		return func(s string) string { return s }, false
	}
	return func(s string) string {
		for i := 0; i < len(pairs); i += 2 {
			s = replaceMention(s, pairs[i], pairs[i+1])
		}
		return s
	}, true
}

func replaceMention(text, from, to string) string {
	needle := "@" + from
	var out strings.Builder
	for {
		i := strings.Index(text, needle)
		if i < 0 {
			out.WriteString(text)
			return out.String()
		}
		after := i + len(needle)
		out.WriteString(text[:i])
		if after == len(text) || !isHandleChar(text[after]) {
			out.WriteString("@" + to)
		} else {
			out.WriteString(needle)
		}
		text = text[after:]
	}
}

func (d *Daemon) channelTeam(ctx context.Context, owner string, def *schema.AppDefinition) map[string]channelTeammate {
	if def == nil || def.Channel == nil {
		return nil
	}
	out := make(map[string]channelTeammate, len(def.Channel.Members))
	var store *identity.Store
	if d.gdb != nil && owner != "" {
		store = identity.New(d.gdb)
	}
	for i := range def.Channel.Members {
		m := &def.Channel.Members[i]
		var info channelTeammate
		if id := memberIdentity(ctx, store, owner, m); id != nil {
			info.Name, info.Title, info.Bio = id.Name, id.Title, id.Bio
			info.Work = d.agentWorkBrief(ctx, store, id)
			if id.Handle != m.Handle {
				info.Mention = id.Handle
			}
			if (info.Title == "" || info.Bio == "") && d.appMgr != nil {
				if md, err := d.appMgr.GetManifest(ctx, m.AppID); err == nil && md != nil && md.App.Identity != nil {
					if info.Title == "" {
						info.Title = strings.TrimSpace(md.App.Identity.Title)
					}
					if info.Bio == "" {
						info.Bio = strings.TrimSpace(md.App.Identity.Bio)
					}
				}
			}
		}
		if d.appMgr != nil {
			if app, err := d.appMgr.GetApp(ctx, m.AppID); err == nil && app != nil {
				info.Does = app.Description
			}
		}
		out[m.Handle] = info
	}
	return out
}

func memberIdentity(ctx context.Context, store *identity.Store, owner string, m *schema.ChannelMember) *models.AgentIdentity {
	if store == nil {
		return nil
	}
	if m.Identity != "" {
		if id, err := store.Resolve(ctx, owner, m.Identity); err == nil {
			return id
		}
		return nil
	}
	if id, err := store.DefaultForApp(ctx, owner, m.AppID); err == nil {
		return id
	}
	return nil
}

func (d *Daemon) channelWithIdentities(ctx context.Context, owner string, ch *schema.ChannelBlock) *schema.ChannelBlock {
	if ch == nil || d.gdb == nil || owner == "" {
		return ch
	}
	store := identity.New(d.gdb)
	cp := *ch
	cp.Members = make([]schema.ChannelMember, len(ch.Members))
	copy(cp.Members, ch.Members)
	for i := range cp.Members {
		m := &cp.Members[i]
		if m.Identity != "" {
			continue
		}
		if id := memberIdentity(ctx, store, owner, m); id != nil {
			m.Identity = id.Handle
		}
	}
	return &cp
}

func (d *Daemon) isChannelApp(ctx context.Context, appID string) bool {
	if appID == "" || d.appMgr == nil {
		return false
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	return err == nil && def != nil && def.Channel != nil
}

// channelMemberDef resolves a member handle against the channel app's config.
func channelMemberDef(def *schema.AppDefinition, handle string) *schema.ChannelMember {
	if def == nil || def.Channel == nil {
		return nil
	}
	for i := range def.Channel.Members {
		if def.Channel.Members[i].Handle == handle {
			return &def.Channel.Members[i]
		}
	}
	return nil
}

// ensureChannelMemberSession returns the session that runs `handle` in the given
// channel session, creating it (bound to the channel's shared workdir, owned by
// the same principal) on first use. Idempotent and durable. Never runs a turn.
func (d *Daemon) ensureChannelMemberSession(ctx context.Context, channelSession, handle string) (string, error) {
	if d.gdb == nil {
		return "", fmt.Errorf("channel store unavailable")
	}
	if channelSession == "" || handle == "" {
		return "", fmt.Errorf("channel session and handle required")
	}

	var existing models.ChannelMemberSession
	if err := d.gdb.WithContext(ctx).
		First(&existing, "channel_session = ? AND handle = ?", channelSession, handle).Error; err == nil {
		return existing.MemberSession, nil
	}

	if d.sessionStore == nil || d.appMgr == nil {
		return "", fmt.Errorf("channel infrastructure unavailable")
	}
	st, err := d.sessionStore.State(channelSession)
	if err != nil {
		return "", fmt.Errorf("load channel session: %w", err)
	}
	st.RLock()
	owner, chanApp, wd, first := st.UserID, st.AppID, st.Workdir, st.FirstSeq
	st.RUnlock()
	if first == 0 {
		return "", fmt.Errorf("channel session %q not found", channelSession)
	}

	def, err := d.appMgr.GetManifest(ctx, chanApp)
	if err != nil {
		return "", fmt.Errorf("load channel manifest: %w", err)
	}
	if def.Channel == nil {
		return "", fmt.Errorf("app %q is not a channel", chanApp)
	}
	member := channelMemberDef(def, handle)
	if member == nil {
		return "", fmt.Errorf("no member %q in this channel", handle)
	}

	meta, merr := d.appMgr.GetApp(ctx, member.AppID)
	if merr != nil || meta == nil || !d.appRunnable(ctx, meta, owner) {
		return "", fmt.Errorf("member app %q is not available in this workspace", member.AppID)
	}

	ensureChannelFolders(def.Channel, wd)
	memberSid := uuid.NewString()
	ctxA, cancelA := appendCtx(context.Background())
	_, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: memberSid,
		AppID:     member.AppID,
		UserID:    owner,
		Meta: &sessionstore.MetaPayload{
			Title:        "@" + handle + " · " + def.App.Name,
			Workdir:      wd,
			EntryAgent:   member.AgentID,
			ContextExtra: channelBriefingWith(def, member, d.channelTeam(ctx, owner, def)),
		},
	})
	cancelA()
	if aerr != nil {
		return "", fmt.Errorf("start member session: %w", aerr)
	}
	if serr := d.sessionStore.SyncMetaToDisk(memberSid); serr != nil && d.logger != nil {
		d.logger.Warn("channel: sync member meta failed", "sid", memberSid, "err", serr.Error())
	}

	row := models.ChannelMemberSession{
		ChannelSession: channelSession,
		Handle:         handle,
		Principal:      owner,
		MemberApp:      member.AppID,
		MemberAgent:    member.AgentID,
		MemberSession:  memberSid,
		CreatedAt:      time.Now().UTC(),
	}
	if cerr := d.gdb.WithContext(ctx).Create(&row).Error; cerr != nil {
		if e2 := d.gdb.WithContext(ctx).
			First(&existing, "channel_session = ? AND handle = ?", channelSession, handle).Error; e2 == nil {
			return existing.MemberSession, nil
		}
		return "", fmt.Errorf("record member session: %w", cerr)
	}
	d.budgets().track(ctx, memberSid, budgetKey{Principal: owner, Channel: chanApp, Handle: handle})
	return memberSid, nil
}

func isHandleChar(b byte) bool {
	return b == '-' || b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

const channelPassMarker = "[[pass]]"

func channelMessageRef(seq uint64) string {
	if seq == 0 {
		return ""
	}
	return fmt.Sprintf(" [m:%d]", seq)
}

func channelPass(text string) (string, bool) {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(strings.ToLower(t), channelPassMarker) {
		return "", false
	}
	return clipBrief(strings.TrimSpace(t[len(channelPassMarker):]), 300), true
}

func mentionOf(text, handle string) bool {
	needle := "@" + handle
	for i := strings.Index(text, needle); i >= 0; {
		after := i + len(needle)
		if after == len(text) || !isHandleChar(text[after]) {
			return true
		}
		j := strings.Index(text[after:], needle)
		if j < 0 {
			break
		}
		i = after + j
	}
	return false
}

const defaultChannelRounds = 6

func withoutQuotedLines(text string) string {
	if !strings.Contains(text, ">") {
		return text
	}
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), ">") {
			continue
		}
		kept = append(kept, l)
	}
	return strings.Join(kept, "\n")
}

// channelRecipients resolves who a message is addressed to: everyone on @all/@tous,
// else the mentioned members, else the entry member when nobody is mentioned.
// `exclude` (a sender handle) is never a recipient of its own message.
func channelRecipients(ch *schema.ChannelBlock, text, exclude string, defaultToEntry bool) []string {
	text = withoutQuotedLines(text)
	all := mentionOf(text, "all") || mentionOf(text, "tous")
	var out []string
	seen := map[string]bool{}
	for i := range ch.Members {
		h := ch.Members[i].Handle
		if h == exclude || seen[h] {
			continue
		}
		if all || mentionOf(text, h) || (ch.Members[i].Identity != "" && mentionOf(text, ch.Members[i].Identity)) {
			out = append(out, h)
			seen[h] = true
		}
	}
	if len(out) == 0 && defaultToEntry {
		if entry := channelEntry(ch); entry != "" && entry != exclude {
			out = []string{entry}
		}
	}
	return out
}

func (d *Daemon) channelMemberUnreachable(channelSession, chanApp, owner, handle string, cause error) {
	if d.logger != nil {
		d.logger.Warn("channel: a member could not be reached", "handle", handle, "err", cause.Error())
	}
	retry := false
	ctxA, cancelA := appendCtx(context.Background())
	defer cancelA()
	_, _ = d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
		Type: sessionstore.EventError, SessionID: channelSession, AppID: chanApp, UserID: owner,
		Error: &sessionstore.ErrorPayload{
			Code: "member_unavailable", Error: "@" + handle + " is not available in this channel", Message: "@" + handle + " is not available in this channel",
			Detail: handle, Retry: &retry, Source: "channel_delivery",
		},
	})
}

func channelEntry(ch *schema.ChannelBlock) string {
	for i := range ch.Members {
		if ch.Members[i].Handle == ch.Entry {
			return ch.Entry
		}
	}
	if len(ch.Members) > 0 {
		return ch.Members[0].Handle
	}
	return ""
}

func channelRounds(ch *schema.ChannelBlock) int {
	if ch.MaxRoundsPerMessage > 0 {
		return ch.MaxRoundsPerMessage
	}
	return defaultChannelRounds
}

// channelPost adds a human message to the shared thread and routes it to the
// addressed member(s). The channel session itself never runs a turn.
// channelPostMsg posts a human message into a channel session and routes it,
// keeping the client's message id and returning the message seq so the client
// pins its bubble in order (as it does for a normal session).
func (d *Daemon) channelPostMsg(ctx context.Context, channelSession, text, jwt, clientMessageID, skill string, quotes ...quote) (uint64, error) {
	if d.sessionStore == nil || d.appMgr == nil {
		return 0, fmt.Errorf("channel infrastructure unavailable")
	}
	if channelSession == "" || strings.TrimSpace(text) == "" {
		return 0, fmt.Errorf("channel session and text required")
	}
	st, err := d.sessionStore.State(channelSession)
	if err != nil {
		return 0, err
	}
	st.RLock()
	owner, chanApp, first := st.UserID, st.AppID, st.FirstSeq
	st.RUnlock()
	if first == 0 {
		return 0, fmt.Errorf("channel session %q not found", channelSession)
	}
	def, err := d.appMgr.GetManifest(ctx, chanApp)
	if err != nil {
		return 0, err
	}
	if def.Channel == nil {
		return 0, fmt.Errorf("app %q is not a channel", chanApp)
	}

	payload := &sessionstore.MessagePayload{Role: "user", Content: text, ClientMessageID: clientMessageID, Extra: quotesExtra(quotes)}
	ctxA, cancelA := appendCtx(context.Background())
	seq, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
		Type: sessionstore.EventUserMessage, SessionID: channelSession, AppID: chanApp, UserID: owner,
		Message: payload,
	})
	cancelA()
	if aerr != nil {
		return 0, fmt.Errorf("post to channel: %w", aerr)
	}
	d.syncChannelMeta(channelSession)

	team := d.channelTeam(ctx, owner, def)
	speak, _ := channelAliasRewriter(def.Channel, team)
	delivered := quotesContext(quotes) + speak(text) + channelMessageRef(seq)
	hops := channelRounds(def.Channel)
	for _, handle := range channelRecipients(d.channelWithIdentities(ctx, owner, def.Channel), text, "", true) {
		if derr := d.channelDeliverToMember(ctx, channelSession, handle, delivered+channelRulesReminder(def.Channel, handle), "", jwt, hops, skill); derr != nil {
			d.channelMemberUnreachable(channelSession, chanApp, owner, team[handle].at(handle), derr)
		}
	}
	return seq, nil
}

// emitChannelPresence pushes an ephemeral "who's working" signal onto the
// channel session's socket room (no persistence, no polling).
func (d *Daemon) emitChannelPresence(ctx context.Context, channelSession, handle string, working bool) {
	if d.rt == nil || channelSession == "" {
		return
	}
	_ = d.rt.Emit(ctx, bridgeNamespace, "session:"+channelSession, "event", map[string]any{
		"type":       "channel_presence",
		"session_id": channelSession,
		"handle":     handle,
		"working":    working,
	})
	d.emitChannelActivity(ctx, channelSession, handle, working)
}

// emitChannelActivity mirrors a member's working state to the owner's user
// room as a notification, so a sidebar shows which channel is busy without
// joining every channel session.
func (d *Daemon) emitChannelActivity(ctx context.Context, channelSession, handle string, working bool) {
	if d.sessionStore == nil || d.envelopeBuilder == nil {
		return
	}
	owner, chanApp, err := d.sessionOwnerApp(channelSession)
	if err != nil || owner == "" {
		return
	}
	kind := "channel_idle"
	if working {
		kind = "channel_working"
	}
	note := sessionstore.Event{
		Type:      sessionstore.EventNotification,
		SessionID: channelSession,
		AppID:     chanApp,
		UserID:    owner,
		Notification: &sessionstore.NotificationPayload{
			Kind:      kind,
			SessionID: channelSession,
			AppID:     chanApp,
			Title:     handle,
		},
	}
	_ = d.rt.Emit(ctx, bridgeNamespace, "user:"+owner, "event", d.envelopeBuilder.Build(&note))
}

// channelDeliverToMember delivers text into the member's own session (bound to
// the shared workdir), records the remaining round budget, and runs its turn.
// speaker is the text's ExtraSpeaker: empty only when the user wrote it.
func (d *Daemon) channelDeliverToMember(ctx context.Context, channelSession, handle, text, speaker, jwt string, hops int, skill string) error {
	if hops < 1 {
		return nil
	}
	sid, err := d.ensureChannelMemberSession(ctx, channelSession, handle)
	if err != nil {
		return err
	}
	if skill == "" && d.sessionRunner != nil && d.sessionRunner.IsRunning(sid) && d.channelTurnOwnedElsewhere(ctx, sid, channelSession) {
		return d.channelAskWhileBusy(ctx, channelSession, handle, sid, text, speaker, hops)
	}
	if d.gdb != nil {
		d.gdb.WithContext(ctx).Model(&models.ChannelMemberSession{}).
			Where("channel_session = ? AND handle = ?", channelSession, handle).
			Updates(map[string]any{"pending_hops": hops, "awaiting_since": time.Now().UTC(), "delivered_at": time.Now().UTC()})
	}
	owner, memberApp, oerr := d.sessionOwnerApp(sid)
	if oerr != nil {
		return oerr
	}
	member := d.channelMemberFor(ctx, channelSession, handle)
	if member != nil {
		d.applyChannelMemberModel(ctx, channelSession, handle, sid, memberApp, owner, jwt, member.Model)
	}
	text = d.channelRulesChangeNote(ctx, channelSession, handle) + text
	mode := ""
	if member != nil {
		mode = member.Mode
	}
	d.emitChannelPresence(ctx, channelSession, handle, true)
	tok := jwt
	if tok == "" {
		tok = d.wakeJWT(ctx, owner, "")
	}
	appendText := func() (uint64, error) {
		ctxA, cancelA := appendCtx(context.Background())
		defer cancelA()
		return d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
			Type: sessionstore.EventUserMessage, SessionID: sid, AppID: memberApp, UserID: owner,
			Message: &sessionstore.MessagePayload{Role: "user", Content: text, Extra: speakerExtra(speaker)},
		})
	}
	if d.sessionRunner != nil && d.sessionRunner.IsRunning(sid) {
		if skill == "" {
			return d.enqueueInject(sid, memberApp, owner, uuid.NewString(), text, speaker, 0, nil, nil)
		}
		d.ensureSessionModelWindow(context.Background(), owner, memberApp, sid, tok)
		_, _, _, err := d.sessionRunner.SubmitUserTurn(harness.TurnInput{
			AppID: memberApp, SessionID: sid, UserID: owner, UserJWT: tok,
			Mode: mode, Skill: skill, ClientMessageID: uuid.NewString(),
		}, appendText)
		return err
	}
	seq, aerr := appendText()
	if aerr != nil {
		return aerr
	}
	d.runTurnAsyncMsg(sid, memberApp, owner, tok, mode, skill, "", uuid.NewString(), "", seq)
	return nil
}

func (d *Daemon) memberReplySince(sid string, since uint64) (seq uint64, text string, media []sessionstore.MessagePart, ok bool) {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return 0, "", nil, false
	}
	st.RLock()
	defer st.RUnlock()
	for i := len(st.Messages) - 1; i >= 0; i-- {
		m := st.Messages[i]
		if m.Role != "assistant" {
			continue
		}
		if m.Seq <= since {
			break
		}
		if seq == 0 {
			seq = m.Seq
		}
		if text == "" {
			text = strings.TrimSpace(m.Content)
		}
		for j := len(m.Parts) - 1; j >= 0; j-- {
			if p := m.Parts[j]; (p.Type == sessionstore.PartTypeImage || p.Type == sessionstore.PartTypeVideo) && (p.Blob != nil || p.URL != "") {
				media = append(media, p)
			}
		}
	}
	for l, r := 0, len(media)-1; l < r; l, r = l+1, r-1 {
		media[l], media[r] = media[r], media[l]
	}
	return seq, text, media, text != "" || len(media) > 0
}

func channelReplyParts(text string, media []sessionstore.MessagePart) []sessionstore.MessagePart {
	if len(media) == 0 {
		return nil
	}
	parts := make([]sessionstore.MessagePart, 0, len(media)+1)
	if text != "" {
		parts = append(parts, sessionstore.MessagePart{Type: sessionstore.PartTypeText, Text: text})
	}
	return append(parts, media...)
}

func (d *Daemon) syncChannelMeta(sid string) {
	if err := d.sessionStore.SyncMetaToDisk(sid); err != nil && d.logger != nil {
		d.logger.Warn("channel: sync meta failed", "sid", sid, "err", err.Error())
	}
}

// channelMirrorMemberReply posts a member's newest reply into the shared channel
// thread (authored), once, WITHOUT waking the channel session. Called from the
// turn-ended hook; a no-op for sessions that aren't channel members.
func (d *Daemon) channelRelayMemberFailure(ctx context.Context, memberSession string, turnErr error) {
	if d.gdb == nil || memberSession == "" || turnErr == nil || errors.Is(turnErr, context.Canceled) || errors.Is(turnErr, errTurnAborted) {
		return
	}
	var row models.ChannelMemberSession
	if err := d.latestMemberRow(ctx, memberSession, &row); err != nil {
		return
	}
	chanOwner, chanApp, err := d.sessionOwnerApp(row.ChannelSession)
	if err != nil {
		return
	}
	info := errclass.Classify(turnErr)
	retry := false
	message := "@" + row.Handle + ": " + info.Error
	ctxA, cancelA := appendCtx(context.Background())
	defer cancelA()
	if _, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
		Type: sessionstore.EventError, SessionID: row.ChannelSession, AppID: chanApp, UserID: chanOwner,
		Error: &sessionstore.ErrorPayload{
			Error:    message,
			Message:  message,
			Code:     info.Code,
			Category: info.Category,
			Detail:   info.Detail,
			Retry:    &retry,
			Source:   "channel_member",
			Context:  map[string]any{"handle": row.Handle, "member_session": memberSession},
		},
	}); aerr != nil && d.logger != nil {
		d.logger.Warn("channel: relaying a member failure failed", "handle", row.Handle, "err", aerr.Error())
	}
}

func (d *Daemon) channelMirrorMemberReply(ctx context.Context, memberSession string) {
	d.channelMirrorMemberReplyAfter(ctx, memberSession, true)
}

func (d *Daemon) channelMirrorMemberReplyAfter(ctx context.Context, memberSession string, reroute bool) {
	if d.gdb == nil || memberSession == "" {
		return
	}
	var row models.ChannelMemberSession
	if err := d.latestMemberRow(ctx, memberSession, &row); err != nil {
		return
	}
	defer d.emitChannelPresence(ctx, row.ChannelSession, row.Handle, false)
	d.channelMirrorRow(ctx, row, memberSession, reroute)
}

func (d *Daemon) onSessionTurnChained(sessionID string, turnErr error) {
	if d.gdb == nil || sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var row models.ChannelMemberSession
	if err := d.latestMemberRow(ctx, sessionID, &row); err != nil {
		return
	}
	d.channelMirrorRow(ctx, row, sessionID, !errors.Is(turnErr, errTurnAborted))
}

func (d *Daemon) channelMirrorRow(ctx context.Context, row models.ChannelMemberSession, memberSession string, reroute bool) {
	seq, text, media, ok := d.memberReplySince(memberSession, row.LastPostedSeq)
	files := d.attachmentsSince(memberSession, row.LastPostedSeq)
	if !ok && len(files) == 0 {
		return
	}
	if reason, passed := channelPass(text); passed && len(media) == 0 {
		if row.PassedSeq >= seq {
			return
		}
		d.gdb.WithContext(ctx).Model(&models.ChannelMemberSession{}).
			Where("channel_session = ? AND handle = ?", row.ChannelSession, row.Handle).
			Updates(map[string]any{"passed_seq": seq, "pass_reason": reason})
		if d.rt != nil {
			_ = d.rt.Emit(ctx, bridgeNamespace, "session:"+row.ChannelSession, "event", map[string]any{
				"type":       "channel_pass",
				"session_id": row.ChannelSession,
				"handle":     row.Handle,
				"reason":     reason,
			})
		}
		d.channelHandOff(ctx, row, seq, reason)
		return
	}
	if len(media) == 0 && len(files) == 0 && d.channelAnswerBusyAsks(ctx, memberSession, seq, text) {
		d.gdb.WithContext(ctx).Model(&models.ChannelMemberSession{}).
			Where("member_session = ? AND last_posted_seq < ?", memberSession, seq).
			Update("last_posted_seq", seq)
		return
	}
	d.channelPostMember(ctx, row, text, media, files, row.PendingHops, reroute, d.tasksAssignedSince(memberSession, row.LastPostedSeq), func() {
		d.gdb.WithContext(ctx).Model(&models.ChannelMemberSession{}).
			Where("member_session = ? AND last_posted_seq < ?", memberSession, seq).
			Update("last_posted_seq", seq)
	})
}

func (d *Daemon) channelPostMember(ctx context.Context, row models.ChannelMemberSession, text string, media []sessionstore.MessagePart, files []attachedFile, hops int, reroute bool, handedOff map[string]bool, onPosted func()) bool {
	chanOwner, chanApp, cerr := d.sessionOwnerApp(row.ChannelSession)
	if cerr != nil {
		return false
	}
	author := &sessionstore.AgentAuthor{
		Type: "agent", Handle: "@" + row.Handle, App: row.MemberApp,
		Kind: "agent_message", Thread: row.ChannelSession,
	}
	text, quotes := d.agentQuotesIn(ctx, chanOwner, row.ChannelSession, chanApp, text)
	text, proposedRule := channelProposedRule(text)
	if text == "" && len(quotes) == 0 && len(media) == 0 && len(files) == 0 {
		return false
	}
	var chanDef *schema.AppDefinition
	speakerAt := row.Handle
	if d.appMgr != nil {
		if def, derr := d.appMgr.GetManifest(ctx, chanApp); derr == nil && def.Channel != nil {
			chanDef = def
			team := d.channelTeam(ctx, chanOwner, def)
			speakerAt = team[row.Handle].at(row.Handle)
			speak, _ := channelAliasRewriter(def.Channel, team)
			text = speak(text)
		}
	}
	extra := map[string]any{sessionstore.AgentAuthorExtraKey: author}
	if len(quotes) > 0 {
		extra[quotesExtraKey] = quotes
	}
	if proposedRule != "" {
		extra[proposedRuleExtraKey] = proposedRule
	}
	if len(files) > 0 {
		extra[attachedFilesExtraKey] = files
	}
	ctxA, cancelA := appendCtx(context.Background())
	postedSeq, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
		Type: sessionstore.EventUserMessage, SessionID: row.ChannelSession, AppID: chanApp, UserID: chanOwner,
		Message: &sessionstore.MessagePayload{
			Role: "user", Content: text, Parts: channelReplyParts(text, media),
			Extra: extra,
		},
	})
	cancelA()
	if aerr != nil {
		return false
	}
	d.syncChannelMeta(row.ChannelSession)
	if onPosted != nil {
		onPosted()
	}
	if !reroute || hops <= 1 || chanDef == nil {
		return true
	}
	withIDs := d.channelWithIdentities(ctx, chanOwner, chanDef.Channel)
	for _, handle := range channelRecipients(withIDs, text, row.Handle, false) {
		if memberHandedOff(withIDs, handle, handedOff) {
			continue
		}
		if d.budgets().blocks(budgetKey{Principal: chanOwner, Channel: chanDef.App.AppID, Handle: handle}, schema.BudgetForMessages) {
			continue
		}
		if e := d.channelDeliverToMember(ctx, row.ChannelSession, handle, quotesContext(quotes)+"@"+speakerAt+": "+text+channelMessageRef(postedSeq)+channelRulesReminder(chanDef.Channel, handle), sessionstore.SpeakerAgent, "", hops-1, ""); e != nil {
			d.channelMemberUnreachable(row.ChannelSession, chanApp, chanOwner, d.channelTeam(ctx, chanOwner, chanDef)[handle].at(handle), e)
		}
	}
	return true
}

func (d *Daemon) latestMemberRow(ctx context.Context, memberSession string, row *models.ChannelMemberSession) error {
	return d.gdb.WithContext(ctx).Where("member_session = ?", memberSession).
		Order("CASE WHEN delivered_at IS NULL THEN 1 ELSE 0 END, delivered_at DESC").
		Take(row).Error
}

// continueMemberInThread makes a thread opened on a member's message talk to
// that member's own session, so it keeps everything it did and knows.
func (d *Daemon) continueMemberInThread(ctx context.Context, parentChannel, thread, handle string) error {
	var parent models.ChannelMemberSession
	if err := d.gdb.WithContext(ctx).First(&parent, "channel_session = ? AND handle = ?", parentChannel, handle).Error; err != nil {
		return err
	}
	last := uint64(0)
	if st, err := d.sessionStore.State(parent.MemberSession); err == nil && st != nil {
		st.RLock()
		for _, m := range st.Messages {
			if m.Seq > last {
				last = m.Seq
			}
		}
		st.RUnlock()
	}
	row := models.ChannelMemberSession{
		ChannelSession: thread,
		Handle:         parent.Handle,
		Principal:      parent.Principal,
		MemberApp:      parent.MemberApp,
		MemberAgent:    parent.MemberAgent,
		MemberSession:  parent.MemberSession,
		LastPostedSeq:  last,
		AppliedModel:   parent.AppliedModel,
		CreatedAt:      time.Now().UTC(),
	}
	return d.gdb.WithContext(ctx).Create(&row).Error
}
