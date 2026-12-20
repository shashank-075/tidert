package routes

import (
	"github.com/tidert/tidert/gateway/internal/server/apiutil"

	"net/http"
)

// pathParam returns a path parameter as it is stored: chi routes on the escaped path when the request has one, so an id that holds a
// ':' or a '#' (a runtime user "shop:…", a session or run id) arrives still %-encoded and would match nothing. Every handler reads
// its path parameters through here.
func pathParam(r *http.Request, key string) string { return apiutil.PathParam(r, key) }
