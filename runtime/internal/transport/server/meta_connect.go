package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

const (
	viaMeta          = "meta"
	metaPickTTL      = 15 * time.Minute
	metaStateTTL     = 30 * time.Minute
	metaLoginScopes  = "pages_show_list,pages_messaging,pages_manage_metadata,pages_read_engagement,pages_manage_engagement,instagram_basic,instagram_manage_messages,instagram_manage_comments,business_management"
	metaPageFields   = "messages,messaging_postbacks,feed"
	metaPickPagesMax = 100
)

func metaAppID() string     { return strings.TrimSpace(os.Getenv("META_APP_ID")) }
func metaAppSecret() string { return strings.TrimSpace(os.Getenv("META_APP_SECRET")) }
func metaVerifyToken() string {
	return strings.TrimSpace(os.Getenv("META_WEBHOOK_VERIFY_TOKEN"))
}
func metaDirectEnabled() bool { return metaAppID() != "" && metaAppSecret() != "" }

func metaDirectFor(userID string) bool {
	return metaDirectEnabled() && userID != ""
}

func metaDialogBase() string {
	version := "v21.0"
	if parts := strings.Split(whatsappAPIBase(), "/"); len(parts) > 0 && strings.HasPrefix(parts[len(parts)-1], "v") {
		version = parts[len(parts)-1]
	}
	return firstNonEmpty(strings.TrimRight(strings.TrimSpace(os.Getenv("META_DIALOG_BASE")), "/"), "https://www.facebook.com/"+version) + "/dialog/oauth"
}

func (d *Daemon) metaRedirectURI() string {
	return d.publicAPIBase() + "/api/public/meta/callback"
}

func metaSign(payload string) string {
	mac := hmac.New(sha256.New, []byte("meta-connect|"+metaAppSecret()))
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func metaState(userID, appID, returnTo string, until time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(strings.Join([]string{userID, appID, returnTo, strconv.FormatInt(until.Unix(), 10)}, "\n")))
	return payload + "." + metaSign(payload)
}

func metaReadState(state string, now time.Time) (userID, appID, returnTo string, ok bool) {
	payload, sig, found := strings.Cut(state, ".")
	if !found || metaAppSecret() == "" || !hmac.Equal([]byte(sig), []byte(metaSign(payload))) {
		return "", "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", "", "", false
	}
	parts := strings.Split(string(raw), "\n")
	if len(parts) != 4 {
		return "", "", "", false
	}
	until, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || now.Unix() > until {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

type metaPickPage struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	IGID     string `json:"instagram_id,omitempty"`
	IGHandle string `json:"instagram_username,omitempty"`
	token    string
}

type metaPick struct {
	userID, appID string
	pages         []metaPickPage
	until         time.Time
}

var metaPicks sync.Map

func withQuery(raw string, key, value string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

func (d *Daemon) metaConnectStart(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	if userID == "" || userID == "anonymous" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in required")
		return
	}
	if !metaDirectFor(userID) {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "connecting to Facebook needs a Meta app: set META_APP_ID and META_APP_SECRET")
		return
	}
	var req struct {
		AppID    string `json:"app_id"`
		ReturnTo string `json:"return_to"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if !d.returnToAllowed(req.ReturnTo) {
		writeError(w, http.StatusBadRequest, "bad_return", "return_to must be a page of this site")
		return
	}
	if d.refuseChannelConnect(w, r, userID, "facebook") {
		return
	}
	const metaOAuthStateCookie = "tide_meta_oauth"
	stateVal := metaState(userID, firstNonEmpty(strings.TrimSpace(req.AppID), defaultChannelApp), req.ReturnTo, time.Now().Add(metaStateTTL))
	http.SetCookie(w, &http.Cookie{
		Name:     metaOAuthStateCookie,
		Value:    d.oauthStateTag(stateVal),
		Path:     "/api/public/meta/callback",
		MaxAge:   int(metaStateTTL.Seconds()),
		HttpOnly: true,
		Secure:   r.TLS != nil || strings.HasPrefix(d.publicAPIBase(), "https://"),
		SameSite: http.SameSiteLaxMode,
	})
	q := url.Values{"client_id": {metaAppID()}, "redirect_uri": {d.metaRedirectURI()}, "response_type": {"code"},
		"state": {stateVal}}
	if cfg := strings.TrimSpace(os.Getenv("META_LOGIN_CONFIG_ID")); cfg != "" {
		q.Set("config_id", cfg)
		q.Set("override_default_response_type", "true")
	} else {
		q.Set("scope", metaLoginScopes)
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": metaDialogBase() + "?" + q.Encode()})
}

func metaGraphGet(ctx context.Context, path string, q url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, whatsappAPIBase()+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach Facebook: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, waMaxBody))
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return fmt.Errorf("Facebook refused: %s", firstNonEmpty(e.Error.Message, http.StatusText(resp.StatusCode)))
	}
	return json.Unmarshal(raw, out)
}

func (d *Daemon) metaCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rawState := q.Get("state")
	sameBrowser := false
	if c, cerr := r.Cookie("tide_meta_oauth"); cerr == nil {
		http.SetCookie(w, &http.Cookie{Name: "tide_meta_oauth", Value: "", Path: "/api/public/meta/callback", MaxAge: -1, HttpOnly: true, Secure: d.mcpOAuthCookieSecure(r), SameSite: http.SameSiteLaxMode})
		if !hmac.Equal([]byte(c.Value), []byte(d.oauthStateTag(rawState))) {
			http.Redirect(w, r, d.webBase(), http.StatusFound)
			return
		}
		sameBrowser = true
	}
	userID, appID, returnTo, ok := metaReadState(rawState, time.Now())
	if !ok {
		http.Redirect(w, r, d.webBase(), http.StatusFound)
		return
	}
	fail := func(reason string) {
		http.Redirect(w, r, withQuery(returnTo, "meta", reason), http.StatusFound)
	}
	if q.Get("code") == "" {
		fail("cancelled")
		return
	}
	ctx := r.Context()
	var short struct {
		AccessToken string `json:"access_token"`
	}
	if err := metaGraphGet(ctx, "/oauth/access_token", url.Values{"client_id": {metaAppID()}, "client_secret": {metaAppSecret()},
		"redirect_uri": {d.metaRedirectURI()}, "code": {q.Get("code")}}, &short); err != nil || short.AccessToken == "" {
		d.metaLog("meta: code not exchanged", "err", fmt.Sprint(err))
		fail("failed")
		return
	}
	var long struct {
		AccessToken string `json:"access_token"`
	}
	userToken := short.AccessToken
	if metaGraphGet(ctx, "/oauth/access_token", url.Values{"grant_type": {"fb_exchange_token"}, "client_id": {metaAppID()},
		"client_secret": {metaAppSecret()}, "fb_exchange_token": {short.AccessToken}}, &long) == nil && long.AccessToken != "" {
		userToken = long.AccessToken
	}
	granted := metaGranted(ctx, userToken)
	if granted != nil && !granted["pages_messaging"] {
		fail("no_messages")
		return
	}
	noInstagram := granted != nil && !granted["instagram_manage_messages"]
	var accounts struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			AccessToken string `json:"access_token"`
			IG          *struct {
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"instagram_business_account"`
		} `json:"data"`
	}
	if err := metaGraphGet(ctx, "/me/accounts", url.Values{"access_token": {userToken}, "limit": {strconv.Itoa(metaPickPagesMax)},
		"fields": {"id,name,access_token,instagram_business_account{id,username}"}}, &accounts); err != nil {
		d.metaLog("meta: pages not read", "err", err.Error())
		fail("failed")
		return
	}
	var pages []metaPickPage
	for _, a := range accounts.Data {
		if a.ID == "" || a.AccessToken == "" {
			continue
		}
		p := metaPickPage{ID: a.ID, Name: a.Name, token: a.AccessToken}
		if a.IG != nil && !noInstagram {
			p.IGID, p.IGHandle = a.IG.ID, a.IG.Username
		}
		pages = append(pages, p)
	}
	if len(pages) == 0 {
		fail("no_page")
		return
	}
	if len(pages) == 1 && sameBrowser {
		if _, err := d.metaConnectPage(ctx, userID, appID, pages[0]); err != nil {
			d.metaLog("meta: page not connected", "err", err.Error())
			fail("failed")
			return
		}
		result := "connected"
		if noInstagram && len(accounts.Data) > 0 && accounts.Data[0].IG != nil {
			result = "connected_no_instagram"
		}
		http.Redirect(w, r, withQuery(returnTo, "meta", result), http.StatusFound)
		return
	}
	nonce := uuid.NewString()
	metaPicks.Store(nonce, metaPick{userID: userID, appID: appID, pages: pages, until: time.Now().Add(metaPickTTL)})
	http.Redirect(w, r, withQuery(returnTo, "meta_pick", nonce), http.StatusFound)
}

func (d *Daemon) metaPickFor(userID, nonce string) (metaPick, bool) {
	v, ok := metaPicks.Load(nonce)
	if !ok {
		return metaPick{}, false
	}
	pick := v.(metaPick)
	if pick.userID != userID || time.Now().After(pick.until) {
		return metaPick{}, false
	}
	return pick, true
}

func (d *Daemon) metaConnectPick(w http.ResponseWriter, r *http.Request) {
	pick, ok := d.metaPickFor(userIDOf(r.Context()), r.URL.Query().Get("nonce"))
	if !ok {
		writeError(w, http.StatusNotFound, "expired", "connect with Facebook again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": pick.pages})
}

func (d *Daemon) metaConnectFinish(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	var req struct {
		Nonce  string `json:"nonce"`
		PageID string `json:"page_id"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pick, ok := d.metaPickFor(userID, req.Nonce)
	if !ok {
		writeError(w, http.StatusNotFound, "expired", "connect with Facebook again")
		return
	}
	for _, p := range pick.pages {
		if p.ID != req.PageID {
			continue
		}
		page, err := d.metaConnectPage(r.Context(), userID, pick.appID, p)
		if err != nil {
			writeError(w, http.StatusBadGateway, "meta_refused", err.Error())
			return
		}
		metaPicks.Delete(req.Nonce)
		writeJSON(w, http.StatusOK, map[string]any{"page": d.metaPageView(page)})
		return
	}
	writeError(w, http.StatusNotFound, "not_found", "this Page was not in the list Facebook gave")
}

func (d *Daemon) metaConnectPage(ctx context.Context, userID, appID string, p metaPickPage) (*models.MetaPage, error) {
	if err := waGraph(ctx, http.MethodPost, "/"+url.PathEscape(p.ID)+"/subscribed_apps?subscribed_fields="+metaPageFields, p.token, nil, nil); err != nil {
		return nil, err
	}
	var page models.MetaPage
	d.gdb.WithContext(ctx).Where("user_id = ? AND page_id = ?", userID, p.ID).Limit(1).Find(&page)
	if page.ID == "" {
		verify, err := randomSecret()
		if err != nil {
			return nil, err
		}
		page = models.MetaPage{ID: uuid.NewString(), UserID: userID, PageID: p.ID, VerifyToken: verify, Comments: true, CreatedAt: time.Now().UTC()}
	}
	page.AppID, page.PageName, page.InstagramID, page.InstagramTag = firstNonEmpty(appID, page.AppID, defaultChannelApp), p.Name, p.IGID, p.IGHandle
	page.Via, page.ExternalID, page.Enabled = viaMeta, "", true
	if err := d.gdb.WithContext(ctx).Save(&page).Error; err != nil {
		return nil, err
	}
	st := d.ensureSecretStore()
	st.set(userID, metaSecretApp, metaTokenPrefix+page.ID, p.token)
	st.set(userID, metaSecretApp, metaSecretPrefix+page.ID, metaAppSecret())
	return &page, nil
}

func (d *Daemon) metaAppVerify(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	token := metaVerifyToken()
	if token == "" || q.Get("hub.mode") != "subscribe" || !hmac.Equal([]byte(q.Get("hub.verify_token")), []byte(token)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, q.Get("hub.challenge"))
}

func (d *Daemon) metaAppInbound(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, waMaxBody))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	secret := metaAppSecret()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	if secret == "" || !hmac.Equal([]byte("sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(r.Header.Get("X-Hub-Signature-256"))) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusOK)
	var in metaInbound
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	if in.Object == "whatsapp_business_account" {
		d.metaAppWhatsApp(ctx, raw)
		return
	}
	for _, e := range in.Entry {
		column := "page_id"
		if in.Object == "instagram" {
			column = "instagram_id"
		}
		var page models.MetaPage
		if e.ID == "" || d.gdb.WithContext(ctx).Where(column+" = ? AND via = ? AND enabled = ?", e.ID, viaMeta, true).Limit(1).Find(&page).Error != nil || page.ID == "" {
			continue
		}
		d.metaEntry(ctx, page, in.Object, e)
	}
}

func (d *Daemon) metaAppWhatsApp(ctx context.Context, raw []byte) {
	var in waInbound
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	seen := map[string]bool{}
	for _, e := range in.Entry {
		for _, c := range e.Changes {
			id := c.Value.Metadata.PhoneNumberID
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			var line models.WhatsAppLine
			if d.gdb.WithContext(ctx).Where("phone_number_id = ? AND via = ?", id, viaMeta).Limit(1).Find(&line).Error != nil || line.ID == "" {
				continue
			}
			d.whatsappHandle(ctx, line, in)
		}
	}
}

func metaWAConfigID() string { return strings.TrimSpace(os.Getenv("META_WA_CONFIG_ID")) }

func (d *Daemon) metaWhatsAppConfig(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	if !metaDirectFor(userID) || metaWAConfigID() == "" {
		writeJSON(w, http.StatusOK, map[string]any{"available": false})
		return
	}
	version := "v21.0"
	if parts := strings.Split(whatsappAPIBase(), "/"); len(parts) > 0 && strings.HasPrefix(parts[len(parts)-1], "v") {
		version = parts[len(parts)-1]
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "app_id": metaAppID(), "config_id": metaWAConfigID(), "version": version})
}

func (d *Daemon) metaWhatsAppFinish(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	if !metaDirectFor(userID) || metaWAConfigID() == "" {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "connecting WhatsApp directly is not open yet: use the one-click connection")
		return
	}
	var req struct {
		Code          string `json:"code"`
		WabaID        string `json:"waba_id"`
		PhoneNumberID string `json:"phone_number_id"`
		AppID         string `json:"app_id"`
		Coexistence   bool   `json:"coexistence"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Code, req.WabaID, req.PhoneNumberID = strings.TrimSpace(req.Code), strings.TrimSpace(req.WabaID), strings.TrimSpace(req.PhoneNumberID)
	if d.refuseChannelConnect(w, r, userID, "whatsapp") {
		return
	}
	if req.Code == "" || req.WabaID == "" || (req.PhoneNumberID == "" && !req.Coexistence) {
		writeError(w, http.StatusBadRequest, "missing", "code, waba_id and phone_number_id are all required")
		return
	}
	ctx := r.Context()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := metaGraphGet(ctx, "/oauth/access_token", url.Values{"client_id": {metaAppID()}, "client_secret": {metaAppSecret()}, "code": {req.Code}}, &tok); err != nil || tok.AccessToken == "" {
		writeError(w, http.StatusBadGateway, "meta_refused", fmt.Sprint(err))
		return
	}
	if req.PhoneNumberID == "" {
		var nums struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := waGraph(ctx, http.MethodGet, "/"+url.PathEscape(req.WabaID)+"/phone_numbers?fields=id", tok.AccessToken, nil, &nums); err != nil || len(nums.Data) == 0 {
			writeError(w, http.StatusBadGateway, "meta_refused", "no WhatsApp number came back from Meta")
			return
		}
		req.PhoneNumberID = nums.Data[0].ID
	}
	var phone struct {
		Display  string `json:"display_phone_number"`
		Verified string `json:"verified_name"`
	}
	if err := waGraph(ctx, http.MethodGet, "/"+url.PathEscape(req.PhoneNumberID)+"?fields=display_phone_number,verified_name", tok.AccessToken, nil, &phone); err != nil {
		writeError(w, http.StatusBadGateway, "meta_refused", err.Error())
		return
	}
	if err := waGraph(ctx, http.MethodPost, "/"+url.PathEscape(req.WabaID)+"/subscribed_apps", tok.AccessToken, nil, nil); err != nil {
		writeError(w, http.StatusBadGateway, "meta_refused", err.Error())
		return
	}
	var regErr error
	if !req.Coexistence {
		pin, err := newLocalCode()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed", err.Error())
			return
		}
		regErr = waGraph(ctx, http.MethodPost, "/"+url.PathEscape(req.PhoneNumberID)+"/register", tok.AccessToken, map[string]any{"messaging_product": "whatsapp", "pin": pin}, nil)
		if regErr != nil {
			d.metaLog("meta: whatsapp number not registered (it may already be)", "phone", req.PhoneNumberID, "err", regErr.Error())
		}
	}
	var state struct {
		Platform string `json:"platform_type"`
		Status   string `json:"status"`
	}
	notReady := ""
	if err := waGraph(ctx, http.MethodGet, "/"+url.PathEscape(req.PhoneNumberID)+"?fields=platform_type,status", tok.AccessToken, nil, &state); !req.Coexistence && err == nil && !strings.EqualFold(state.Platform, "CLOUD_API") {
		notReady = firstNonEmpty(state.Status, state.Platform)
		if regErr != nil {
			notReady += " · " + regErr.Error()
		}
	}
	var line models.WhatsAppLine
	d.gdb.WithContext(ctx).Where("user_id = ? AND phone_number_id = ?", userID, req.PhoneNumberID).Limit(1).Find(&line)
	if line.ID == "" {
		line = models.WhatsAppLine{ID: uuid.NewString(), UserID: userID, PhoneNumberID: req.PhoneNumberID, VerifyToken: uuid.NewString(), CreatedAt: time.Now().UTC()}
	}
	line.AppID = firstNonEmpty(strings.TrimSpace(req.AppID), line.AppID, defaultChannelApp)
	line.Number, line.Name = phone.Display, phone.Verified
	line.Via, line.ExternalID, line.Enabled = viaMeta, req.WabaID, true
	line.Problem, line.ProblemDetail, line.ProblemAt = "", "", nil
	if notReady != "" {
		now := time.Now().UTC()
		line.Problem, line.ProblemDetail, line.ProblemAt = "not_registered", cut(notReady, 500), &now
	}
	if err := d.gdb.WithContext(ctx).Save(&line).Error; err != nil {
		writeError(w, http.StatusInternalServerError, "failed", err.Error())
		return
	}
	st := d.ensureSecretStore()
	st.set(userID, waSecretApp, waTokenKeyPrefix+line.ID, tok.AccessToken)
	st.set(userID, waSecretApp, waSecretKeyPrefx+line.ID, metaAppSecret())
	writeJSON(w, http.StatusOK, map[string]any{"line": d.whatsAppLineView(&line)})
}

func metaGranted(ctx context.Context, userToken string) map[string]bool {
	var perms struct {
		Data []struct {
			Permission string `json:"permission"`
			Status     string `json:"status"`
		} `json:"data"`
	}
	if err := metaGraphGet(ctx, "/me/permissions", url.Values{"access_token": {userToken}}, &perms); err != nil || len(perms.Data) == 0 {
		return nil
	}
	out := map[string]bool{}
	for _, p := range perms.Data {
		out[p.Permission] = p.Status == "granted"
	}
	return out
}

// metaLog notes in the server log why a Meta connection step failed.
func (d *Daemon) metaLog(msg string, kv ...any) {
	if d.logger != nil {
		d.logger.Warn(msg, kv...)
	}
}
