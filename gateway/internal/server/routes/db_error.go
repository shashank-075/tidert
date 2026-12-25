package routes

import (
	"net/http"

	"github.com/tidert/tidert/gateway/internal/server/apiutil"
)

func writeDBError(w http.ResponseWriter, r *http.Request, err error) { apiutil.WriteDBError(w, r, err) }
