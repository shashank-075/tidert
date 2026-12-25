// Package apiutil holds the small HTTP helpers every gateway handler shares,
// so a response or an error has the same shape wherever it is written.
package apiutil

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/gateway/internal/db"
)

// What a caller reads when a model's settings or key could not be read.
const (
	UnavailableCode    = "gateway_database_unavailable"
	UnavailableMessage = "The gateway could not read this model's settings from its database. Nothing was sent to the provider: try again."
)

// WriteJSON writes payload as JSON with the given status.
func WriteJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

// ErrPayload builds the gateway's error body: an OpenAI-shaped "error" block,
// which standard clients parse, and the older "detail" string the dashboard
// reads.
func ErrPayload(t, msg string) map[string]any {
	var detail string
	if msg == "" {
		detail = t
	} else if t == "" {
		detail = msg
	} else {
		detail = t + ": " + msg
	}
	if msg == "" {
		msg = detail
	}
	return map[string]any{
		"error":  map[string]any{"message": msg, "type": t, "code": t},
		"detail": detail,
	}
}

// WriteIfUnavailable answers 503 when err says the database did not answer,
// and reports whether it did.
func WriteIfUnavailable(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, db.ErrUnavailable) {
		return false
	}
	w.Header().Set("Retry-After", "1")
	WriteJSON(w, http.StatusServiceUnavailable, ErrPayload(UnavailableCode, UnavailableMessage))
	return true
}

// DecodeJSON reads a JSON body of at most 4 MiB into dest.
func DecodeJSON(r *http.Request, dest any) error {
	if r.Body == nil {
		return errors.New("empty body")
	}
	return json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(dest)
}

// BadJSON answers 400 for a body that could not be decoded.
func BadJSON(w http.ResponseWriter, err error) {
	WriteJSON(w, http.StatusBadRequest, ErrPayload("invalid_json", err.Error()))
}

// DecodeStrict reads a JSON body of at most 16 KiB that may hold no unknown
// field, and answers 400 itself when it cannot.
func DecodeStrict(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		WriteJSON(w, http.StatusBadRequest, ErrPayload("bad_request", "the body is not valid: "+err.Error()))
		return false
	}
	return true
}

// PathParam returns a path parameter decoded: chi routes on the escaped path
// when the request has one, so an id holding a ':' or a '#' arrives still
// %-encoded.
func PathParam(r *http.Request, key string) string {
	v := chi.URLParam(r, key)
	if dec, err := url.PathUnescape(v); err == nil {
		return dec
	}
	return v
}

// IDParam reads the positive integer path parameter "id", and answers 400
// itself when it is not one.
func IDParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(PathParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		WriteJSON(w, http.StatusBadRequest, ErrPayload("bad_request", "the id is a positive number"))
		return 0, false
	}
	return id, true
}
