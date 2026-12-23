package main

import (
	"cmp"
	"context"
	"encoding/json"
	"sync"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

// people gives each person one id. WhatsApp names someone by phone number, by a user id of the business, or by both, and
// stops showing the number once they have a username. The id chosen at their first message is kept, so that their link and
// their conversation outlive that change.
type people struct {
	mu    sync.Mutex
	known map[string]string // user id → the id chosen
}

const maxKnown = 100_000

func (p *people) id(ctx context.Context, a *account, phone, userID string) (string, error) {
	if userID == "" {
		return phone, nil
	}
	p.mu.Lock()
	id := p.known[userID]
	p.mu.Unlock()
	if id != "" {
		return id, nil
	}
	key := "person:" + userID
	raw, err := a.host.State(ctx, a.id, key)
	if err != nil {
		return "", channel.Temporary(0, "the state of the channel could not be read: %v", err)
	}
	if len(raw) == 0 || json.Unmarshal(raw, &id) != nil || id == "" {
		id = cmp.Or(phone, userID)
		raw, err := json.Marshal(id)
		if err != nil {
			return "", err
		}
		if err := a.host.SetState(ctx, a.id, key, raw); err != nil {
			return "", channel.Temporary(0, "the state of the channel could not be stored: %v", err)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known == nil || len(p.known) >= maxKnown {
		p.known = map[string]string{}
	}
	p.known[userID] = id
	return id, nil
}
