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
	// Ask is what the conversation waits for from this sender, as the host stored it.
	Ask []byte
}

// Links is shared by every instance of the runtime.
type Links interface {
	// Link returns nil for a sender nobody linked.
	Link(ctx context.Context, instance, sender string) (*Link, error)
	// SaveLink creates a link, or replaces the sender's.
	SaveLink(ctx context.Context, link Link) error
	// SetConversation records the conversation of a link that still belongs to the same user.
	// SetAsk keeps what the conversation waits for. nil: nothing.
	SetAsk(ctx context.Context, instance, sender string, ask []byte) error
	// Assign links a sender to a user. The same user again keeps the conversation; another starts without the former
	// one's conversation and context. A nil about leaves the context of the same user as it is.
	Assign(ctx context.Context, instance, sender, userID string, about []byte) error
	// ForgetUser removes the links and the codes of a user on some instances.
	ForgetUser(ctx context.Context, instances []string, userID string) error
	SetConversation(ctx context.Context, link Link, conversation string) error
	DeleteLink(ctx context.Context, instance, sender string) error
	// ListLinks returns links in the order of their senders, after one sender. userID keeps those of one user.
	ListLinks(ctx context.Context, instance, userID, after string, limit int) ([]Link, error)

	SaveCode(ctx context.Context, instance, codeHash, userID string, about []byte, expires time.Time) error
	// Redeem links the sender to the user of a code, once. It returns nil when the code is unknown, used or expired.
	Redeem(ctx context.Context, instance, codeHash, sender string) (*Link, error)
}
