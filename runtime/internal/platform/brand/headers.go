package brand

import "net/http"

const HeaderPrefix = "X-Runtime-"

const formerHeaderPrefix = "X-TideRT-"

const UserHeader = "Runtime-User"

// BilledUserHeader names the user whose usage the request counts as, when it is not the one who acts.
const BilledUserHeader = "Runtime-Billed-User"

const formerUserHeader = "TideRT-User"

func User(h http.Header) string {
	if v := h.Get(UserHeader); v != "" {
		return v
	}
	return h.Get(formerUserHeader)
}

func Header(h http.Header, name string) string {
	if v := h.Get(HeaderPrefix + name); v != "" {
		return v
	}
	return h.Get(formerHeaderPrefix + name)
}
