package server

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestChannelBusy_AnotherConversationIsAnsweredWithoutStoppingTheWork(t *testing.T) {
	d := newChannelConnectorDaemon(t, nil)
	if err := d.gdb.AutoMigrate(&models.AgentMsgCorrelation{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	mkSession(t, d, "thread-sess", "alice", "channel-x")
	d.gdb.Model(&models.ChannelMemberSession{}).Where("channel_session = ?", "chan-sess").Update("delivered_at", now)
	if err := d.gdb.Create(&models.ChannelMemberSession{
		ChannelSession: "thread-sess", Handle: "code", Principal: "alice",
		MemberApp: "tide-code", MemberSession: "member-sess", CreatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	d.sessionRunner = newSessionRunner(func(context.Context, harness.TurnInput) error { return nil }, 0, slog.Default())
	d.sessionRunner.registerCancel("member-sess", func(error) {})

	if err := d.channelDeliverToMember(ctx, "thread-sess", "code", "Tu peux me dire où est le logo ?", "", "", 2, ""); err != nil {
		t.Fatal(err)
	}
	var asks []models.AgentMsgCorrelation
	d.gdb.Find(&asks, "target_session = ?", "member-sess")
	if len(asks) != 1 || asks[0].OriginSession != "thread-sess" {
		t.Fatalf("the thread's message rides the running turn with a way to answer it: %+v", asks)
	}
	var latest models.ChannelMemberSession
	if d.latestMemberRow(ctx, "member-sess", &latest); latest.ChannelSession != "chan-sess" {
		t.Fatal("the running turn's final reply still belongs to the conversation it works for")
	}

	if status, _ := d.ReplyToAgent(ctx, "alice", "other-app", "", asks[0].MessageID, "x"); status != "denied" {
		t.Fatal("only the agent it was sent to answers it")
	}
	status, err := d.ReplyToAgent(ctx, "alice", "tide-code", "", asks[0].MessageID, "Il est dans Projets/Site/Code/public.")
	if err != nil || status != "posted" {
		t.Fatalf("the answer is posted: %s %v", status, err)
	}
	found := false
	for _, ev := range channelMessages(t, d, "thread-sess") {
		if ev.Message.Content == "Il est dans Projets/Site/Code/public." {
			if h, _ := agentAuthorOf(ev.Message.Extra); h == "code" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("the answer shows in the thread, signed by the member")
	}

	if err := d.channelDeliverToMember(ctx, "thread-sess", "code", "Et la couleur ?", "", "", 2, ""); err != nil {
		t.Fatal(err)
	}
	d.gdb.Find(&asks, "target_session = ?", "member-sess")
	d.sessionRunner.clearCancel("member-sess")
	member, ok := d.channelAskOf(ctx, asks[0])
	if !ok {
		t.Fatal("a channel ask is recognised")
	}
	d.channelAskUnanswered(ctx, asks[0], member)
	var left int64
	d.gdb.Model(&models.AgentMsgCorrelation{}).Where("target_session = ?", "member-sess").Count(&left)
	var after models.ChannelMemberSession
	d.latestMemberRow(ctx, "member-sess", &after)
	if left != 0 || after.ChannelSession != "thread-sess" {
		t.Fatal("an unanswered message gets its own turn once the work is over")
	}
}
