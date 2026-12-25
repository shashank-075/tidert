package server

import (
	"context"
	"strconv"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/toolname"
	"github.com/tidert/tidert/runtime/pkg/module"
)

// showToolProgress sends how far a call has gone to the screens of its conversation.
func (d *Daemon) showToolProgress(sessionID, appID, userID, callID, tool string, p module.Progress) {
	if d.sessionStore == nil || sessionID == "" {
		return
	}
	detail := p.Message
	if detail == "" && p.Total > 0 {
		detail = strconv.Itoa(int(100*p.Done/p.Total)) + " %"
	}
	meta := map[string]any{"progress": p.Done}
	if p.Total > 0 {
		meta["total"] = p.Total
	}
	_, _ = d.sessionStore.Append(context.Background(), sessionstore.Event{
		Type: sessionstore.EventToolProgress, SessionID: sessionID, AppID: appID, UserID: userID, CorrelationID: callID,
		Tool: &sessionstore.ToolPayload{
			CallID: callID, Name: toolname.Canonicalize(tool), Status: "running", Detail: detail, Metadata: meta,
		},
	})
}
