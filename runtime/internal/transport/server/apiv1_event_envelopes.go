package server

import (
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func v1ConversationEnvelope(data map[string]any, ev sessionstore.Event) {
	data["seq"] = ev.Seq
	if ev.TsUnixNano > 0 {
		data["at"] = ev.Time().Format(time.RFC3339Nano)
	}
}

func v1FamilyEnvelope(data map[string]any, ev sessionstore.Event, root string) {
	v1ConversationEnvelope(data, ev)
	data["conversation"] = v1PublicID(ev.SessionID)
	data["path"] = v1RunPath(root, ev.SessionID)
}

func v1GlobalEnvelope(data map[string]any, ev sessionstore.Event) {
	data["seq"], data["conversation"], data["agent"] = ev.Seq, v1PublicID(ev.SessionID), ev.AppID
	if root, _, isRun := v1SplitRun(ev.SessionID); isRun {
		data["parent"] = root
	}
}
