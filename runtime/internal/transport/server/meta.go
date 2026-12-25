package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	persistdb "github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const (
	metaSecretApp     = "__meta__"
	metaTokenPrefix   = "page_token:"
	metaSecretPrefix  = "app_secret:"
	metaMaxText       = 1900
	metaNoReply       = "NO_REPLY"
	metaPublicAnswer  = "Je vous ai répondu en message privé 👋"
	platformMessenger = "messenger"
	platformInstagram = "instagram"
	platformTikTok    = "tiktok"
	tiktokPagePrefix  = "tiktok:"
)

func metaPagePlatform(p *models.MetaPage) string {
	switch {
	case strings.HasPrefix(p.PageID, tiktokPagePrefix):
		return platformTikTok
	case p.InstagramID != "" && p.InstagramID == p.PageID:
		return platformInstagram
	}
	return platformMessenger
}

func (d *Daemon) metaSecrets(p *models.MetaPage) (token, appSecret string) {
	st := d.ensureSecretStore()
	token, _ = st.get(p.UserID, metaSecretApp, metaTokenPrefix+p.ID)
	appSecret, _ = st.get(p.UserID, metaSecretApp, metaSecretPrefix+p.ID)
	return token, appSecret
}

func metaCustomerKey(platform, id string) string {
	switch platform {
	case platformInstagram:
		return "ig:" + id
	case platformTikTok:
		return "tt:" + id
	}
	return "fb:" + id
}

func (d *Daemon) metaPageView(p *models.MetaPage) map[string]any {
	return map[string]any{"id": p.ID, "app_id": p.AppID, "identity": p.Identity, "page_id": p.PageID, "page_name": p.PageName,
		"instagram_id": p.InstagramID, "instagram_username": p.InstagramTag, "comments": p.Comments, "enabled": p.Enabled, "via": p.Via, "platform": metaPagePlatform(p),
		"webhook_url": d.publicAPIBase() + "/api/public/meta/" + p.ID, "verify_token": p.VerifyToken}
}

// POST /api/meta/pages {app_id, page_id, page_access_token, app_secret, comments}
func (d *Daemon) createMetaPage(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	if userID == "" || userID == "anonymous" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in required")
		return
	}
	var req struct {
		AppID     string `json:"app_id"`
		Identity  string `json:"identity"`
		PageID    string `json:"page_id"`
		Token     string `json:"page_access_token"`
		AppSecret string `json:"app_secret"`
		Comments  *bool  `json:"comments"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.PageID, req.Token, req.AppSecret = strings.TrimSpace(req.PageID), strings.TrimSpace(req.Token), strings.TrimSpace(req.AppSecret)
	if req.PageID == "" || req.Token == "" || req.AppSecret == "" {
		writeError(w, http.StatusBadRequest, "missing", "page_id, page_access_token and app_secret are all required")
		return
	}
	if d.refuseChannelConnect(w, r, userID, "facebook") {
		return
	}
	appID := firstNonEmpty(strings.TrimSpace(req.AppID), defaultChannelApp)
	var info struct {
		Name string `json:"name"`
		IG   struct {
			ID       string `json:"id"`
			Username string `json:"username"`
		} `json:"instagram_business_account"`
	}
	if err := waGraph(r.Context(), http.MethodGet, "/"+url.PathEscape(req.PageID)+"?fields=name,instagram_business_account{id,username}", req.Token, nil, &info); err != nil {
		writeError(w, http.StatusBadRequest, "meta_refused", strings.Replace(err.Error(), "WhatsApp", "Facebook", 1))
		return
	}
	fields := "messages,messaging_postbacks,feed"
	if err := waGraph(r.Context(), http.MethodPost, "/"+url.PathEscape(req.PageID)+"/subscribed_apps?subscribed_fields="+fields, req.Token, nil, nil); err != nil {
		writeError(w, http.StatusBadRequest, "meta_refused", strings.Replace(err.Error(), "WhatsApp", "Facebook", 1))
		return
	}
	verify, err := randomSecret()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed", err.Error())
		return
	}
	comments := req.Comments == nil || *req.Comments
	var page models.MetaPage
	if d.gdb.WithContext(r.Context()).Where("user_id = ? AND page_id = ?", userID, req.PageID).Limit(1).Find(&page).Error == nil && page.ID != "" {
		page.AppID, page.Identity, page.PageName, page.InstagramID, page.InstagramTag, page.Comments, page.Enabled =
			appID, strings.TrimPrefix(strings.TrimSpace(req.Identity), "@"), info.Name, info.IG.ID, info.IG.Username, comments, true
		d.gdb.WithContext(r.Context()).Save(&page)
	} else {
		page = models.MetaPage{ID: uuid.NewString(), UserID: userID, AppID: appID, Identity: strings.TrimPrefix(strings.TrimSpace(req.Identity), "@"),
			PageID: req.PageID, PageName: info.Name, InstagramID: info.IG.ID, InstagramTag: info.IG.Username, VerifyToken: verify,
			Comments: comments, Enabled: true, CreatedAt: time.Now().UTC()}
		if err := d.gdb.WithContext(r.Context()).Create(&page).Error; err != nil {
			writeError(w, http.StatusInternalServerError, "failed", err.Error())
			return
		}
	}
	st := d.ensureSecretStore()
	st.set(userID, metaSecretApp, metaTokenPrefix+page.ID, req.Token)
	st.set(userID, metaSecretApp, metaSecretPrefix+page.ID, req.AppSecret)
	writeJSON(w, http.StatusCreated, d.metaPageView(&page))
}

// GET /api/meta/pages
func (d *Daemon) listMetaPages(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	var pages []models.MetaPage
	if d.gdb.Migrator().HasTable(&models.MetaPage{}) {
		withoutApp(d.gdb.WithContext(r.Context()), r).Where("user_id = ? AND enabled = ?", userID, true).Order("created_at").Find(&pages)
	}
	out := make([]map[string]any, 0, len(pages))
	for i := range pages {
		out = append(out, d.metaPageView(&pages[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": out, "connect_direct": metaDirectFor(userID)})
}

// PATCH /api/meta/pages/{id} {enabled?, comments?}
func (d *Daemon) updateMetaPage(w http.ResponseWriter, r *http.Request) {
	userID := userIDOf(r.Context())
	var page models.MetaPage
	if d.gdb.WithContext(r.Context()).Where("id = ? AND user_id = ?", chi.URLParam(r, "id"), userID).Limit(1).Find(&page).Error != nil || page.ID == "" {
		writeError(w, http.StatusNotFound, "not_found", "no such page")
		return
	}
	var req struct {
		Enabled  *bool `json:"enabled"`
		Comments *bool `json:"comments"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Enabled != nil {
		page.Enabled = *req.Enabled
	}
	if req.Comments != nil {
		page.Comments = *req.Comments
	}
	d.gdb.WithContext(r.Context()).Save(&page)
	writeJSON(w, http.StatusOK, d.metaPageView(&page))
}

// GET /api/public/meta/{page_id}
func (d *Daemon) metaVerify(w http.ResponseWriter, r *http.Request) {
	var page models.MetaPage
	q := r.URL.Query()
	if d.gdb.WithContext(r.Context()).First(&page, "id = ?", chi.URLParam(r, "page_id")).Error != nil ||
		q.Get("hub.mode") != "subscribe" || !hmac.Equal([]byte(q.Get("hub.verify_token")), []byte(page.VerifyToken)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, q.Get("hub.challenge"))
}

type metaEntry struct {
	ID        string `json:"id"`
	Messaging []struct {
		Sender    struct{ ID string } `json:"sender"`
		Recipient struct{ ID string } `json:"recipient"`
		Reaction  *struct {
			Mid    string `json:"mid"`
			Action string `json:"action"`
			Emoji  string `json:"emoji"`
		} `json:"reaction"`
		Message *struct {
			Mid         string           `json:"mid"`
			Text        string           `json:"text"`
			IsEcho      bool             `json:"is_echo"`
			Attachments []map[string]any `json:"attachments"`
			ReplyTo     struct {
				Mid string `json:"mid"`
			} `json:"reply_to"`
		} `json:"message"`
	} `json:"messaging"`
	Changes []struct {
		Field string `json:"field"`
		Value struct {
			Item      string `json:"item"`
			Verb      string `json:"verb"`
			CommentID string `json:"comment_id"`
			PostID    string `json:"post_id"`
			Message   string `json:"message"`
			ID        string `json:"id"`
			Text      string `json:"text"`
			From      struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				Username string `json:"username"`
			} `json:"from"`
			Media struct {
				ID string `json:"id"`
			} `json:"media"`
		} `json:"value"`
	} `json:"changes"`
}

type metaInbound struct {
	Object string      `json:"object"`
	Entry  []metaEntry `json:"entry"`
}

// POST /api/public/meta/{page_id}
func (d *Daemon) metaInbound(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, waMaxBody))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var page models.MetaPage
	if d.gdb.WithContext(r.Context()).First(&page, "id = ?", chi.URLParam(r, "page_id")).Error != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	_, appSecret := d.metaSecrets(&page)
	mac := hmac.New(sha256.New, []byte(appSecret))
	mac.Write(raw)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if appSecret == "" || !hmac.Equal([]byte(want), []byte(r.Header.Get("X-Hub-Signature-256"))) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusOK)
	if !page.Enabled {
		return
	}
	var in metaInbound
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	for _, e := range in.Entry {
		d.metaEntry(r.Context(), page, in.Object, e)
	}
}

func (d *Daemon) metaEntry(ctx context.Context, page models.MetaPage, object string, e metaEntry) {
	platform := platformMessenger
	self := page.PageID
	if object == "instagram" {
		platform, self = platformInstagram, page.InstagramID
	}
	for _, m := range e.Messaging {
		if r := m.Reaction; r != nil && r.Action == "react" && m.Sender.ID != "" && m.Sender.ID != self && chanReactionsOn() {
			safego.Go("server.metaReaction", func() { d.metaReaction(page, platform, m.Sender.ID, "", chanKey("fb", r.Mid), r.Emoji) })
			continue
		}
		if m.Message == nil || m.Message.IsEcho || m.Sender.ID == "" || m.Sender.ID == self {
			continue
		}
		if d.gdb.WithContext(ctx).Create(&models.WhatsAppSeen{MessageID: "meta:" + m.Message.Mid, CreatedAt: time.Now().UTC()}).Error != nil {
			continue
		}
		text := customerWords(strings.TrimSpace(m.Message.Text))
		var imageURL, audioURL string
		var notes []string
		var docs []map[string]any
		for _, a := range m.Message.Attachments {
			kind, link := attachmentKind(a), attachmentString(a, "url")
			switch {
			case kind == "image" && link != "":
				imageURL = firstNonEmpty(imageURL, link)
			case kind == "audio" && link != "":
				audioURL = firstNonEmpty(audioURL, link)
			case kind == "fallback" || kind == "template":
			case kind == "document" && link != "" && chanDocumentsOn():
				docs = append(docs, a)
			default:
				notes = append(notes, attachmentNote(kind, a))
			}
		}
		if len(notes) > 0 {
			text = strings.TrimSpace(strings.Join(notes, " ") + " " + text)
		}
		if len(docs) > 0 {
			go func(page models.MetaPage, platform, sender, mid, quoted, text string, docs []map[string]any) {
				defer safego.Recover("server.metaEntry")
				ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				defer cancel()
				var read []string
				var kept []sessionstore.BlobRef
				for _, a := range docs {
					note := ""
					if data, err := fetchLimited(ctx, attachmentString(a, "url"), ""); err == nil {
						file := attachmentString(a, "name", "filename")
						note = documentNote(file, "", data)
						if ref := d.keepCustomerFile(ctx, data, "", file); ref != nil {
							kept = append(kept, *ref)
						}
					}
					read = append(read, firstNonEmpty(note, attachmentNote("document", a)))
				}
				d.metaMessageNamed(page, platform, sender, "", chanIn{ID: chanKey("fb", mid), Quoted: chanKey("fb", quoted)}, strings.TrimSpace(strings.Join(read, " ")+" "+text), imageURL, audioURL, kept...)
			}(page, platform, m.Sender.ID, m.Message.Mid, m.Message.ReplyTo.Mid, text, docs)
			continue
		}
		msgText, msgImage, msgAudio := text, imageURL, audioURL
		safego.Go("server.metaMessageNamed", func() {
			d.metaMessageNamed(page, platform, m.Sender.ID, "", chanIn{ID: chanKey("fb", m.Message.Mid), Quoted: chanKey("fb", m.Message.ReplyTo.Mid)}, msgText, msgImage, msgAudio)
		})
	}
	if !page.Comments {
		return
	}
	for _, c := range e.Changes {
		commentID, text, fromID, fromName := "", "", "", ""
		switch {
		case platform == platformMessenger && c.Field == "feed" && c.Value.Item == "comment" && c.Value.Verb == "add":
			commentID, text, fromID, fromName = c.Value.CommentID, c.Value.Message, c.Value.From.ID, c.Value.From.Name
		case platform == platformInstagram && (c.Field == "comments" || c.Field == "live_comments"):
			commentID, text, fromID, fromName = c.Value.ID, c.Value.Text, c.Value.From.ID, firstNonEmpty(c.Value.From.Username, c.Value.From.Name)
		default:
			continue
		}
		text = customerWords(text)
		if commentID == "" || fromID == "" || fromID == self || strings.TrimSpace(text) == "" {
			continue
		}
		if d.gdb.WithContext(ctx).Create(&models.WhatsAppSeen{MessageID: "metac:" + commentID, CreatedAt: time.Now().UTC()}).Error != nil {
			continue
		}
		safego.Go("server.metaComment", func() { d.metaComment(page, platform, fromID, customerWords(fromName), commentID, text) })
	}
}

func (d *Daemon) metaThread(ctx context.Context, page models.MetaPage, platform, customer, name string) (models.MetaThread, bool) {
	var th models.MetaThread
	found := d.gdb.WithContext(ctx).Where("page_id = ? AND platform = ? AND customer = ?", page.ID, platform, customer).Limit(1).Find(&th).Error == nil && th.ID != ""
	legacy := ""
	if found {
		legacy = th.SessionID
	}
	sid, err := d.customerSession(ctx, page.UserID, page.AppID, page.Identity, metaCustomerKey(platform, customer), name, "", platform, legacy)
	if err != nil {
		return th, false
	}
	if !found {
		// Only what is answered from now on goes out here, never the conversation's old replies.
		th = models.MetaThread{ID: uuid.NewString(), PageID: page.ID, UserID: page.UserID, Platform: platform, Customer: customer, Name: name, SessionID: sid, SentUpTo: d.sessionLength(sid), CreatedAt: time.Now().UTC()}
		if d.gdb.WithContext(ctx).Create(&th).Error != nil {
			return th, false
		}
	} else if th.SessionID != sid {
		d.gdb.WithContext(ctx).Model(&th).Updates(map[string]any{"session_id": sid, "sent_up_to": d.sessionLength(sid)})
		th.SessionID = sid
	}
	return th, true
}

func (d *Daemon) metaProfileName(ctx context.Context, page models.MetaPage, platform, id string) string {
	token, _ := d.metaSecrets(&page)
	var p struct {
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
		Name      string `json:"name"`
		Username  string `json:"username"`
	}
	fields := "first_name,last_name"
	if platform == platformInstagram {
		fields = "name,username"
	}
	if waGraph(ctx, http.MethodGet, "/"+url.PathEscape(id)+"?fields="+fields, token, nil, &p) != nil {
		return ""
	}
	if platform == platformInstagram {
	}
	return strings.TrimSpace(firstNonEmpty(strings.TrimSpace(p.FirstName+" "+p.LastName), p.Name, p.Username))
}

func (d *Daemon) metaDeliver(ctx context.Context, page models.MetaPage, th models.MetaThread, text string, images ...sessionstore.BlobRef) {
	d.metaDeliverIn(ctx, page, th, chanIn{}, text, images...)
}

func (d *Daemon) metaDeliverIn(ctx context.Context, page models.MetaPage, th models.MetaThread, in chanIn, text string, images ...sessionstore.BlobRef) {
	seq, err := d.appendCustomerMessageIn(ctx, th.SessionID, page.AppID, page.UserID, in, text, images)
	if err == nil {
		d.waInboxDone(in.ID)
	}
	if err == nil && d.sessionRunner != nil && d.sessionRunner.IsRunning(th.SessionID) {
		lateArrival(th.SessionID)
	}
	if err == nil && d.deskPaused(ctx, th.SessionID) {
		d.deskHeld(page.UserID, page.AppID, th.SessionID, th.Name, text)
	}
	if err == nil && !d.customerMayWrite(page.UserID, page.AppID, th.SessionID, "meta", th.Customer, firstNonEmpty(th.Name, th.Customer)) {
		return
	}
	if err == nil && !d.admitsCustomerTurn(ctx, page.UserID, page.AppID, th.SessionID, th.Platform, page.ID) {
		return
	}
	if err == nil && d.deskRefuses(ctx, page.UserID, page.AppID, th.SessionID, text) {
		return
	}
	if err != nil || d.sessionRunner == nil || d.sessionRunner.IsRunning(th.SessionID) || d.deskPaused(ctx, th.SessionID) || d.holdsCustomerTurn(ctx, page.UserID, page.AppID, th.SessionID) {
		return
	}
	startTurnSettled(th.SessionID, seq, func(seq uint64) {
		ctx := context.Background()
		if d.sessionRunner.IsRunning(th.SessionID) {
			lateArrival(th.SessionID)
			return
		}
		if d.deskPaused(ctx, th.SessionID) || d.holdsCustomerTurn(ctx, page.UserID, page.AppID, th.SessionID) {
			return
		}
		d.metaPresence(page, th)
		d.runTurnAsyncMsg(th.SessionID, page.AppID, page.UserID, d.wakeJWT(ctx, page.UserID, ""), "", "", "", "", "", seq)
	})
}

func (d *Daemon) metaMessageNamed(page models.MetaPage, platform, customer, name string, in chanIn, text, imageURL, audioURL string, kept ...sessionstore.BlobRef) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if name == "" {
		name = customerWords(d.metaProfileName(ctx, page, platform, customer))
	}
	th, ok := d.metaThread(ctx, page, platform, customer, name)
	if !ok {
		return
	}
	d.gdb.WithContext(ctx).Model(&th).Updates(map[string]any{"last_inbound": time.Now().UTC(), "name": firstNonEmpty(name, th.Name), "pending_comment": ""})
	images := append([]sessionstore.BlobRef(nil), kept...)
	if imageURL != "" {
		if data, err := fetchLimited(ctx, imageURL, ""); err == nil {
			if img := d.keepCustomerImage(ctx, data); img != nil {
				images = append(images, *img)
				text = photoText(text)
			}
		}
	}
	if text == "" && audioURL != "" {
		if data, err := fetchLimited(ctx, audioURL, ""); err == nil {
			text = d.voiceNoteText(ctx, page.UserID, page.AppID, data, "mp4")
			images = append(images, d.keptVoice(ctx, data, "audio/mp4")...)
		} else {
			text = voiceNoteFallback
		}
	}
	if text == "" && len(images) == 0 {
		return
	}
	d.metaDeliverIn(ctx, page, th, in, text, images...)
}

func (d *Daemon) metaComment(page models.MetaPage, platform, from, name, commentID, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	th, ok := d.metaThread(ctx, page, platform, from, name)
	if !ok {
		return
	}
	d.gdb.WithContext(ctx).Model(&th).Updates(map[string]any{"pending_comment": commentID, "name": firstNonEmpty(name, th.Name)})
	where := "Facebook post"
	if platform == platformInstagram {
		where = "Instagram post"
	}
	answer := "Your answer is sent to them as a private message."
	if platform == platformTikTok {
		where = "TikTok video"
		answer = "Your answer is posted publicly under their comment, for everyone to read: one or two short sentences, no personal, address or payment detail, and invite them to write in a private message for the rest."
	}
	msg := "[" + firstNonEmpty(name, "someone") + " commented on the business's " + where + ": \"" + strings.TrimSpace(text) +
		"\". " + answer + " If the comment needs no answer (a compliment, an emoji, a tag), answer exactly " + metaNoReply + ".]"
	d.metaDeliver(ctx, page, th, msg)
}

func metaSend(ctx context.Context, page models.MetaPage, token string, recipient map[string]any, message map[string]any) error {
	body := map[string]any{"recipient": recipient, "message": message, "messaging_type": "RESPONSE"}
	return waGraph(ctx, http.MethodPost, "/"+url.PathEscape(page.PageID)+"/messages", token, body, nil)
}

func isNoReply(text string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimLeft(text, " \n\t*_`\"'")), metaNoReply)
}

func (d *Daemon) metaReplyAfterTurn(ctx context.Context, sessionID string) {
	if d.gdb == nil || !d.gdb.Migrator().HasTable(&models.MetaThread{}) {
		return
	}
	var th models.MetaThread
	if persistdb.Absent(d.gdb, "meta_threads", "session_id", sessionID) || d.gdb.WithContext(ctx).Where("session_id = ?", sessionID).Order("last_inbound desc").Limit(1).Find(&th).Error != nil || th.ID == "" {
		return
	}
	var page models.MetaPage
	if d.gdb.WithContext(ctx).First(&page, "id = ?", th.PageID).Error != nil || !page.Enabled {
		return
	}
	texts, upTo := d.assistantTextsSince(sessionID, th.SentUpTo)
	texts = d.shapeCustomerReplies(ctx, ownerOf(page.UserID), sessionID, texts)
	d.gdb.WithContext(ctx).Model(&th).Update("sent_up_to", upTo)
	if d.deskBlocked(ctx, sessionID) {
		return
	}
	comment := th.PendingComment
	bubbles := humanBubbles(texts, d.appAllowsEmoji(ctx, page.AppID))
	if comment != "" && len(bubbles) > 1 {
		bubbles = []string{strings.Join(bubbles, "\n\n")}
	}
	var pace humanPacer
	for i, t := range attachChoices(bubbles) {
		t, _ = d.chanReplyTo(sessionID, t)
		t, opts := splitChoices(t)
		if comment != "" || !choicesFit(opts, chanQuickRepliesMax, chanButtonRunes) {
			t, opts = numberedChoices(t, opts), nil
		}
		if t == "" {
			continue
		}
		pace.before(ctx, i, t, nil)
		parts := splitRunes(t, metaMaxText)
		for j, part := range parts {
			quick := opts
			if j < len(parts)-1 {
				quick = nil
			}
			send := func() error {
				id, err := d.metaChoicesRef(ctx, page, th, part, quick)
				if err == nil {
					d.chanRefAdd(sessionID, chanRef{ID: chanKey("fb", id), Dir: "out", Sum: chanRefSum(part)})
				}
				return err
			}
			if comment != "" {
				send = func() error { return d.metaCommentReply(ctx, page, th, comment, part) }
			}
			if err := send(); err != nil {
				if d.logger != nil {
					d.logger.Warn("meta: reply not sent", "page", page.ID, "err", err.Error())
				}
				d.deskNotice(page.UserID, page.AppID, sessionID, NoticeMessageFailed, map[string]string{"contact": d.contactName(ctx, page.UserID, sessionID)})
				return
			}
			if comment != "" {
				if th.Platform != platformTikTok {
					d.metaPublicReply(ctx, page, th, comment)
				}
				d.gdb.WithContext(ctx).Model(&th).Updates(map[string]any{"pending_comment": "", "pending_post": ""})
				comment = ""
			}
		}
	}
}

func (d *Daemon) metaThreadOf(ctx context.Context, userID, sessionID string) (models.MetaThread, models.MetaPage, bool) {
	var th models.MetaThread
	var page models.MetaPage
	if d.gdb == nil || !d.gdb.Migrator().HasTable(&models.MetaThread{}) {
		return th, page, false
	}
	if d.gdb.WithContext(ctx).Where("session_id = ? AND user_id = ?", sessionID, userID).Order("last_inbound desc").Limit(1).Find(&th).Error != nil || th.ID == "" {
		return th, page, false
	}
	if d.gdb.WithContext(ctx).First(&page, "id = ?", th.PageID).Error != nil {
		return th, page, false
	}
	return th, page, true
}
