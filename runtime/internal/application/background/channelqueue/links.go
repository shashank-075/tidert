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
	SetConversation(ctx context.Context, link Link, conversation string) error
	DeleteLink(ctx context.Context, instance, sender string) error
	// ListLinks returns links in the order of their senders, after one sender.
	ListLinks(ctx context.Context, instance, after string, limit int) ([]Link, error)

	SaveCode(ctx context.Context, instance, codeHash, userID string, expires time.Time) error
	// Redeem links the sender to the user of a code, once. It returns nil when the code is unknown, used or expired.
	Redeem(ctx context.Context, instance, codeHash, sender string) (*Link, error)
}
