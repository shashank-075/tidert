package routes

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/server/apiutil"
)

// withLookupOutage marks a model whose settings or key could not be read
// because the database did not answer. A provider with a key in the
// environment does not need the database and is served as usual.
func withLookupOutage(ctx context.Context, provider schemas.ModelProvider, err error) context.Context {
	if !errors.Is(err, db.ErrUnavailable) {
		return ctx
	}
	if keys, kerr := account.Default().GetKeysForProvider(ctx, provider); kerr == nil && len(keys) > 0 {
		return ctx
	}
	return context.WithValue(ctx, lookupOutageKey, err)
}

func lookupOutage(ctx context.Context) error {
	err, _ := ctx.Value(lookupOutageKey).(error)
	return err
}

// unroutable reports whether a resolved model cannot be called: unknown,
// refused by the caller's plan, or unreadable for now.
func unroutable(provider schemas.ModelProvider, ctx context.Context) bool {
	return provider == "" || ctx.Value(routeBlockedByPlanKey) != nil || ctx.Value(modelQuotaKey) != nil || lookupOutage(ctx) != nil
}

// refuseOnLookupOutage answers 503 with write, and keeps the call among the
// caller's failed calls. It reports whether it answered.
func (h *ChatHandler) refuseOnLookupOutage(w http.ResponseWriter, r *http.Request, ctx context.Context, provider schemas.ModelProvider, model string, resolved *models.Model, write func(status int, code, message string)) bool {
	cause := lookupOutage(ctx)
	if cause == nil {
		return false
	}
	log.Error().Err(cause).Str("model", model).Msg("call refused: the database did not answer")
	if uid := userIDFromCtx(r); h.Recorder != nil && uid != "" {
		const class = "gateway_error"
		code, detail := apiutil.UnavailableCode, apiutil.UnavailableMessage
		event := buildEvent(uid, &schemas.BifrostChatRequest{Provider: provider, Model: model}, time.Now(), class)
		attachAttribution(&event, chatAttribution(r))
		attachAPIKeyID(&event, r)
		attachCost(&event, resolved, 0)
		event.ErrorCode, event.ErrorDetail = &code, &detail
		h.Recorder.Record(event)
		emitChatMetrics(event, class)
	}
	w.Header().Set("Retry-After", "1")
	write(http.StatusServiceUnavailable, apiutil.UnavailableCode, apiutil.UnavailableMessage)
	return true
}
