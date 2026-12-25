package apiutil

import (
	"net/http"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/db"
)

func WriteDBError(w http.ResponseWriter, r *http.Request, err error) {
	if WriteIfUnavailable(w, err) {
		return
	}
	if c, ok := db.ConstraintOf(err); ok {
		cols := strings.Join(c.Columns, ", ")
		switch c.Kind {
		case db.Unique:
			msg := "this already exists"
			if cols != "" {
				msg = "an entry with this " + cols + " already exists"
			}
			WriteJSON(w, http.StatusConflict, ErrPayload("already_exists", msg))
			return
		case db.NotNull:
			msg := "a required field is missing"
			if cols != "" {
				msg = cols + " is required"
			}
			WriteJSON(w, http.StatusBadRequest, ErrPayload("missing_field", msg))
			return
		case db.ForeignKey:
			msg := "it refers to something that does not exist"
			if cols != "" {
				msg = cols + " does not match anything that exists"
			}
			WriteJSON(w, http.StatusBadRequest, ErrPayload("unknown_reference", msg))
			return
		case db.Check:
			msg := "a value is not allowed"
			if c.Name != "" {
				msg = "a value breaks the rule " + c.Name
			}
			WriteJSON(w, http.StatusBadRequest, ErrPayload("invalid_value", msg))
			return
		}
	}
	log.Error().Err(err).Str("method", r.Method).Str("path", r.URL.Path).Msg("database error")
	WriteJSON(w, http.StatusInternalServerError, ErrPayload("db", "the database could not do this; the gateway log has the details"))
}
