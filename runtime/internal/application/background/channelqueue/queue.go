// Package channelqueue is what a channel host needs of its storage: messages in order, and plugin state.
package channelqueue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ErrLeaseLost means another worker owns the item now: this one's work on it must not be recorded.
var ErrLeaseLost = errors.New("channel queue: lease lost")

// Provider is what an app declares: every account of it is an instance named "provider/account", and a provider with one
// fixed account is its own instance.
func Provider(instance string) string {
	provider, _, _ := strings.Cut(instance, "/")
	return provider
}

type Direction string

const (
	Inbound  Direction = "in"
	Outbound Direction = "out"
	// Event is for the app's server: what happened in a chat.
	Event Direction = "event"
)

// Item is a leased message. Items of one chat and one direction are handled in order.
type Item struct {
	ID         uint64
	Direction  Direction
	Instance   string
	Chat       string
	Key        string
	Payload    []byte
	Attempts   int
	ClaimToken string
	// At is when the item was stored.
	At     time.Time
	Sender string
	// Link is the sender's, read with the claim: nil when they have none.
	Link *Link
	// MessageID is the platform's id of what was sent for an outbound item, recorded when it ends.
	MessageID string
	// Held is set on what Undelivered returns: the item still waits for the person to write.
	Held bool
}

// Outcome is where a send is.
type Outcome struct {
	Key     string
	Sender  string
	Payload []byte
	Done    bool
	Failed  bool
	// Held means that it waits for the person to write.
	Held   bool
	Reason string
}

type NewItem struct {
	// Sender is who wrote an inbound item.
	Sender    string
	Direction Direction
	Instance  string
	Chat      string
	// Key is the platform's event id, or the idempotency key of a send: the same one is stored once per instance.
	Key     string
	Payload []byte
}

// Store is shared by every instance of the runtime.
type Store interface {
	// Add stores items all together or not at all, and skips the ones already stored. It returns how many are new.
	Add(ctx context.Context, items ...NewItem) (int, error)
	// Claim leases up to limit items of these providers, one per chat. Its cost does not depend on how many accounts
	// they have.
	Claim(ctx context.Context, direction Direction, providers []string, limit int, lease time.Duration) ([]Item, error)
	// Release gives an item back untouched, to be claimed again after a delay: it does not count as an attempt.
	Release(ctx context.Context, it Item, after time.Duration) error
	// Extend keeps the leases of the items at work, in one write, and returns those another worker has taken over.
	Extend(ctx context.Context, items []Item, lease time.Duration) (lost []Item, err error)
	// Following returns the messages that wait behind an item in its chat, oldest first.
	Following(ctx context.Context, it Item) ([]Item, error)
	// Absorb gives an item a new payload and ends the followers it now holds, all together or not at all.
	Absorb(ctx context.Context, it Item, followers []Item, payload []byte) error
	// Drop ends the unfinished inbound items of a chat stored before an item, and returns them. Their workers lose them.
	Drop(ctx context.Context, chat string, before Item) ([]Item, error)
	// Note adds what was said to what a sender's link was told, within the same limit.
	Note(ctx context.Context, instance, sender string, limit int, said ...ToldEntry) error
	// TakeOver silences the agent for a sender and gives up their unfinished messages, all together or not at all. Their
	// workers lose them. It returns a nil link when the sender has none and Guest is empty.
	TakeOver(ctx context.Context, t Takeover) (link *Link, dropped []Item, err error)
	// Finish ends an item and stores what it produced in the same transaction: an answer is never recorded twice,
	// and a message is never marked handled without its answer.
	Finish(ctx context.Context, it Item, produced ...NewItem) error
	// Retry gives an item back, to be claimed again after a delay. Its chat waits for it.
	Retry(ctx context.Context, it Item, after time.Duration, reason string) error
	// Fail gives up on an item and frees its chat, storing what the person must be told in the same transaction.
	Fail(ctx context.Context, it Item, reason string, produced ...NewItem) error
	// Hold keeps an outbound item until its person writes, and frees its chat. It returns false, and does nothing, when
	// the person has written since a time.
	Hold(ctx context.Context, it Item, since time.Time) (bool, error)
	// Heard records that a person wrote, and gives back the outbound items held for them.
	Heard(ctx context.Context, instance, sender string, at time.Time) error
	// Invited says whether the platform took an invitation to write for a person since a time, and something waits for them.
	Invited(ctx context.Context, instance, sender string, since time.Time) (bool, error)
	// Undelivered marks as failed the outbound item sent under a platform's message id, and returns it, or nil when there
	// is none. An item whose invitation was lost is not failed: it is returned as held, and still waits for its person.
	Undelivered(ctx context.Context, instance, messageID, reason string) (*Item, error)
	// Outcomes reads what became of outbound items, by key.
	Outcomes(ctx context.Context, instance string, keys []string) ([]Outcome, error)
	// Purge deletes up to limit items that ended before a time, or are held since before it, and returns how many.
	Purge(ctx context.Context, before time.Time, limit int) (int, error)

	PluginState(ctx context.Context, instance, key string) (json.RawMessage, error)
	SetPluginState(ctx context.Context, instance, key string, value json.RawMessage) error
}

// ErrAccountTaken means that another account already has this key.
var ErrAccountTaken = errors.New("this account is already connected")

// Account is one account of a provider that has many of them.
type Account struct {
	// Instance is "provider/name".
	Instance string
	// Owner is the user of the app whose account it is.
	Owner string
	// Key names the account on its platform. One provider has it once.
	Key string
	// Sealed holds its settings, encrypted.
	Sealed string
	// Revision changes each time the account is saved.
	Revision  string
	Removed   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Accounts interface {
	// SaveAccount creates or replaces an account. ErrAccountTaken: another one has its key.
	SaveAccount(ctx context.Context, a Account) error
	// RemoveAccount forgets an account, its secrets, its links and its unsent messages. It returns false when there is none.
	RemoveAccount(ctx context.Context, instance string) (bool, error)
	// Account returns nil when there is none, or when it was removed.
	Account(ctx context.Context, instance string) (*Account, error)
	// AccountsAfter lists the accounts of a provider saved or removed since a time, in the order of their instances.
	AccountsAfter(ctx context.Context, provider string, since time.Time, after string, limit int) ([]Account, error)
	// Accounts lists the accounts of a provider, or those of one owner.
	Accounts(ctx context.Context, provider, owner, after string, limit int) ([]Account, error)
}
