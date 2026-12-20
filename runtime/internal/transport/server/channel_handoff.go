package server

import (
	"context"
	"regexp"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

var (
	handoffTarget  = regexp.MustCompile(`^@([A-Za-z0-9_.-]+)[\s:,—-]*`)
	channelMessage = regexp.MustCompile(`\[m:(\d+)\]`)
)

func passHandoff(reason string) (target, why string) {
	m := handoffTarget.FindStringSubmatch(strings.TrimSpace(reason))
	if m == nil {
		return "", reason
	}
	target = strings.ToLower(m[1])
	if target == "all" || target == "tous" {
		return "", reason
	}
	return target, strings.TrimSpace(strings.TrimSpace(reason)[len(m[0]):])
}

func lastMessageRef(text string) string {
	all := channelMessage.FindAllString(text, -1)
	if len(all) == 0 {
		return ""
	}
	return all[len(all)-1]
}

func (d *Daemon) memberLastReceived(sid string, before uint64) string {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return ""
	}
	st.RLock()
	defer st.RUnlock()
	for i := len(st.Messages) - 1; i >= 0; i-- {
		m := st.Messages[i]
		if m.Role == "user" && (before == 0 || m.Seq < before) && strings.TrimSpace(m.Content) != "" {
			return m.Content
		}
	}
	return ""
}

func (d *Daemon) memberAlreadyReceived(ctx context.Context, channelSession, handle, ref string) bool {
	if ref == "" {
		return false
	}
	var target models.ChannelMemberSession
	if err := d.gdb.WithContext(ctx).First(&target, "channel_session = ? AND handle = ?", channelSession, handle).Error; err != nil {
		return false
	}
	st, err := d.sessionStore.State(target.MemberSession)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	for _, m := range st.Messages {
		if m.Role == "user" && strings.Contains(m.Content, ref) {
			return true
		}
	}
	return false
}

func (d *Daemon) channelHandOff(ctx context.Context, row models.ChannelMemberSession, passedSeq uint64, reason string) {
	wanted, why := passHandoff(reason)
	if wanted == "" || d.appMgr == nil {
		return
	}
	chanOwner, chanApp, err := d.sessionOwnerApp(row.ChannelSession)
	if err != nil {
		return
	}
	def, err := d.appMgr.GetManifest(ctx, chanApp)
	if err != nil || def == nil || def.Channel == nil {
		return
	}
	target := handoffRecipient(d.channelWithIdentities(ctx, chanOwner, def.Channel), wanted, row.Handle)
	if target == "" {
		return
	}
	received := d.memberLastReceived(row.MemberSession, passedSeq)
	if received == "" || d.memberAlreadyReceived(ctx, row.ChannelSession, target, lastMessageRef(received)) {
		return
	}
	team := d.channelTeam(ctx, chanOwner, def)
	from, to := team[row.Handle].at(row.Handle), team[target].at(target)
	note := "→ @" + to
	if why != "" {
		note += " · " + why
	}
	ctxA, cancelA := appendCtx(context.Background())
	_, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
		Type: sessionstore.EventUserMessage, SessionID: row.ChannelSession, AppID: chanApp, UserID: chanOwner,
		Message: &sessionstore.MessagePayload{
			Role: "user", Content: note,
			Extra: map[string]any{sessionstore.AgentAuthorExtraKey: &sessionstore.AgentAuthor{
				Type: "agent", Handle: "@" + row.Handle, App: row.MemberApp, Kind: "agent_message", Thread: row.ChannelSession,
			}},
		},
	})
	cancelA()
	if aerr == nil {
		d.syncChannelMeta(row.ChannelSession)
	}
	if d.budgets().blocks(budgetKey{Principal: chanOwner, Channel: def.App.AppID, Handle: target}, schema.BudgetForMessages) {
		return
	}
	hops := row.PendingHops
	if hops < 1 {
		hops = 1
	}
	brief := "@" + from + " passes this to you"
	if why != "" {
		brief += " (" + why + ")"
	}
	brief += ". It is yours now: answer it in the channel.\n\n" + received + channelRulesReminder(def.Channel, target)
	if e := d.channelDeliverToMember(ctx, row.ChannelSession, target, brief, sessionstore.SpeakerAgent, "", hops, ""); e != nil {
		d.channelMemberUnreachable(row.ChannelSession, chanApp, chanOwner, to, e)
	}
}

func handoffRecipient(ch *schema.ChannelBlock, wanted, from string) string {
	for _, h := range channelRecipients(ch, "@"+wanted, from, false) {
		if h != from {
			return h
		}
	}
	return ""
}
