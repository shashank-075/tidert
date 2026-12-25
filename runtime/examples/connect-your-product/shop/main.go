// A small shop plugged into the runtime the way a real product is:
//
//   - its users: the shop signs its customers' tokens and publishes its keys,
//     like any identity provider (Supabase, Auth0, Keycloak…);
//   - its tools: list_orders and refund_order, over MCP, called by the runtime
//     with the customer's own token, so the agent only does what they may do;
//   - its screen: a chat page that talks to the shop's server, which talks to
//     the runtime's public API (docs-site/docs/api/api-your-interface.md).
//
// Run it with `go run ./examples/connect-your-product/shop` (see README.md).
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	addr      = "127.0.0.1:3000"
	issuer    = "http://127.0.0.1:3000"
	audience  = "shop-users"
	keyID     = "shop-1"
	appID     = "shop-assistant"
	mcpServer = "shop"
	clientID  = "shop-backend"
)

//go:embed index.html
var page []byte

var (
	runtimeURL   = strings.TrimRight(envOr("RUNTIME_URL", "http://127.0.0.1:8000"), "/")
	clientSecret = os.Getenv("SHOP_CLIENT_SECRET")
	signingKey   *ecdsa.PrivateKey
)

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// ---- The shop's data -------------------------------------------------------

type order struct {
	ID       string `json:"id"`
	Item     string `json:"item"`
	Cents    int    `json:"cents"`
	Refunded bool   `json:"refunded"`
}

var (
	mu     sync.Mutex
	orders = map[string][]*order{
		"alice": {{ID: "1041", Item: "Linen shirt", Cents: 4990}, {ID: "1043", Item: "Canvas tote", Cents: 1890}},
		"bob":   {{ID: "1042", Item: "Wool scarf", Cents: 3500}},
	}
)

func ordersOf(user string) []order {
	mu.Lock()
	defer mu.Unlock()
	out := make([]order, 0, len(orders[user]))
	for _, o := range orders[user] {
		out = append(out, *o)
	}
	return out
}

func euros(cents int) string { return fmt.Sprintf("€%d.%02d", cents/100, cents%100) }

// ---- The shop's users: it signs their tokens and publishes its keys --------

func signUser(user string) (string, error) {
	now := time.Now()
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": issuer, "aud": audience, "sub": user,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = keyID
	return tok.SignedString(signingKey)
}

// userOf is the customer behind a bearer token the shop signed: the runtime
// calls the shop's tools with it, and the shop trusts nothing else.
func userOf(r *http.Request) (string, bool) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return "", false
	}
	tok, err := jwt.Parse(raw, func(*jwt.Token) (any, error) { return &signingKey.PublicKey, nil },
		jwt.WithValidMethods([]string{"ES256"}), jwt.WithIssuer(issuer), jwt.WithAudience(audience))
	if err != nil {
		return "", false
	}
	sub, _ := tok.Claims.GetSubject()
	_, known := orders[sub]
	return sub, known
}

func jwks(w http.ResponseWriter, _ *http.Request) {
	pub := signingKey.PublicKey
	b := func(n []byte) string { return base64.RawURLEncoding.EncodeToString(n) }
	x, y := make([]byte, 32), make([]byte, 32)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	writeJSON(w, map[string]any{"keys": []map[string]string{{"kty": "EC", "crv": "P-256", "kid": keyID, "use": "sig", "alg": "ES256", "x": b(x), "y": b(y)}}})
}

// ---- The shop's tools, over MCP --------------------------------------------

type refundInput struct {
	OrderID string `json:"order_id" jsonschema:"the id of the order to refund, as list_orders gives it"`
}

func shopTools(user string) *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "shop", Version: "1.0.0"}, nil)
	text := func(s string, isError bool) *mcpsdk.CallToolResult {
		return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: s}}, IsError: isError}
	}
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "list_orders", Description: "The signed-in customer's orders: id, item, amount in cents, refunded or not."},
		func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
			out, _ := json.Marshal(ordersOf(user))
			return text(string(out), false), nil, nil
		})
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "refund_order", Description: "Refunds one of the customer's orders to their card. The customer approves it first."},
		func(_ context.Context, req *mcpsdk.CallToolRequest, in refundInput) (*mcpsdk.CallToolResult, any, error) {
			mu.Lock()
			defer mu.Unlock()
			var o *order
			for _, x := range orders[user] {
				if x.ID == in.OrderID {
					o = x
				}
			}
			switch {
			case o == nil:
				return text("There is no order "+in.OrderID+" for this customer.", true), nil, nil
			case o.Refunded:
				return text("Order "+o.ID+" is already refunded.", true), nil, nil
			}
			// Before asking the customer, the runtime asks the shop for the card
			// they will approve: the shop says exactly what will happen, and runs nothing.
			if req.Params.Meta["phase"] == "approval_card" {
				return text(fmt.Sprintf("Refund order %s\n%s · %s → back to your card", o.ID, o.Item, euros(o.Cents)), false), nil, nil
			}
			o.Refunded = true
			out, _ := json.Marshal(map[string]any{"refunded": o.ID, "amount": euros(o.Cents)})
			return text(string(out), false), nil, nil
		})
	return srv
}

func mcpHandler() http.Handler {
	tools := mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server {
		user, _ := userOf(r)
		return shopTools(user)
	}, &mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := userOf(r); !ok {
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		tools.ServeHTTP(w, r)
	})
}

// ---- The shop's server, between its page and the runtime -------------------

// runtimeFor exchanges the customer's token for a runtime token, and lends the
// customer's token to the runtime for the shop's tools until it expires.
func runtimeFor(ctx context.Context, user string) (string, error) {
	userToken, err := signUser(user)
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type":         {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token":      {userToken},
		"subject_token_type": {"urn:ietf:params:oauth:token-type:jwt"},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, runtimeURL+"/oauth/token", strings.NewReader(form.Encode()))
	req.SetBasicAuth(clientID, clientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var exchanged struct {
		AccessToken string `json:"access_token"`
	}
	if err := call(req, &exchanged); err != nil {
		return "", fmt.Errorf("token exchange: %w", err)
	}
	lend := map[string]any{"access_token": userToken, "expires_in": 3600}
	if err := runtimeJSON(ctx, exchanged.AccessToken, http.MethodPost, "/api/apps/"+appID+"/mcp/"+mcpServer+"/oauth-token", lend, nil); err != nil {
		return "", fmt.Errorf("lend the customer's token: %w", err)
	}
	return exchanged.AccessToken, nil
}

func runtimeJSON(ctx context.Context, token, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequestWithContext(ctx, method, runtimeURL+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	return call(req, out)
}

func call(req *http.Request, out any) error {
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %d %s", req.Method, req.URL.Path, res.StatusCode, raw)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func signedIn(w http.ResponseWriter, r *http.Request) (string, bool) {
	c, err := r.Cookie("customer")
	if err != nil || orders[c.Value] == nil {
		http.Error(w, "sign in first", http.StatusUnauthorized)
		return "", false
	}
	return c.Value, true
}

// send posts the customer's message: it opens the conversation the first time.
func send(w http.ResponseWriter, r *http.Request) {
	user, ok := signedIn(w, r)
	if !ok {
		return
	}
	var in struct{ Conversation, Message string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Message) == "" {
		http.Error(w, "write a message", http.StatusBadRequest)
		return
	}
	token, err := runtimeFor(r.Context(), user)
	if err != nil {
		fail(w, err)
		return
	}
	// What the agent knows about the moment: the page the customer is on.
	moment := map[string]any{"page": "/orders"}
	var out struct {
		ID      string `json:"id"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if in.Conversation == "" {
		err = runtimeJSON(r.Context(), token, http.MethodPost, "/v1/conversations", map[string]any{"agent": appID, "message": in.Message, "wait": 0, "context": moment}, &out)
	} else {
		out.ID = in.Conversation
		err = runtimeJSON(r.Context(), token, http.MethodPost, "/v1/conversations/"+url.PathEscape(in.Conversation)+"/messages", map[string]any{"content": in.Message, "wait": 0, "context": moment}, &out)
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]string{"conversation": out.ID})
}

// events relays the conversation's events to the page as they come.
func events(w http.ResponseWriter, r *http.Request) {
	user, ok := signedIn(w, r)
	if !ok {
		return
	}
	token, err := runtimeFor(r.Context(), user)
	if err != nil {
		fail(w, err)
		return
	}
	q := r.URL.Query()
	path := fmt.Sprintf("/v1/conversations/%s/events?since=%s&until=%s", url.PathEscape(q.Get("conversation")), url.QueryEscape(q.Get("since")), url.QueryEscape(q.Get("until")))
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, runtimeURL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		fail(w, err)
		return
	}
	defer res.Body.Close()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(res.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 4096)
	for {
		n, err := res.Body.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

// decide answers an approval card (approve or deny, with a reason) or a question.
func decide(w http.ResponseWriter, r *http.Request) {
	user, ok := signedIn(w, r)
	if !ok {
		return
	}
	var in struct{ Conversation, Approval, Decision, Reason string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || (in.Decision != "approve" && in.Decision != "deny") {
		http.Error(w, "approve or deny", http.StatusBadRequest)
		return
	}
	token, err := runtimeFor(r.Context(), user)
	if err == nil {
		body := map[string]any{"decision": in.Decision}
		if in.Reason != "" {
			body["reason"] = in.Reason
		}
		err = runtimeJSON(r.Context(), token, http.MethodPost, "/v1/conversations/"+url.PathEscape(in.Conversation)+"/approvals/"+url.PathEscape(in.Approval), body, nil)
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func cancel(w http.ResponseWriter, r *http.Request) {
	user, ok := signedIn(w, r)
	if !ok {
		return
	}
	token, err := runtimeFor(r.Context(), user)
	if err == nil {
		err = runtimeJSON(r.Context(), token, http.MethodPost, "/v1/conversations/"+url.PathEscape(r.URL.Query().Get("conversation"))+"/cancel", map[string]any{}, nil)
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func fail(w http.ResponseWriter, err error) {
	log.Printf("shop: %v", err)
	http.Error(w, "The assistant is not available right now.", http.StatusBadGateway)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	if clientSecret == "" {
		log.Fatal("SHOP_CLIENT_SECRET is not set: see examples/connect-your-product/README.md")
	}
	var err error
	if signingKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/jwks.json", jwks)
	mux.Handle("/mcp", mcpHandler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	mux.HandleFunc("POST /signin", func(w http.ResponseWriter, r *http.Request) {
		user := r.FormValue("customer")
		if orders[user] == nil {
			http.Error(w, "unknown customer", http.StatusBadRequest)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "customer", Value: user, Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /api/orders", func(w http.ResponseWriter, r *http.Request) {
		if user, ok := signedIn(w, r); ok {
			writeJSON(w, map[string]any{"customer": user, "orders": ordersOf(user)})
		}
	})
	mux.HandleFunc("POST /api/send", send)
	mux.HandleFunc("GET /api/events", events)
	mux.HandleFunc("POST /api/decide", decide)
	mux.HandleFunc("POST /api/cancel", cancel)
	log.Printf("the shop is open on http://%s (runtime: %s)", addr, runtimeURL)
	if err := http.ListenAndServe(addr, mux); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
