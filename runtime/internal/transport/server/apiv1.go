package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/idempotency"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/brand"
)

// The public API (/v1) is a facade: each call is checked, then run by the same
// internal routes as the app, under the caller's identity, so every
// guard, plan, quota and bill applies unchanged. See docs/design/api-v1.md.

const (
	v1MaxBody          = 1 << 20
	v1DefaultReplayMax = 64 << 20
	v1UserHeader       = brand.UserHeader
	v1BilledHeader     = brand.BilledUserHeader
	v1InternalToken    = 5 * time.Minute
)

type v1Kind string

const (
	v1Project v1Kind = "project"
	v1Account v1Kind = "account"
)

type v1Principal struct {
	Kind          v1Kind
	ClientToken   bool
	AllowWorkdir  bool
	AllowedAgents []string
	Scope         string
	Project       *models.PublicProject
	Account       string
	User          *models.PublicEndUser
	UserCreated   bool
	Claims        *VerifierClaims
	bearer        string
}

func (d *Daemon) v1PrincipalAllowsWorkdir(ctx context.Context, p *v1Principal) bool {
	if p == nil {
		return false
	}
	if p.Kind == v1Account {
		return d.hostIssuer(p.Account) == nil && d.mayActOnHost(ctx)
	}
	return p.AllowWorkdir && !d.isolatesAgents() && p.Project != nil && p.Project.OwnerScope == publicapi.OperatorScope
}

type v1CtxKey int

const (
	v1PrincipalKey v1CtxKey = iota
	v1TraceKey
)

func v1PrincipalOf(ctx context.Context) *v1Principal {
	p, _ := ctx.Value(v1PrincipalKey).(*v1Principal)
	return p
}

func v1TraceOf(ctx context.Context) string {
	t, _ := ctx.Value(v1TraceKey).(string)
	return t
}

// ---------------------------------------------------------------- errors

type v1Problem struct {
	Status     int
	Code       string
	Message    string
	Retryable  bool
	RetryAfter int
	Fields     map[string]string
	Extra      map[string]any
}

func v1Fail(w http.ResponseWriter, r *http.Request, p v1Problem) {
	upstream := (p.Status == http.StatusBadGateway || p.Status == http.StatusGatewayTimeout) && p.Code != ""
	if p.Status >= 500 && p.Status != http.StatusServiceUnavailable && !upstream {
		p.Code, p.Message = "internal_error", "Something went wrong on our side. Retry later."
	}
	if p.Status >= 500 && p.Status != http.StatusServiceUnavailable {
		p.Retryable = true
	}
	if p.Status == http.StatusServiceUnavailable && p.Code == "" {
		p.Code, p.Message = "unavailable", "This service is not available right now. Retry later."
	}
	if p.Status == http.StatusTooManyRequests || p.Status == http.StatusServiceUnavailable {
		p.Retryable = true
	}
	body := map[string]any{"code": p.Code, "message": p.Message, "retryable": p.Retryable, "trace_id": v1TraceOf(r.Context())}
	if p.RetryAfter > 0 {
		body["retry_after_seconds"] = p.RetryAfter
		w.Header().Set("Retry-After", strconv.Itoa(p.RetryAfter))
	}
	if len(p.Fields) > 0 {
		body["fields"] = p.Fields
	}
	for k, v := range p.Extra {
		body[k] = v
	}
	writeJSON(w, p.Status, map[string]any{"error": body})
}

func v1Invalid(w http.ResponseWriter, r *http.Request, field, why string) {
	v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: field + ": " + why, Fields: map[string]string{field: why}})
}

// v1Decode reads a JSON body strictly: unknown fields and trailing data are
// refused, so a typo never silently does nothing.
func requestHasBody(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return false
	}
	if r.ContentLength > 0 {
		return true
	}
	br := bufio.NewReader(r.Body)
	for {
		b, err := br.ReadByte()
		if err != nil {
			r.Body, r.ContentLength = http.NoBody, 0
			return false
		}
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' {
			_ = br.UnreadByte()
			r.Body = struct {
				io.Reader
				io.Closer
			}{br, r.Body}
			return true
		}
	}
}

func v1Decode(w http.ResponseWriter, r *http.Request, out any) bool {
	if r.Body == nil || r.ContentLength == 0 {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "a JSON body is required"})
		return false
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		if errors.Is(err, io.EOF) {
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "a JSON body is required"})
			return false
		}
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "body_too_large", Message: "the body is larger than 1 MB"})
			return false
		}
		if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			name = strings.Trim(name, `"`)
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "unknown field " + strconv.Quote(name), Fields: map[string]string{name: "unknown field"}})
			return false
		}
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) && wrongType.Field != "" {
			why := "must be " + jsonKind(wrongType.Type)
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: wrongType.Field + ": " + why, Fields: map[string]string{wrongType.Field: why}})
			return false
		}
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "invalid JSON: " + strings.TrimPrefix(err.Error(), "json: ")})
		return false
	}
	if dec.More() {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "the body holds more than one JSON value"})
		return false
	}
	return true
}

func jsonKind(t reflect.Type) string {
	if t == nil {
		return "another type"
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "a whole number"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Slice, reflect.Array:
		return "a list"
	case reflect.Map, reflect.Struct:
		return "an object"
	}
	return "another type"
}

// ---------------------------------------------------------------- mount

func (d *Daemon) mountAPIv1(r chi.Router) {
	r.Route("/v1", func(r chi.Router) {
		r.Use(d.v1Entry, d.v1Auth, d.hostUserGuard, d.v1Guard(r), d.v1Limit, d.v1Idempotency)
		r.Get("/openapi.json", d.v1OpenAPI)
		r.Get("/llms.txt", d.v1LLMSTxt)
		r.Get("/me", d.v1Me)
		r.Patch("/me", d.v1PatchMe)
		r.Get("/agents", d.v1ListAgents)
		r.Get("/agents/lookup", d.v1LookupAgent)
		r.Get("/agents/{agent}", d.v1GetAgent)
		r.Get("/agents/{agent}/icon", d.v1AgentIcon)
		r.Get("/agents/{agent}/docs", d.v1AgentDocs)
		r.Get("/agents/{agent}/docs/{page}", d.v1AgentDocsPage)
		r.Get("/agents/{agent}/llms.txt", d.v1AgentLLMSTxt)
		r.Post("/agents/{agent}/invoke", d.v1InvokeAgent)
		r.Post("/agents/{agent}/functions/{function}", d.v1CallAgentFunction)
		r.Get("/agents/{agent}/skills", d.v1ListSkills)
		r.Get("/agents/{agent}/skills/{skill}", d.v1GetSkill)
		r.Put("/agents/{agent}/skills/{skill}", d.v1PutSkill)
		r.Delete("/agents/{agent}/skills/{skill}", d.v1DeleteSkill)
		r.Get("/agents/{agent}/snippets", d.v1ListSnippets)
		r.Put("/agents/{agent}/snippets/{snippet}", d.v1PutSnippet)
		r.Delete("/agents/{agent}/snippets/{snippet}", d.v1DeleteSnippet)
		r.Get("/agents/{agent}/connectors", d.v1ListConnectors)
		r.Post("/agents/{agent}/connectors/{connector}/connect", d.v1ConnectConnector)
		r.Post("/agents/{agent}/connectors/{connector}/complete", d.v1CompleteConnector)
		r.Delete("/agents/{agent}/connectors/{connector}", d.v1DisconnectConnector)
		r.Post("/conversations", d.v1CreateConversation)
		r.Get("/conversations", d.v1ListConversations)
		r.Get("/conversations/{conversation}", d.v1GetConversation)
		r.Patch("/conversations/{conversation}", d.v1PatchConversation)
		r.Delete("/conversations/{conversation}", d.v1DeleteConversation)
		r.Post("/conversations/{conversation}/messages", d.v1SendMessage)
		r.Get("/conversations/{conversation}/messages", d.v1ListMessages)
		r.Get("/conversations/{conversation}/events", d.v1ConversationEvents)
		r.Post("/conversations/{conversation}/replay", d.v1LoadReplay)
		r.Post("/conversations/{conversation}/replay/history", d.v1ReplayHistory)
		r.Get("/conversations/{conversation}/replay", d.v1ReplayStatus)
		r.Delete("/conversations/{conversation}/replay", d.v1EndReplay)
		r.Get("/conversations/{conversation}/agents", d.v1ListRuns)
		r.Get("/conversations/{conversation}/context", d.v1GetContext)
		r.Get("/conversations/{conversation}/queue", d.v1ListQueue)
		r.Delete("/conversations/{conversation}/queue/{entry}", d.v1DeleteQueueEntry)
		r.Post("/conversations/{conversation}/compact", d.v1CompactConversation)
		r.Post("/conversations/{conversation}/fork", d.v1ForkConversation)
		r.Get("/conversations/{conversation}/export", d.v1ExportConversation)
		r.Get("/conversations/{conversation}/tasks", d.v1ListTasks)
		r.Post("/conversations/{conversation}/tasks/{task}/cancel", d.v1CancelTask)
		r.Post("/conversations/{conversation}/screens/{call}", d.v1CallFromScreen)
		r.Get("/conversations/{conversation}/memory", d.v1ConversationMemory)
		r.Post("/conversations/{conversation}/feedback", d.v1PostFeedback)
		r.Get("/conversations/{conversation}/pins", d.v1GetPins)
		r.Post("/conversations/{conversation}/pins", d.v1PostPin)
		r.Post("/conversations/{conversation}/voice", d.v1OpenVoice)
		r.Get("/events", d.v1AllEvents)
		r.Post("/files", d.v1UploadFile)
		r.Get("/files/{hash}", d.v1GetFile)
		r.Post("/audio/transcriptions", d.v1TranscribeAudio)
		r.Post("/conversations/{conversation}/cancel", d.v1Cancel)
		r.Post("/conversations/{conversation}/approvals/{approval}", d.v1Approve)
		r.Get("/users", d.v1ListUsers)
		r.Put("/users/{user}", d.v1PutUser)
		r.Get("/users/{user}", d.v1GetUser)
		r.Delete("/users/{user}", d.v1DeleteUser)
		r.Post("/users/{user}/sign-out", d.v1SignOutUser)
		r.Post("/users/{user}/launch", d.v1LaunchUser)
		r.Post("/users/{user}/token", d.v1MintUserToken)
		r.Put("/users/{user}/plan", d.v1SetUserPlan)
		r.Get("/channels/{channel}/links", d.v1ChannelLinks)
		r.Put("/channels/{channel}/links/{sender}", d.v1PutChannelLink)
		r.Get("/channels/{channel}/links/{sender}", d.v1ChannelLink)
		r.Delete("/channels/{channel}/links/{sender}", d.v1ChannelLink)
		r.Put("/channels/{channel}/links/{sender}/pause", d.v1PauseOnChannel)
		r.Delete("/channels/{channel}/links/{sender}/pause", d.v1PauseOnChannel)
		r.Get("/channels/{channel}/accounts", d.v1ChannelAccounts)
		r.Post("/channels/{channel}/connect-links", d.v1ChannelConnectLink)
		r.Put("/channels/{channel}/accounts/{account}", d.v1PutChannelAccount)
		r.Get("/channels/{channel}/accounts/{account}", d.v1ChannelAccount)
		r.Delete("/channels/{channel}/accounts/{account}", d.v1ChannelAccount)
		r.Post("/channels/{channel}/messages", d.v1TellOnChannel)
		r.Post("/channels/{channel}/turns", d.v1AskOnChannel)
		r.Get("/channels/{channel}/messages/{message}", d.v1ChannelMessage)
		r.Post("/channels/{channel}/link-codes", d.v1ChannelLinkCode)
		r.Get("/plans", d.v1ListPlans)
		r.Put("/plans/{plan}", d.v1PutPlan)
		r.Delete("/plans/{plan}", d.v1DeletePlan)
		r.Get("/users/{user}/usage", d.v1UserUsage)
		d.mountAPIv1Knowledge(r)
		for _, mount := range apiV1Mounts {
			mount(d, r)
		}
		r.Get("/conversations/{conversation}/files", d.v1ConversationFiles)
		r.Get("/conversations/{conversation}/files/content", d.v1ReadConversationFile)
		r.Put("/conversations/{conversation}/files/content", d.v1WriteConversationFile)
		r.Post("/conversations/{conversation}/files/ops", d.v1ConversationFileOp)
		r.Post("/conversations/{conversation}/files/link", d.v1ConversationFileLink)
		r.Get("/conversations/{conversation}/files/diff", d.v1ConversationFilesDiff)
		r.Get("/conversations/{conversation}/files/history", d.v1ConversationFileHistory)
		r.Post("/conversations/{conversation}/files/review", d.v1ConversationFilesReview)
		r.Get("/workspace", d.v1WorkspaceInspect)
		r.Post("/workspace/git-init", d.v1WorkspaceGitInit)
		r.Get("/workspace/files", d.v1WorkspaceFiles)
		r.Get("/workspace/files/content", d.v1WorkspaceFileContent)
		r.NotFound(func(w http.ResponseWriter, r *http.Request) {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "not_found", Message: "no such endpoint"})
		})
		r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			v1Fail(w, r, v1Problem{Status: http.StatusMethodNotAllowed, Code: "method_not_allowed", Message: "this endpoint does not accept " + r.Method})
		})
	})
}

var v1TraceRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

func v1NewTrace() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return "tr_" + hex.EncodeToString(b[:])
}

// v1Entry: trace id, no caching, body cap, and a panic never leaks details.
func (d *Daemon) v1Entry(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trace := r.Header.Get("X-Trace-Id")
		if !v1TraceRe.MatchString(trace) {
			trace = v1NewTrace()
		}
		r = r.WithContext(context.WithValue(r.Context(), v1TraceKey, trace))
		h := w.Header()
		h.Set("X-Trace-Id", trace)
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Body != nil {
			limit := int64(v1MaxBody)
			switch {
			case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, v1ReplaySuffix) || strings.HasSuffix(r.URL.Path, v1ReplaySuffix+"/history")):
				limit = v1DefaultReplayMax
				if d.cfg != nil && d.cfg.Replay.MaxBytes > 0 {
					limit = d.cfg.Replay.MaxBytes
				}
			case r.Method == http.MethodPost && r.URL.Path == "/v1/files":
				limit = int64(v1FileMaxBytes) + (1 << 20)
			case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/transcriptions":
				limit = int64(transcribeMaxBytes) + (1 << 20)
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("api v1: panic", "trace", trace, "path", r.URL.Path, "panic", rec)
				v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- identity

func v1IsPublicDiscovery(r *http.Request) bool {
	return r.Method == http.MethodGet && (r.URL.Path == "/v1/openapi.json" || r.URL.Path == "/v1/llms.txt")
}

func (d *Daemon) v1Auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearerOf(r)
		if tok == "" {
			if v1IsPublicDiscovery(r) {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), v1PrincipalKey, &v1Principal{Scope: "public:" + r.RemoteAddr})))
				return
			}
			v1Fail(w, r, v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "send your key as Authorization: Bearer <key>"})
			return
		}
		var p *v1Principal
		var prob *v1Problem
		switch {
		case strings.HasPrefix(tok, publicapi.KeySecret+"_"):
			p, prob = d.v1ProjectPrincipal(r, tok)
		case strings.HasPrefix(tok, publicapi.TokenPrefix):
			p, prob = d.v1EndUserPrincipal(r, tok)
		case strings.HasPrefix(tok, publicapi.KeyPublic+"_"):
			prob = &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "publishable keys cannot call the API directly; mint a user token with POST /v1/users/{id}/token"}
		default:
			p, prob = d.v1AccountPrincipal(r, tok)
		}
		if prob != nil {
			v1Fail(w, r, *prob)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), v1PrincipalKey, p)))
	})
}

func (d *Daemon) v1ProjectPrincipal(r *http.Request, tok string) (*v1Principal, *v1Problem) {
	if r.Header.Get("Origin") != "" {
		return nil, &v1Problem{Status: http.StatusForbidden, Code: "server_only", Message: "secret keys are server-side only; never send one from a browser"}
	}
	if d.cfg == nil || !d.cfg.PublicAPI.Enabled || d.gdb == nil {
		return nil, &v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "projects are not available on this server", RetryAfter: 30}
	}
	st := publicapi.New(d.gdb)
	proj, kind, err := st.ResolveKey(r.Context(), tok)
	if errors.Is(err, publicapi.ErrDisabled) {
		return nil, &v1Problem{Status: http.StatusForbidden, Code: "project_disabled", Message: "this project is disabled"}
	}
	if err != nil || kind != publicapi.KeySecret {
		return nil, &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "invalid or revoked key"}
	}
	sum := sha256.Sum256([]byte(tok))
	p := &v1Principal{Kind: v1Project, Project: proj, Scope: "p:" + proj.ID + ":" + hex.EncodeToString(sum[:6])}
	ext := strings.TrimSpace(brand.User(r.Header))
	if ext == "" {
		return p, nil
	}
	if strings.HasPrefix(r.URL.Path, "/v1/users") || strings.HasPrefix(r.URL.Path, "/v1/channels") {
		return nil, &v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: v1UserHeader + " is not used here: the request names the user", Fields: map[string]string{v1UserHeader: "not allowed"}}
	}
	if !publicapi.ValidExternalID(ext) {
		return nil, &v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: v1UserHeader + ": 1 to 128 characters among letters, digits and . _ : @ + -", Fields: map[string]string{v1UserHeader: "invalid"}}
	}
	u, err := st.FindEndUser(r.Context(), proj.ID, ext)
	if errors.Is(err, publicapi.ErrNotFound) {
		if r.Method == http.MethodGet {
			return nil, &v1Problem{Status: http.StatusNotFound, Code: "user_not_found", Message: "no user with this id in the project"}
		}
		u, err = st.EnsureEndUser(r.Context(), proj.ID, ext, publicapi.UserToken, "")
		p.UserCreated = err == nil
	}
	if prob := v1UserErr(err); prob != nil {
		return nil, prob
	}
	if u.Kind != publicapi.UserToken {
		return nil, &v1Problem{Status: http.StatusConflict, Code: "user_conflict", Message: "this id belongs to a user who signs in by themselves; the API acts only for users it names"}
	}
	if u.Disabled {
		return nil, &v1Problem{Status: http.StatusForbidden, Code: "user_disabled", Message: "this user is disabled"}
	}
	if prob := v1BillTo(r, st, u); prob != nil {
		return nil, prob
	}
	exp := time.Now().Add(v1InternalToken)
	p.User = u
	p.bearer = publicapi.MintEndUserToken(d.endUserTokenKey(), publicapi.EndUserClaims{ProjectID: proj.ID, EndUserID: u.ID, Exp: exp.Unix(), Gen: u.TokenGen})
	return p, nil
}

// v1BillTo counts the user's usage as that of the one the request names. It gives no right over that user.
func v1BillTo(r *http.Request, st *publicapi.Store, u *models.PublicEndUser) *v1Problem {
	named := strings.TrimSpace(r.Header.Get(v1BilledHeader))
	if named == "" {
		return nil
	}
	invalid := &v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: v1BilledHeader + ": another user of this project", Fields: map[string]string{v1BilledHeader: "invalid"}}
	payer, err := st.FindEndUser(r.Context(), u.ProjectID, named)
	if errors.Is(err, publicapi.ErrNotFound) {
		return invalid
	}
	if err == nil {
		err = st.BillEndUserTo(r.Context(), u, payer)
	}
	if errors.Is(err, publicapi.ErrBadInput) {
		return invalid
	}
	return v1UserErr(err)
}

func v1UserErr(err error) *v1Problem {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, publicapi.ErrDisabled):
		return &v1Problem{Status: http.StatusForbidden, Code: "user_disabled", Message: "this user is disabled"}
	case errors.Is(err, publicapi.ErrBadInput):
		return &v1Problem{Status: http.StatusConflict, Code: "user_conflict", Message: "this id is already used by another kind of user"}
	case errors.Is(err, publicapi.ErrNotFound):
		return &v1Problem{Status: http.StatusNotFound, Code: "user_not_found", Message: "no user with this id in the project"}
	}
	slog.Error("api v1: user lookup", "err", err)
	return &v1Problem{Status: http.StatusInternalServerError}
}

func (d *Daemon) v1AccountPrincipal(r *http.Request, tok string) (*v1Principal, *v1Problem) {
	if brand.User(r.Header) != "" {
		return nil, &v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: v1UserHeader + " is only for project keys (sk_)", Fields: map[string]string{v1UserHeader: "not allowed"}}
	}
	var claims *VerifierClaims
	var err error
	switch {
	case strings.HasPrefix(tok, apiKeyPrefix):
		var id *apiKeyIdentity
		if id, err = d.exchangeAPIKey(r.Context(), tok); err == nil {
			claims = id.Claims
		}
	case d.jwtVerifier != nil:
		claims, err = d.jwtVerifier.Verify(r.Context(), tok)
	default:
		return nil, &v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "accounts are not available on this server", RetryAfter: 30}
	}
	if err != nil || claims == nil || claims.UserID == "" {
		return nil, &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "invalid, expired or revoked key"}
	}
	if embedUserFromClaims(claims) != nil {
		return nil, &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "visitor tokens cannot use the API"}
	}
	return &v1Principal{Kind: v1Account, Account: claims.UserID, Scope: "a:" + claims.UserID, Claims: claims, bearer: tok}, nil
}

// ---------------------------------------------------------------- limits

type v1Bucket struct {
	tokens float64
	last   time.Time
}

type v1Limiter struct {
	mu      sync.Mutex
	buckets map[string]*v1Bucket
}

var v1RateLimiter = &v1Limiter{buckets: map[string]*v1Bucket{}}

// take spends one request from key's bucket (perMin per minute, bursts up to
// perMin). It returns whether the request may go, what is left, and the seconds
// until the next request is possible.
func (l *v1Limiter) take(key string, perMin int, now time.Time) (bool, int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rate := float64(perMin) / 60
	b := l.buckets[key]
	if b == nil {
		b = &v1Bucket{tokens: float64(perMin), last: now}
		l.buckets[key] = b
		if len(l.buckets) > 50000 {
			for k, x := range l.buckets {
				if now.Sub(x.last) > 10*time.Minute {
					delete(l.buckets, k)
				}
			}
		}
	}
	b.tokens = math.Min(float64(perMin), b.tokens+now.Sub(b.last).Seconds()*rate)
	b.last = now
	if b.tokens < 1 {
		return false, 0, int(math.Ceil((1 - b.tokens) / rate))
	}
	b.tokens--
	return true, int(b.tokens), 0
}

func (d *Daemon) v1Limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := v1PrincipalOf(r.Context())
		perMin := envLimit("TIDE_API_REQUESTS_PER_MIN", 0)
		if perMin <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		ok, left, wait := v1RateLimiter.take(p.Scope, perMin, time.Now())
		h := w.Header()
		h.Set("RateLimit-Limit", strconv.Itoa(perMin))
		h.Set("RateLimit-Remaining", strconv.Itoa(left))
		if !ok {
			h.Set("RateLimit-Reset", strconv.Itoa(wait))
			v1Fail(w, r, v1Problem{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "too many requests for this key", RetryAfter: wait})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- idempotency

const (
	v1IdemTTL   = 24 * time.Hour
	v1IdemStale = 10 * time.Minute
)

var v1IdemKeyRe = regexp.MustCompile(`^[\x21-\x7e]{1,255}$`)

type v1Capture struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (c *v1Capture) WriteHeader(s int) {
	if c.status == 0 {
		c.status = s
	}
	c.ResponseWriter.WriteHeader(s)
}

func (c *v1Capture) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	c.body.Write(b)
	return c.ResponseWriter.Write(b)
}

func (d *Daemon) v1Idempotency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" || r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		if !v1IdemKeyRe.MatchString(key) {
			v1Invalid(w, r, "Idempotency-Key", "1 to 255 visible ASCII characters")
			return
		}
		if d.idempotency == nil {
			next.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "body_too_large", Message: "the body is larger than 1 MB"})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		sum := sha256.New()
		io.WriteString(sum, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+"\n"+brand.User(r.Header)+"\n")
		sum.Write(raw)
		hash := hex.EncodeToString(sum.Sum(nil))
		scope := v1PrincipalOf(r.Context()).Scope

		state, first, err := d.idempotency.Begin(scope, key, hash)
		if err != nil {
			slog.Error("api v1: idempotency", "err", err)
			v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "try again in a moment", RetryAfter: 2})
			return
		}
		switch state {
		case idempotency.Reused:
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "idempotency_key_reused", Message: "this Idempotency-Key was used with a different request"})
			return
		case idempotency.Running:
			v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "idempotency_key_in_use", Message: "a request with this key is still running", RetryAfter: 1})
			return
		case idempotency.Replay:
			w.Header().Set("Idempotent-Replayed", "true")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(first.Status)
			_, _ = w.Write(first.Body)
			return
		}

		c := &v1Capture{ResponseWriter: w}
		defer func() {
			var err error
			if c.status == 0 || c.status >= 500 || c.status == http.StatusTooManyRequests || c.status == http.StatusConflict {
				err = d.idempotency.Release(scope, key)
			} else {
				err = d.idempotency.Finish(scope, key, idempotency.Answer{Status: c.status, Body: c.body.Bytes()})
			}
			if err != nil {
				slog.Error("api v1: idempotency", "err", err)
			}
		}()
		next.ServeHTTP(c, r)
	})
}

// ---------------------------------------------------------------- internal calls

type v1Reply struct {
	Status int
	Body   []byte
}

func (x v1Reply) decode(out any) error { return json.Unmarshal(x.Body, out) }

// v1Call runs one internal route under the caller's identity, through the full
// router: authentication, the visitor guard, rate limits and quotas included.
func (d *Daemon) v1Call(r *http.Request, method, path string, query url.Values, body any) v1Reply {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return v1Reply{Status: http.StatusInternalServerError}
		}
		rdr = bytes.NewReader(raw)
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, (*chi.Context)(nil))
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return v1Reply{Status: http.StatusInternalServerError}
	}
	req.RemoteAddr = r.RemoteAddr
	req.Host = r.Host
	req.Header.Set("Authorization", "Bearer "+v1PrincipalOf(r.Context()).bearer)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Request-Id", v1TraceOf(r.Context()))
	rec := httptest.NewRecorder()
	d.v1Router().ServeHTTP(rec, req)
	return v1Reply{Status: rec.Code, Body: rec.Body.Bytes()}
}

func (d *Daemon) v1Router() http.Handler {
	if d.v1Handler != nil {
		return d.v1Handler
	}
	return d.httpSrv.Router()
}

// v1Relay turns an internal error answer into the API's error form.
func v1Relay(w http.ResponseWriter, r *http.Request, x v1Reply) {
	var e struct {
		Error   any            `json:"error"`
		Message string         `json:"message"`
		Quota   map[string]any `json:"quota"`
	}
	_ = json.Unmarshal(x.Body, &e)
	code, _ := e.Error.(string)
	if code == "" {
		code = strings.ReplaceAll(strings.ToLower(http.StatusText(x.Status)), " ", "_")
	}
	p := v1Problem{Status: x.Status, Code: code, Message: e.Message}
	if p.Message == "" {
		p.Message = http.StatusText(x.Status)
	}
	switch x.Status {
	case http.StatusUnauthorized:
		p.Code, p.Message = "unauthorized", "invalid, expired or revoked key"
	case http.StatusForbidden:
		if code == "forbidden" || code == "" {
			p.Code, p.Message = "forbidden", "not allowed for this key"
		}
	case http.StatusNotFound:
		if !strings.HasSuffix(code, "_not_found") {
			p.Code = "not_found"
		}
	case http.StatusTooManyRequests:
		p.RetryAfter = 60
		if e.Quota != nil {
			p.Extra = map[string]any{"quota": e.Quota}
			if at, ok := e.Quota["resets_at"].(string); ok {
				if t, err := time.Parse(time.RFC3339, at); err == nil {
					p.RetryAfter = max(1, int(time.Until(t).Seconds()))
				}
			}
		}
	}
	if x.Status >= 500 {
		slog.Warn("api v1: internal route failed", "trace", v1TraceOf(r.Context()), "status", x.Status, "code", code)
	}
	v1Fail(w, r, p)
}

func v1OK(w http.ResponseWriter, status int, body any) { writeJSON(w, status, body) }

func v1Time(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
