package billingapi

import (
	"net/http"

	"github.com/tidert/tidert/gateway/internal/server/apiutil"
)

func writeJSON(w http.ResponseWriter, code int, payload any) { apiutil.WriteJSON(w, code, payload) }

func errPayload(t, msg string) map[string]any { return apiutil.ErrPayload(t, msg) }

func writeDBError(w http.ResponseWriter, r *http.Request, err error) { apiutil.WriteDBError(w, r, err) }

func decodeJSON(r *http.Request, dest any) error { return apiutil.DecodeJSON(r, dest) }

func badJSON(w http.ResponseWriter, err error) { apiutil.BadJSON(w, err) }

func decodeStrict(w http.ResponseWriter, r *http.Request, into any) bool {
	return apiutil.DecodeStrict(w, r, into)
}

func pathParam(r *http.Request, key string) string { return apiutil.PathParam(r, key) }

func idParam(w http.ResponseWriter, r *http.Request) (int64, bool) { return apiutil.IDParam(w, r) }
