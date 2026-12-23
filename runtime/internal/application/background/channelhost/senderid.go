package channelhost

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

// ErrSenderID says that a sender is not written as the channel's platform does.
var ErrSenderID = errors.New("write a phone number with its country code, for example +33 6 12 34 56 78")

// senderID writes a sender given by an app the way the channel reports it.
func senderID(kind channel.SenderID, id string) (string, error) {
	id = strings.TrimSpace(id)
	// A platform may also know people by an id with letters: it is kept as it is.
	if kind != channel.SenderPhone || strings.ContainsFunc(id, unicode.IsLetter) {
		return id, nil
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, id)
	if !strings.HasPrefix(id, "+") {
		digits = strings.TrimPrefix(digits, "00")
	}
	if len(digits) < 8 || len(digits) > 15 || digits[0] == '0' {
		return "", ErrSenderID
	}
	return digits, nil
}

func (h *Host) senderID(ctx context.Context, instance, id string) (string, error) {
	_, plugin, ok := h.instance(instance)
	if !ok {
		return "", channel.Temporary(0, "instance %s is not open here", instance)
	}
	caps, err := plugin.Capabilities(ctx)
	if err != nil {
		return "", err
	}
	return senderID(caps.SenderID, id)
}
