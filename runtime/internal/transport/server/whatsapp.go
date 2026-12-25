package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	persistdb "github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const (
	waSecretApp      = "__whatsapp__"
	waTokenKeyPrefix = "access_token:"
	waSecretKeyPrefx = "app_secret:"
	waMaxBody        = 1 << 20
	waMaxText        = 4000
	waReplyWindow    = 24 * time.Hour
)

func whatsappAPIBase() string {
	if b := strings.TrimRight(strings.TrimSpace(os.Getenv("WHATSAPP_API_BASE")), "/"); b != "" {
		return b
	}
	return "https://graph.facebook.com/v21.0"
}

func (d *Daemon) waSecrets(line *models.WhatsAppLine) (token, appSecret string) {
	st := d.ensureSecretStore()
	token, _ = st.get(line.UserID, waSecretApp, waTokenKeyPrefix+line.ID)
	appSecret, _ = st.get(line.UserID, waSecretApp, waSecretKeyPrefx+line.ID)
	return token, appSecret
}

func waGraph(ctx context.Context, method, path, token string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, whatsappAPIBase()+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach WhatsApp: %w", err)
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
		if e.Error.Message == "" {
			e.Error.Message = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return errors.New("WhatsApp refused: " + e.Error.Message)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// POST /api/whatsapp/lines
func (d *Daemon) createWhatsAppLine(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	if userID == "" || userID == "anonymous" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in required")
		return
	}
	var req struct {
		AppID         string `json:"app_id"`
		Identity      string `json:"identity"`
		PhoneNumberID string `json:"phone_number_id"`
		AccessToken   string `json:"access_token"`
		AppSecret     string `json:"app_secret"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.PhoneNumberID = strings.TrimSpace(req.PhoneNumberID)
	req.AccessToken = strings.TrimSpace(req.AccessToken)
	req.AppSecret = strings.TrimSpace(req.AppSecret)
	if req.PhoneNumberID == "" || req.AccessToken == "" || req.AppSecret == "" {
		writeError(w, http.StatusBadRequest, "missing", "phone_number_id, access_token and app_secret are all required")
		return
	}
	if d.refuseChannelConnect(w, r, userID, "whatsapp") {
		return
	}
	appID := strings.TrimSpace(req.AppID)
	handle := strings.TrimPrefix(strings.TrimSpace(req.Identity), "@")
	if handle != "" {
		h, app, ok := d.resolveAgentHandle(r.Context(), userID, handle)
		if !ok {
			writeError(w, http.StatusBadRequest, "unknown_agent", "no agent @"+handle)
			return
		}
		handle, appID = h, app
	}
	if appID == "" {
		appID = "tide-support"
	}
	var info struct {
		Display string `json:"display_phone_number"`
		Name    string `json:"verified_name"`
	}
	if err := waGraph(r.Context(), http.MethodGet, "/"+url.PathEscape(req.PhoneNumberID)+"?fields=display_phone_number,verified_name", req.AccessToken, nil, &info); err != nil {
		writeError(w, http.StatusBadRequest, "whatsapp_refused", err.Error())
		return
	}
	verify, err := randomSecret()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed", err.Error())
		return
	}
	var line models.WhatsAppLine
	if d.gdb.WithContext(r.Context()).Where("user_id = ? AND phone_number_id = ?", userID, req.PhoneNumberID).Limit(1).Find(&line).Error == nil && line.ID != "" {
		line.AppID, line.Identity, line.Number, line.Name, line.Enabled = appID, handle, info.Display, info.Name, true
		d.gdb.WithContext(r.Context()).Save(&line)
	} else {
		line = models.WhatsAppLine{ID: uuid.NewString(), UserID: userID, AppID: appID, Identity: handle, PhoneNumberID: req.PhoneNumberID,
			Number: info.Display, Name: info.Name, VerifyToken: verify, Enabled: true, CreatedAt: time.Now().UTC()}
		if err := d.gdb.WithContext(r.Context()).Create(&line).Error; err != nil {
			writeError(w, http.StatusInternalServerError, "failed", err.Error())
			return
		}
	}
	st := d.ensureSecretStore()
	st.set(userID, waSecretApp, waTokenKeyPrefix+line.ID, req.AccessToken)
	st.set(userID, waSecretApp, waSecretKeyPrefx+line.ID, req.AppSecret)
	writeJSON(w, http.StatusCreated, d.whatsAppLineView(&line))
}

func (d *Daemon) whatsAppLineView(l *models.WhatsAppLine) map[string]any {
	base := d.publicAPIBase()
	return map[string]any{
		"id": l.ID, "app_id": l.AppID, "identity": l.Identity, "phone_number_id": l.PhoneNumberID, "number": l.Number, "name": l.Name,
		"enabled": l.Enabled, "via": l.Via, "problem": l.Problem, "problem_detail": l.ProblemDetail, "problem_at": l.ProblemAt, "webhook_url": base + "/api/public/whatsapp/" + l.ID, "verify_token": l.VerifyToken,
	}
}

// GET /api/whatsapp/lines
func (d *Daemon) listWhatsAppLines(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	var lines []models.WhatsAppLine
	withoutApp(d.gdb.WithContext(r.Context()), r).Where("user_id = ? AND problem <> ?", userID, waProblemDisconnected).Order("created_at").Find(&lines)
	out := make([]map[string]any, 0, len(lines))
	for i := range lines {
		out = append(out, d.whatsAppLineView(&lines[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": out, "connect_direct": metaDirectFor(userIDOf(r.Context()))})
}

// PATCH /api/whatsapp/lines/{line_id} {enabled}
func (d *Daemon) toggleWhatsAppLine(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var line models.WhatsAppLine
	if d.gdb.WithContext(r.Context()).First(&line, "id = ? AND user_id = ?", chi.URLParam(r, "line_id"), userID).Error != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such WhatsApp line")
		return
	}
	d.gdb.WithContext(r.Context()).Model(&line).Update("enabled", req.Enabled)
	line.Enabled = req.Enabled
	writeJSON(w, http.StatusOK, d.whatsAppLineView(&line))
}

// GET /api/public/whatsapp/{line_id} — Meta's webhook verification.
func (d *Daemon) whatsappVerify(w http.ResponseWriter, r *http.Request) {
	var line models.WhatsAppLine
	q := r.URL.Query()
	if d.gdb.WithContext(r.Context()).First(&line, "id = ?", chi.URLParam(r, "line_id")).Error != nil ||
		q.Get("hub.mode") != "subscribe" || !hmac.Equal([]byte(q.Get("hub.verify_token")), []byte(line.VerifyToken)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, q.Get("hub.challenge"))
}

type waInbound struct {
	Entry []struct {
		Changes []struct {
			Value struct {
				Metadata struct {
					PhoneNumberID string `json:"phone_number_id"`
				} `json:"metadata"`
				Contacts []struct {
					WaID    string `json:"wa_id"`
					Profile struct {
						Name string `json:"name"`
					} `json:"profile"`
				} `json:"contacts"`
				Messages []struct {
					ID          string                `json:"id"`
					From        string                `json:"from"`
					Type        string                `json:"type"`
					Text        struct{ Body string } `json:"text"`
					Button      struct{ Text string } `json:"button"`
					Interactive struct {
						ButtonReply struct{ Title string } `json:"button_reply"`
						ListReply   struct{ Title string } `json:"list_reply"`
					} `json:"interactive"`
					Image struct {
						ID      string `json:"id"`
						Caption string `json:"caption"`
					} `json:"image"`
					Audio struct {
						ID string `json:"id"`
					} `json:"audio"`
					Video struct {
						ID       string `json:"id"`
						Caption  string `json:"caption"`
						MimeType string `json:"mime_type"`
					} `json:"video"`
					Sticker struct {
						ID       string `json:"id"`
						MimeType string `json:"mime_type"`
					} `json:"sticker"`
					Document struct {
						ID       string `json:"id"`
						Caption  string `json:"caption"`
						Filename string `json:"filename"`
						MimeType string `json:"mime_type"`
					} `json:"document"`
					Contacts []struct {
						Name struct {
							FormattedName string `json:"formatted_name"`
						} `json:"name"`
						Phones []struct {
							Phone string `json:"phone"`
						} `json:"phones"`
					} `json:"contacts"`
					Location struct {
						Latitude  float64 `json:"latitude"`
						Longitude float64 `json:"longitude"`
						Name      string  `json:"name"`
						Address   string  `json:"address"`
					} `json:"location"`
					Context struct {
						ID string `json:"id"`
					} `json:"context"`
					Reaction struct {
						MessageID string `json:"message_id"`
						Emoji     string `json:"emoji"`
					} `json:"reaction"`
				} `json:"messages"`
			} `json:"value"`
		} `json:"changes"`
	} `json:"entry"`
}

// POST /api/public/whatsapp/{line_id} — messages from Meta.
func (d *Daemon) whatsappInbound(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, waMaxBody))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var line models.WhatsAppLine
	if d.gdb.WithContext(r.Context()).First(&line, "id = ?", chi.URLParam(r, "line_id")).Error != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	_, appSecret := d.waSecrets(&line)
	mac := hmac.New(sha256.New, []byte(appSecret))
	mac.Write(raw)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if appSecret == "" || !hmac.Equal([]byte(want), []byte(r.Header.Get("X-Hub-Signature-256"))) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusOK)
	if !line.Enabled {
		return
	}
	var in waInbound
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	d.whatsappHandle(r.Context(), line, in)
}

func (d *Daemon) whatsappHandle(ctx context.Context, line models.WhatsAppLine, in waInbound) {
	d.whatsappHandleIn(ctx, line, in, false)
}

// whatsappHandleIn takes each customer message of a webhook; replay is a message kept in the inbox before a
// restart, already marked seen, handled again.
func (d *Daemon) whatsappHandleIn(ctx context.Context, line models.WhatsAppLine, in waInbound, replay bool) {
	for _, e := range in.Entry {
		for _, c := range e.Changes {
			if c.Value.Metadata.PhoneNumberID != "" && c.Value.Metadata.PhoneNumberID != line.PhoneNumberID {
				continue
			}
			names := map[string]string{}
			for _, ct := range c.Value.Contacts {
				names[ct.WaID] = customerWords(ct.Profile.Name)
			}
			for _, m := range c.Value.Messages {
				if m.Type == "reaction" && chanReactionsOn() && m.ID != "" && m.From != "" {
					if d.gdb.WithContext(ctx).Create(&models.WhatsAppSeen{MessageID: m.ID, CreatedAt: time.Now().UTC()}).Error == nil {
						safego.Go("server.waReaction", func() {
							d.waReaction(line, m.From, names[m.From], chanKey("wa", m.Reaction.MessageID), m.Reaction.Emoji)
						})
					}
					continue
				}
				text := waMessageText(m.Type, customerWords(m.Text.Body), customerWords(m.Button.Text), customerWords(m.Interactive.ButtonReply.Title), customerWords(m.Interactive.ListReply.Title),
					customerWords(m.Image.Caption), customerWords(m.Document.Caption), customerWords(m.Document.Filename), customerWords(m.Location.Name), customerWords(m.Location.Address), m.Location.Latitude, m.Location.Longitude)
				if m.ID == "" || m.From == "" || text == "" {
					continue
				}
				if !replay {
					if d.gdb.WithContext(ctx).Create(&models.WhatsAppSeen{MessageID: m.ID, CreatedAt: time.Now().UTC()}).Error != nil {
						continue
					}
					d.waInboxKeepMeta(ctx, line, m, names[m.From])
				}
				if !line.Enabled {
					d.waInboxDone(chanKey("wa", m.ID))
					continue
				}
				in := chanIn{ID: chanKey("wa", m.ID), Quoted: chanKey("wa", m.Context.ID)}
				if m.Type == "audio" {
					go func(from, name, mediaID string) {
						defer safego.Recover("server.whatsappHandleIn")
						ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
						defer cancel()
						token, _ := d.waSecrets(&line)
						text, voice := d.whatsappVoice(ctx, line.UserID, line.AppID, token, mediaID)
						d.whatsappDeliver(line, from, name, in, text, voice...)
					}(m.From, names[m.From], m.Audio.ID)
					continue
				}
				if m.Type == "contacts" && chanDocumentsOn() && len(m.Contacts) > 0 {
					var notes []string
					for _, ct := range m.Contacts {
						var phones []string
						for _, p := range ct.Phones {
							phones = append(phones, p.Phone)
						}
						notes = append(notes, contactNote(ct.Name.FormattedName, phones))
					}
					text = strings.Join(notes, " ")
				}
				if m.Type == "document" && chanDocumentsOn() && m.Document.ID != "" {
					go func(from, name, mediaID, file, mime, caption, fallback string) {
						defer safego.Recover("server.whatsappHandleIn")
						ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
						defer cancel()
						token, _ := d.waSecrets(&line)
						var kept []sessionstore.BlobRef
						if data, err := whatsappMedia(ctx, token, mediaID); err == nil {
							if note := documentNote(file, mime, data); note != "" {
								fallback = strings.TrimSpace(note + " " + customerWords(caption))
							}
							if ref := d.keepCustomerFile(ctx, data, mime, file); ref != nil {
								kept = append(kept, *ref)
							}
						}
						d.whatsappDeliver(line, from, name, in, fallback, kept...)
					}(m.From, names[m.From], m.Document.ID, m.Document.Filename, m.Document.MimeType, m.Document.Caption, text)
					continue
				}
				if (m.Type == "video" && m.Video.ID != "") || (m.Type == "sticker" && m.Sticker.ID != "") {
					mediaID, mime, said := m.Video.ID, m.Video.MimeType, strings.TrimSpace(text+" "+customerWords(m.Video.Caption))
					if m.Type == "sticker" {
						mediaID, mime, said = m.Sticker.ID, firstNonEmpty(m.Sticker.MimeType, "image/webp"), text
					}
					go func(from, name, mediaID, mime, said string) {
						defer safego.Recover("server.whatsappHandleIn")
						ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
						defer cancel()
						token, _ := d.waSecrets(&line)
						var kept []sessionstore.BlobRef
						if data, err := whatsappMedia(ctx, token, mediaID); err == nil {
							if ref := d.keepCustomerFile(ctx, data, mime, ""); ref != nil {
								kept = append(kept, *ref)
							}
						}
						d.whatsappDeliver(line, from, name, in, said, kept...)
					}(m.From, names[m.From], mediaID, mime, said)
					continue
				}
				if m.Type == "image" && m.Image.ID != "" {
					go func(from, name, mediaID, caption, fallback string) {
						defer safego.Recover("server.whatsappHandleIn")
						ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
						defer cancel()
						token, _ := d.waSecrets(&line)
						data, err := whatsappMedia(ctx, token, mediaID)
						if err == nil {
							if img := d.keepCustomerImage(ctx, data); img != nil {
								d.whatsappDeliver(line, from, name, in, photoText(customerWords(caption)), *img)
								return
							}
						}
						d.whatsappDeliver(line, from, name, in, fallback)
					}(m.From, names[m.From], m.Image.ID, m.Image.Caption, text)
					continue
				}
				safego.Go("server.whatsappDeliver", func() { d.whatsappDeliver(line, m.From, names[m.From], in, text) })
			}
		}
	}
}

func waMessageText(kind, text, button, buttonReply, listReply, imageCaption, docCaption, docName, place, address string, lat, lon float64) string {
	switch kind {
	case "text":
		return strings.TrimSpace(text)
	case "button":
		return strings.TrimSpace(button)
	case "interactive":
		return strings.TrimSpace(buttonReply + listReply)
	case "image":
		return strings.TrimSpace("[the customer sent a photo] " + imageCaption)
	case "document":
		return strings.TrimSpace("[the customer sent a document " + docName + "] " + docCaption)
	case "audio":
		return "[the customer sent a voice message you cannot listen to: ask them kindly to write it]"
	case "location":
		return strings.TrimSpace(fmt.Sprintf("[the customer shared a location: %s %s (%.5f, %.5f)]", place, address, lat, lon))
	case "reaction", "system", "ephemeral", "":
		return ""
	case "video":
		return attachmentNote("video", map[string]any{})
	case "sticker":
		return attachmentNote("sticker", map[string]any{})
	case "contacts":
		return attachmentNote("contact", map[string]any{})
	}
	return attachmentNote("unknown", map[string]any{})
}

func (d *Daemon) whatsappDeliver(line models.WhatsAppLine, customer, name string, in chanIn, text string, images ...sessionstore.BlobRef) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if d.ignoresInbound(ctx, customer) {
		if d.logger != nil {
			d.logger.Info("whatsapp: an inbound message a vertical keeps the agent out of", "line", line.ID)
		}
		return
	}
	entered := false
	if in.ID != "" {
		key := line.ID + "|" + customer + "|" + in.ID
		if !inboundSeen.claim(key, time.Now()) {
			if d.logger != nil {
				d.logger.Info("whatsapp: the same message came twice, kept once", "line", line.ID)
			}
			return
		}
		defer func() {
			if !entered {
				inboundSeen.release(key)
			}
		}()
	}
	var th models.WhatsAppThread
	found := d.gdb.WithContext(ctx).Where("line_id = ? AND customer = ?", line.ID, customer).Order("created_at desc").Limit(1).Find(&th).Error == nil && th.ID != ""
	legacy := ""
	if found {
		legacy = th.SessionID
	}
	contact := "+" + strings.TrimPrefix(customer, "+")
	sid, err := d.customerSession(ctx, line.UserID, line.AppID, line.Identity, phoneCustomerKey(contact), name, contact, "whatsapp", legacy)
	if err != nil {
		return
	}
	if !found {
		// The customer's conversation may already have a history (another channel, another line): only what is
		// answered from now on goes out here, never the old replies.
		th = models.WhatsAppThread{ID: uuid.NewString(), LineID: line.ID, UserID: line.UserID, Customer: customer, Name: name, SessionID: sid, SentUpTo: d.sessionLength(sid), CreatedAt: time.Now().UTC()}
		if err := d.gdb.WithContext(ctx).Create(&th).Error; err != nil {
			return
		}
	} else if th.SessionID != sid {
		d.gdb.WithContext(ctx).Model(&th).Updates(map[string]any{"session_id": sid, "sent_up_to": d.sessionLength(sid)})
		th.SessionID = sid
	}
	d.gdb.WithContext(ctx).Model(&th).Updates(map[string]any{"last_inbound": time.Now().UTC(), "name": firstNonEmpty(name, th.Name)})
	d.customerMessageIn(ctx, line.UserID, customer, text)
	seq, err := d.appendCustomerMessageIn(ctx, th.SessionID, line.AppID, line.UserID, in, text, images)
	if err != nil {
		return
	}
	entered = true
	if d.sessionRunner == nil {
		return
	}
	// In the conversation now: nothing left to replay after a restart.
	d.waInboxDone(in.ID)
	if d.sessionRunner.IsRunning(th.SessionID) {
		lateArrival(th.SessionID)
	}
	if d.deskPaused(ctx, th.SessionID) {
		d.deskHeld(line.UserID, line.AppID, th.SessionID, firstNonEmpty(name, th.Name), text)
	}
	if !d.customerMayWrite(line.UserID, line.AppID, th.SessionID, "whatsapp", customer, firstNonEmpty(name, th.Name, customer)) {
		return
	}
	if !d.admitsCustomerTurn(ctx, line.UserID, line.AppID, th.SessionID, "whatsapp", line.ID) {
		return
	}
	if d.deskRefuses(ctx, line.UserID, line.AppID, th.SessionID, text) {
		return
	}
	if d.sessionRunner.IsRunning(th.SessionID) || d.deskPaused(ctx, th.SessionID) || d.holdsCustomerTurn(ctx, line.UserID, line.AppID, th.SessionID) {
		return
	}
	inID := in.ID
	startTurnSettled(th.SessionID, seq, func(seq uint64) {
		ctx := context.Background()
		if d.sessionRunner.IsRunning(th.SessionID) {
			lateArrival(th.SessionID)
			return
		}
		if d.deskPaused(ctx, th.SessionID) || d.holdsCustomerTurn(ctx, line.UserID, line.AppID, th.SessionID) {
			return
		}
		d.waPresence(line, customer, inID)
		d.runTurnAsyncMsg(th.SessionID, line.AppID, line.UserID, d.wakeJWT(ctx, line.UserID, ""), "", "", "", "", "", seq)
	})
}

func (d *Daemon) whatsappReplyAfterTurn(ctx context.Context, sessionID string) {
	if d.gdb == nil {
		return
	}
	var th models.WhatsAppThread
	if persistdb.Absent(d.gdb, "whatsapp_threads", "session_id", sessionID) || d.gdb.WithContext(ctx).Where("session_id = ?", sessionID).Order("last_inbound desc").Limit(1).Find(&th).Error != nil || th.ID == "" {
		return
	}
	var line models.WhatsAppLine
	if d.gdb.WithContext(ctx).First(&line, "id = ?", th.LineID).Error != nil || !line.Enabled {
		if d.logger != nil {
			d.logger.Warn("whatsapp: reply not sent, the conversation's line is off", "line", th.LineID, "session", sessionID)
		}
		return
	}
	texts, upTo := d.assistantTextsSince(sessionID, th.SentUpTo)
	texts = d.shapeCustomerReplies(ctx, ownerOf(line.UserID), sessionID, texts)
	if len(texts) == 0 || d.deskBlocked(ctx, sessionID) {
		d.gdb.WithContext(ctx).Model(&th).Update("sent_up_to", upTo)
		return
	}
	var pace humanPacer
	for i, bubble := range attachChoices(humanBubbles(texts, d.appAllowsEmoji(ctx, line.AppID))) {
		bubble, target := d.chanReplyTo(sessionID, bubble)
		bubble, opts := splitChoices(bubble)
		if !d.appAllowsChoices(ctx, line.AppID) {
			opts = nil
		}
		if bubble == "" && len(opts) > 0 {
			bubble, opts = numberedChoices("", opts), nil
		}
		if bubble == "" {
			continue
		}
		pace.before(ctx, i, bubble, nil)
		parts := splitRunes(bubble, waMaxText)
		for j, part := range parts {
			quote := ""
			if j == 0 {
				quote = chanQuoteOn("wa", target)
			}
			var id string
			var err error
			if j == len(parts)-1 && len(opts) > 0 {
				id, err = d.waChoicesRef(ctx, line, th.Customer, part, opts, quote, target.Sum)
				part = numberedChoices(part, opts)
			} else {
				id, err = d.waTextRef(ctx, line, th.Customer, part, quote, target.Sum)
			}
			if err == nil {
				d.chanRefAdd(sessionID, chanRef{ID: chanKey("wa", id), Dir: "out", Sum: chanRefSum(part)})
			}
			if err != nil {
				if d.logger != nil {
					d.logger.Warn("whatsapp: reply not sent", "line", line.ID, "err", err.Error())
				}
				d.deskNotice(line.UserID, line.AppID, sessionID, NoticeMessageFailed, map[string]string{"contact": d.contactName(ctx, line.UserID, sessionID)})
				return
			}
		}
	}
	d.gdb.WithContext(ctx).Model(&th).Update("sent_up_to", upTo)
}

func waSendTextRef(ctx context.Context, phoneNumberID, token, to, text, quote string) (string, error) {
	body := map[string]any{"messaging_product": "whatsapp", "recipient_type": "individual", "to": strings.TrimPrefix(to, "+"), "type": "text",
		"text": map[string]any{"preview_url": true, "body": text}}
	if quote != "" {
		body["context"] = map[string]any{"message_id": quote}
	}
	var id sentID
	err := sentOK(waGraph(ctx, http.MethodPost, "/"+url.PathEscape(phoneNumberID)+"/messages", token, body, &id))
	return string(id), err
}

func (d *Daemon) assistantTextsSince(sid string, from int) ([]string, int) {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return nil, from
	}
	st.RLock()
	defer st.RUnlock()
	var texts []string
	for i := from; i < len(st.Messages); i++ {
		if t, ok := customerText(st.Messages, i); ok {
			texts = append(texts, t)
		}
	}
	return texts, len(st.Messages)
}

func customerText(msgs []sessionstore.Message, i int) (string, bool) {
	m := msgs[i]
	if m.Role != "assistant" {
		return "", false
	}
	t := withoutReasoning(m.Content)
	if t == "" || isNoReply(t) {
		return "", false
	}
	// A message that came while the agent was answering starts a second turn, which sometimes says word for
	// word what it just said (03/11: « Amilia, je suis là… » sent twice, 11 s apart). The same words twice in a
	// row never go out.
	for j := i - 1; j >= 0; j-- {
		if msgs[j].Role != "assistant" {
			continue
		}
		if prev := withoutReasoning(msgs[j].Content); prev != "" && !isNoReply(prev) {
			if strings.TrimSpace(prev) == strings.TrimSpace(t) {
				return "", false
			}
			break
		}
	}
	if len(m.ToolCallIDs) > 0 && !strings.ContainsAny(t, "0123456789") && !strings.Contains(t, "http") {
		for _, later := range msgs[i+1:] {
			if later.Role == "user" {
				break
			}
			// A real answer follows: the words said before the tools are only its preamble. The agent decided to
			// stay silent (NO_REPLY): what it said before checking was never meant for the customer either (42 times
			// in 14 days a customer got « Je regarde ton profil client pour te relancer » alone).
			if later.Role == "assistant" && withoutReasoning(later.Content) != "" {
				return "", false
			}
		}
	}
	return t, true
}

var reasoningCloseRe = regexp.MustCompile(`(?i)</(think|thinking|reasoning)>`)

func withoutReasoning(text string) string {
	out := inlineReasoningRe.ReplaceAllString(text, "")
	if loc := reasoningCloseRe.FindAllStringIndex(out, -1); len(loc) > 0 {
		out = out[loc[len(loc)-1][1]:]
	}
	return stripInlineReasoning(out)
}

func splitRunes(s string, n int) []string {
	if utf8.RuneCountInString(s) <= n {
		return []string{s}
	}
	var out []string
	r := []rune(s)
	for len(r) > n {
		cut := n
		for i := n; i > n/2; i-- {
			if r[i] == '\n' || r[i] == ' ' {
				cut = i
				break
			}
		}
		out = append(out, strings.TrimSpace(string(r[:cut])))
		r = r[cut:]
	}
	if t := strings.TrimSpace(string(r)); t != "" {
		out = append(out, t)
	}
	return out
}

func (b whatsappSender) Send(ctx context.Context, userID, sessionID, to, text string) (map[string]any, error) {
	d := b.d
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("the message is empty")
	}
	number := strings.TrimPrefix(normalizePhoneNumber(to), "+")
	if err := d.customerOnlyTo(ctx, userID, sessionID, number); err != nil {
		return nil, err
	}
	var lines []models.WhatsAppLine
	d.gdb.WithContext(ctx).Where("user_id = ? AND enabled = ?", userID, true).Order("created_at").Find(&lines)
	if len(lines) == 0 {
		return nil, errors.New("no WhatsApp number is connected to this account: connect one with POST /api/whatsapp/lines")
	}
	var th models.WhatsAppThread
	d.gdb.WithContext(ctx).Where("user_id = ? AND customer = ?", userID, number).Order("last_inbound desc").Limit(1).Find(&th)
	if th.ID == "" || time.Since(th.LastInbound) > waReplyWindow {
		return nil, errors.New("WhatsApp only lets a company write first within 24 hours of the customer's last message; call or text them instead")
	}
	line := lines[0]
	for i := range lines {
		if lines[i].ID == th.LineID {
			line = lines[i]
		}
	}
	if !publicFormLimiter.allow("wa:"+userID, 60, time.Hour) {
		return nil, errors.New("too many WhatsApp messages this hour; wait a little")
	}
	for _, part := range splitRunes(text, waMaxText) {
		if err := d.waText(ctx, line, number, part); err != nil {
			return nil, err
		}
	}
	return map[string]any{"sent": true, "to": "+" + number, "from": line.Number}, nil
}

type whatsappSender struct{ d *Daemon }
