package channel

import (
	"errors"
	"fmt"
	"time"
)

// Error codes of the protocol. The first block is JSON-RPC's own.
const (
	CodeParse          = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternal       = -32603

	CodeConfig      = -32001 // the instance cannot work as configured
	CodePlatform    = -32002 // the platform refused or failed
	CodeUnsupported = -32003 // the channel cannot do that
	CodeTooLarge    = -32004
	CodeClosed      = -32005 // the platform takes no free message now: the person has not written for too long
)

// Error is a failure in words a person can act on. Retryable says whether the same call may succeed later.
type Error struct {
	Code       int
	Message    string
	Retryable  bool
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Message }

func Errorf(code int, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Temporary is a platform failure worth retrying, after at least the given delay (0: the host chooses).
func Temporary(after time.Duration, format string, args ...any) *Error {
	return &Error{Code: CodePlatform, Message: fmt.Sprintf(format, args...), Retryable: true, RetryAfter: after}
}

// IsRetryable reports whether the call that returned err may succeed later.
func IsRetryable(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Retryable
	}
	return errors.Is(err, ErrClosed)
}
