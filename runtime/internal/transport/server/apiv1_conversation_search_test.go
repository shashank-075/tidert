package server

import "testing"

func TestV1ConversationSearch_FindsWordsInTheMessagesWithoutKeepingTheConversation(t *testing.T) {
	bus := newCompactorTestBus(t)
	seedWithApp(t, bus, "search-1", "app1", 4)
	d := &Daemon{sessionStore: bus}
	if !d.v1SessionContainsQuery("search-1", "number 3 body") {
		t.Fatal("a word in a message was not found")
	}
	if d.v1SessionContainsQuery("search-1", "absent words") || d.v1SessionContainsQuery("no-such-session", "message") {
		t.Fatal("found what is not there")
	}
}
