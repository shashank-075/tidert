package server

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func (d *Daemon) channelTurnOwnedElsewhere(ctx context.Context, memberSession, channelSession string) bool {
	if d.gdb == nil {
		return false
	}
	var row models.ChannelMemberSession
	if err := d.latestMemberRow(ctx, memberSession, &row); err != nil {
		return false
	}
	return row.ChannelSession != channelSession
}

const channelBusyMarker = "[This message comes from another conversation of the channel than the one you are working for. "

var channelBusyIDRe = regexp.MustCompile(`context_builder\.reply\(message_id="([^"]+)"`)

func channelBusyAsk(content string) (id, original string, ok bool) {
	i := strings.LastIndex(content, channelBusyMarker)
	if i < 0 {
		return "", "", false
	}
	m := channelBusyIDRe.FindStringSubmatch(content[i:])
	if m == nil {
		return "", "", false
	}
	return m[1], strings.TrimSpace(content[:i]), true
}

func channelBusyFraming(text, messageID string) string {
	return text + "\n\n" + channelBusyMarker +
		"Answer it now with context_builder.reply(message_id=\"" + messageID + "\", answer=...): your answer is posted there, " +
		"then carry on with your work. Your final message still goes to the conversation you are working for.]"
}

func (d *Daemon) channelAskWhileBusy(ctx context.Context, channelSession, handle, memberSession, text, speaker string, hops int) error {
	owner, memberApp, err := d.sessionOwnerApp(memberSession)
	if err != nil {
		return err
	}
	_, chanApp, err := d.sessionOwnerApp(channelSession)
	if err != nil {
		return err
	}
	mid := uuid.NewString()
	if err := d.gdb.WithContext(ctx).Create(&models.AgentMsgCorrelation{
		MessageID: mid, Principal: owner, OriginApp: chanApp, OriginSession: channelSession,
		TargetSession: memberSession, TargetApp: memberApp, Hops: hops, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		return err
	}
	return d.enqueueInject(memberSession, memberApp, owner, uuid.NewString(), channelBusyFraming(text, mid), speaker, 0, nil, nil)
}

func (d *Daemon) channelAskOf(ctx context.Context, c models.AgentMsgCorrelation) (models.ChannelMemberSession, bool) {
	var row models.ChannelMemberSession
	if d.gdb == nil || c.TargetSession == "" {
		return row, false
	}
	err := d.gdb.WithContext(ctx).
		Where("channel_session = ? AND member_session = ?", c.OriginSession, c.TargetSession).
		Take(&row).Error
	return row, err == nil
}

func (d *Daemon) channelAnswerAsk(ctx context.Context, c models.AgentMsgCorrelation, row models.ChannelMemberSession, answer string) (string, error) {
	if !d.channelPostMember(ctx, row, answer, nil, nil, c.Hops, true, nil, nil) {
		return "", fmt.Errorf("could not post the answer in the conversation")
	}
	d.gdb.WithContext(ctx).Delete(&models.AgentMsgCorrelation{}, "message_id = ?", c.MessageID)
	return "posted", nil
}

func (d *Daemon) channelAskUnanswered(ctx context.Context, c models.AgentMsgCorrelation, row models.ChannelMemberSession) {
	d.gdb.WithContext(ctx).Delete(&models.AgentMsgCorrelation{}, "message_id = ?", c.MessageID)
	hops := c.Hops
	if hops < 1 {
		hops = 1
	}
	note := "[While you were busy with another conversation, you did not answer this message from this conversation. Answer it now.]"
	if original := d.channelBusyOriginal(c.TargetSession, c.MessageID); original != "" {
		note += "\n\n" + original
	}
	if err := d.channelDeliverToMember(context.Background(), c.OriginSession, row.Handle, note, sessionstore.SpeakerRuntime, "", hops, ""); err != nil && d.logger != nil {
		d.logger.Warn("channel: following up an unanswered message failed", "handle", row.Handle, "err", err.Error())
	}
}

func (d *Daemon) channelBusyOriginal(memberSession, messageID string) string {
	st, err := d.sessionStore.State(memberSession)
	if err != nil || st == nil {
		return ""
	}
	st.RLock()
	defer st.RUnlock()
	for i := len(st.Messages) - 1; i >= 0; i-- {
		if st.Messages[i].Role != "user" {
			continue
		}
		if id, original, ok := channelBusyAsk(st.Messages[i].Content); ok && id == messageID {
			return original
		}
	}
	return ""
}

func (d *Daemon) channelBusyAsksAnsweredBy(memberSession string, replySeq uint64) []string {
	st, err := d.sessionStore.State(memberSession)
	if err != nil || st == nil {
		return nil
	}
	st.RLock()
	defer st.RUnlock()
	end := -1
	for i := len(st.Messages) - 1; i >= 0; i-- {
		if st.Messages[i].Seq == replySeq {
			end = i
			break
		}
	}
	if end < 0 {
		return nil
	}
	var ids []string
	for i := end - 1; i >= 0; i-- {
		m := st.Messages[i]
		switch m.Role {
		case "assistant":
			if len(m.ToolCallIDs) == 0 {
				return ids
			}
		case "user":
			id, _, ok := channelBusyAsk(m.Content)
			if !ok {
				return nil
			}
			ids = append(ids, id)
		}
	}
	return ids
}

func (d *Daemon) channelAnswerBusyAsks(ctx context.Context, memberSession string, replySeq uint64, text string) bool {
	ids := d.channelBusyAsksAnsweredBy(memberSession, replySeq)
	if len(ids) == 0 || d.gdb == nil {
		return false
	}
	for _, id := range ids {
		var c models.AgentMsgCorrelation
		if err := d.gdb.WithContext(ctx).First(&c, "message_id = ?", id).Error; err != nil {
			continue
		}
		row, ok := d.channelAskOf(ctx, c)
		if !ok {
			continue
		}
		if _, err := d.channelAnswerAsk(ctx, c, row, text); err != nil && d.logger != nil {
			d.logger.Warn("channel: posting a busy answer failed", "message_id", id, "err", err.Error())
		}
	}
	return true
}
