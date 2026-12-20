package apihttp

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
)

const DefaultMaxJSONBytes = 16 << 20

var ErrUnsupportedContentType = errors.New("Content-Type must be application/json")

type VisitorWriter struct{ http.ResponseWriter }

func (v VisitorWriter) Unwrap() http.ResponseWriter { return v.ResponseWriter }

func (v VisitorWriter) Flush() {
	if f, ok := v.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (v VisitorWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := v.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func ServesVisitor(w http.ResponseWriter) bool {
	for i := 0; w != nil && i < 8; i++ {
		if _, ok := w.(VisitorWriter); ok {
			return true
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = u.Unwrap()
	}
	return false
}

var serverPathKeys = map[string]bool{"workdir": true, "resolved_workdir": true, "workdir_path": true}

func WithoutServerPaths(body any) any {
	raw, err := json.Marshal(body)
	if err != nil {
		return body
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return body
	}
	var scrub func(any)
	scrub = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			for k, val := range t {
				if serverPathKeys[k] {
					delete(t, k)
					continue
				}
				scrub(val)
			}
		case []any:
			for _, val := range t {
				scrub(val)
			}
		}
	}
	scrub(v)
	return v
}

func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		if ServesVisitor(w) {
			body = WithoutServerPaths(body)
		}
		_ = json.NewEncoder(w).Encode(body)
	}
}

func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, map[string]any{
		"error":   code,
		"message": message,
	})
}

func validateJSONRequest(r *http.Request) error {
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Mode") != "" {
			return ErrUnsupportedContentType
		}
		return nil
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return ErrUnsupportedContentType
	}
	mt = strings.ToLower(strings.TrimSpace(mt))
	if mt != "application/json" && !strings.HasSuffix(mt, "+json") {
		return ErrUnsupportedContentType
	}
	return nil
}

func ReadJSON(r *http.Request, out any) error {
	if r.Body == nil {
		return errors.New("empty body")
	}
	defer r.Body.Close()
	if err := validateJSONRequest(r); err != nil {
		return err
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, DefaultMaxJSONBytes))
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

func ReadJSONLenient(r *http.Request, out any) error {
	if r.Body == nil {
		return errors.New("empty body")
	}
	defer r.Body.Close()
	if err := validateJSONRequest(r); err != nil {
		return err
	}
	return json.NewDecoder(io.LimitReader(r.Body, DefaultMaxJSONBytes)).Decode(out)
}

func ParseIntQuery(r *http.Request, key string, def int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func BearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if h == "" || !strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return ""
	}
	return strings.TrimSpace(h[len("Bearer "):])
}

func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
