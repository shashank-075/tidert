package server

import (
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func v1EnvelopeOverwrites() []string {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC).UnixNano()
	root := "conv-1"
	run := root + sessionstore.SubAgentSep + "run_1"
	var out []string
	for i, ev := range v1EveryEventKind() {
		ev.Seq, ev.AppID, ev.TsUnixNano = uint64(i+1), "shop", at
		for _, c := range []struct {
			stream, sid string
			wrap        func(map[string]any, sessionstore.Event)
		}{
			{"conversation", root, v1ConversationEnvelope},
			{"family", run, func(d map[string]any, e sessionstore.Event) { v1FamilyEnvelope(d, e, root) }},
			{"global", root, v1GlobalEnvelope},
			{"global", run, v1GlobalEnvelope},
		} {
			ev.SessionID = c.sid
			kind, data, ok := v1PublicEvent(ev)
			if !ok || !v1DecorateEventData(kind, data, "", true) {
				continue
			}
			before := map[string]any{}
			for k, v := range data {
				before[k] = v
			}
			c.wrap(data, ev)
			for k, v := range before {
				if !reflect.DeepEqual(data[k], v) {
					out = append(out, c.stream+" "+kind+" "+k)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestV1Events_NoStreamOverwritesAFieldOfTheEvent(t *testing.T) {
	known := map[string]bool{
		"family agent.ended conversation":    true,
		"family agent.progress conversation": true,
		"family agent.started conversation":  true,
		"global agent.ended agent":           true,
		"global agent.ended conversation":    true,
		"global agent.progress agent":        true,
		"global agent.progress conversation": true,
		"global agent.started agent":         true,
		"global agent.started conversation":  true,
		"family file.changed path":           true,
	}
	seen := map[string]bool{}
	for _, o := range v1EnvelopeOverwrites() {
		if seen[o] {
			continue
		}
		seen[o] = true
		if !known[o] {
			t.Errorf("%s: the stream replaces this field of the event", o)
		}
	}
}

func TestV1Events_EveryStreamNamesTheSubAgentAndItsConversation(t *testing.T) {
	root := "conv-1"
	child := root + sessionstore.SubAgentSep + "run_7"
	for _, typ := range []sessionstore.EventType{sessionstore.EventAgentSpawn, sessionstore.EventAgentProgress, sessionstore.EventAgentResult} {
		for _, c := range []struct {
			stream, sid string
			wrap        func(map[string]any, sessionstore.Event)
		}{
			{"conversation", root, v1ConversationEnvelope},
			{"family", root, func(d map[string]any, e sessionstore.Event) { v1FamilyEnvelope(d, e, root) }},
			{"global", root, v1GlobalEnvelope},
		} {
			ev := sessionstore.Event{Type: typ, SessionID: c.sid, AppID: "shop", Seq: 3,
				Agent: &sessionstore.AgentPayload{RunID: "run_7", Kind: "researcher", ChildSessionID: child, Status: "running"}}
			kind, data, ok := v1PublicEvent(ev)
			if !ok {
				t.Fatalf("%s: not public", typ)
			}
			c.wrap(data, ev)
			if data["child_conversation"] != v1PublicID(child) || data["child_agent"] != "researcher" {
				t.Errorf("%s on the %s stream: child_conversation=%v child_agent=%v, want %s and researcher", kind, c.stream, data["child_conversation"], data["child_agent"], v1PublicID(child))
			}
		}
	}
}
