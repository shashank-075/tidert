package wire

import (
	"net/http"
	"strings"
)

const HeaderPrefix = "X-Runtime-"

const formerHeaderPrefix = "X-TideRT-"

func Header(h http.Header, name string) string {
	if v := h.Get(HeaderPrefix + name); v != "" {
		return v
	}
	return h.Get(formerHeaderPrefix + name)
}

func SessionID(h http.Header) string {
	if v := Header(h, "Session-Id"); v != "" {
		return v
	}
	return strings.TrimSpace(h.Get("X-Session-Id"))
}
