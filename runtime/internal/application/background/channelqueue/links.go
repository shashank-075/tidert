package channelqueue

import (
	"context"
	"time"
)

// Link says which user of the app a platform sender is, on one instance.
type Link struct {
	Instance     string
	Sender       string
	UserID       string
	Conversation string
	// App is the app the conversation is with. Empty: the instance's.
	App string
	// Context is what the app says of the sender, a JSON object given to the agent with each message.
	Context []byte
	// Chat is where the sender is answered. Empty until they have a conversation: the sender's id.
	Chat string
	// Told is what was said since the agent last read the chat, a JSON list: a text the app sent, or a ToldEntry.
	Told []byte
	// Ask is what the conversation waits for from this sender, as the host stored it.
	Ask []byte
	// Heard is when the sender last wrote, on a channel with a reply window. Zero: never.
	Heard time.Time
	// PausedUntil is when the agent answers this sender again, once a human has taken the chat over. Zero: no pause.
	PausedUntil time.Time
}

// ToldBy is who said something that the agent has not read.
type ToldBy string

const (
	ToldByPerson ToldBy = "person"
	ToldByHuman  ToldBy = "human"
)

// ToldEntry is something said in a chat while the agent was not answering. The same one is kept once.
type ToldEntry struct {
	By   ToldBy `json:"by"`
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Takeover is a human who takes a chat over from the agent.
type Takeover struct {
	Instance string
	Sender   string
	Chat     string
	// Before is the item of the human's message: what the person wrote earlier is not answered. 0: whatever they wrote.
	Before uint64
	// Guest is the user a sender without a link is given. Empty: they must have one.
	Guest string
	// Until never shortens a longer pause.
	Until time.Time
	// Told says what the agent must read later, from the messages that are given up.
	Told  func(dropped []Item) []ToldEntry
	Limit int
}

// Links is shared by every instance of the runtime.
type Links interface {
	// Link returns nil for a sender nobody linked.
	Link(ctx context.Context, instance, sender string) (*Link, error)
	// SaveLink creates a link, or replaces the sender's.
	SaveLink(ctx context.Context, link Link) error
	// SetConversation records the conversation and the chat of a link that still belongs to the same user.
	SetConversation(ctx context.Context, link Link) error
	// SetAsk keeps what the conversation waits for. nil: nothing.
	SetAsk(ctx context.Context, instance, sender string, ask []byte) error
	// Assign links a sender to a user. The same user again keeps the conversation; another starts without the former
	// one's conversation and context. A nil about leaves the context of the same user as it is.
	Assign(ctx context.Context, instance, sender, userID string, about []byte) error
	// ForgetUser removes the links and the codes of a user on some instances.
	ForgetUser(ctx context.Context, instances []string, userID string) error
	DeleteLink(ctx context.Context, instance, sender string) error
	// ListLinks returns links in the order of their senders, after one sender. userID keeps those of one user.
	ListLinks(ctx context.Context, instance, userID, after string, limit int) ([]Link, error)

	// Tell stores messages the app sends to a linked sender, and adds text to what the link was told, all together or not
	// at all. The oldest texts go first beyond limit bytes. It returns false when the messages were already stored.
	Tell(ctx context.Context, link Link, text string, limit int, items ...NewItem) (bool, error)
	// Resume ends the pause of a sender. It returns nil when they have no link.
	Resume(ctx context.Context, instance, sender string) (*Link, error)
	// ClearTold forgets what a turn has read, unless more was told since.
	ClearTold(ctx context.Context, instance, sender string, read []byte) error

	SaveCode(ctx context.Context, instance, codeHash, userID string, about []byte, expires time.Time) error
	// Redeem links the sender to the user of a code, once. It returns nil when the code is unknown, used or expired.
	Redeem(ctx context.Context, instance, codeHash, sender string) (*Link, error)
}
