package routes

import (
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/modal"
	"github.com/tidert/tidert/gateway/internal/server/apiutil"
)

// writeResolveError answers for a model that could not be resolved. A database
// that did not answer is a passing failure: the caller is told to try again.
func writeResolveError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrUnavailable):
		log.Error().Err(err).Msg("call refused: the database did not answer")
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusServiceUnavailable, errPayload(apiutil.UnavailableCode, apiutil.UnavailableMessage))
	case modal.IsUnsupported(err):
		writeJSON(w, http.StatusBadRequest, errPayload("model_unsupported", err.Error()))
	default:
		writeJSON(w, http.StatusBadRequest, errPayload("model_resolve_failed", err.Error()))
	}
}
