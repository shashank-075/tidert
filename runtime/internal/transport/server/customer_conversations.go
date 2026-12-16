package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	persistdb "github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

const customerRecallMessages = 20

func phoneCustomerKey(raw string) string {
	digits := strings.TrimPrefix(normalizePhoneNumber(raw), "+")
	if digits == "" {
		return ""
	}
	return "tel:+" + digits
}

func telegramCustomerKey(chatID string) string {
	if strings.TrimSpace(chatID) == "" {
		return ""
	}
	return "tg:" + strings.TrimSpace(chatID)
}

func customerContext(name, contact string) string {
	var b strings.Builder
	b.WriteString("THIS CONVERSATION IS WITH ONE CUSTOMER OF THE COMPANY")
	if name != "" {
		b.WriteString(", " + name)
	}
	if contact != "" {
		b.WriteString(" (" + contact + ")")
	}
	b.WriteString(". It gathers everything with this customer: their WhatsApp, Telegram, Messenger or Instagram messages and comments, which you answer live, and notes of their phone calls. ")
	b.WriteString("Everything you write in your answer is sent to them on the channel they last wrote from: short, warm, plain text, no markdown, no tables, never any emoji. ")
	b.WriteString("Answer only from what the company knows; if you are not sure, say you check and come back. ")
	b.WriteString("A message starting with 🎤 is the transcription of the customer's voice message: it may hold small mistakes, read it for its meaning.")
	return b.String()
}

func (d *Daemon) customerSession(ctx context.Context, userID, appID, identity, key, name, contact, channel, legacySID string) (string, error) {
	if key == "" {
		return "", errors.New("no customer key")
	}
	now := time.Now().UTC()
	registry := d.gdb.Migrator().HasTable(&models.Customer{})
	var c models.Customer
	if registry && d.gdb.WithContext(ctx).Where("user_id = ? AND customer_key = ?", userID, key).Limit(1).Find(&c).Error == nil && c.ID != "" && d.sessionExists(c.SessionID) {
		d.gdb.WithContext(ctx).Model(&c).Updates(map[string]any{"name": firstNonEmpty(name, c.Name), "last_channel": channel, "last_contact_at": now})
		return c.SessionID, nil
	}
	sid := legacySID
	if !d.sessionExists(sid) {
		sid = uuid.NewString()
		wd, err := d.resolveWorkdir(ctx, appID, userID, sid, "")
		if err != nil {
			return "", err
		}
		ctxA, cancelA := appendCtx(ctx)
		_, err = d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
			Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: appID, UserID: userID,
			Meta: &sessionstore.MetaPayload{Title: firstNonEmpty(name, contact, key), Workdir: wd, ContextExtra: customerContext(name, contact)},
		})
		cancelA()
		if err != nil {
			return "", err
		}
		if identity != "" {
			_ = d.bindSessionIdentity(ctx, sid, appID, userID, identity, true)
		}
	}
	if !registry {
		return sid, nil
	}
	if c.ID != "" {
		d.gdb.WithContext(ctx).Model(&c).Updates(map[string]any{"session_id": sid, "app_id": appID, "name": firstNonEmpty(name, c.Name), "last_channel": channel, "last_contact_at": now})
		return sid, nil
	}
	c = models.Customer{ID: uuid.NewString(), UserID: userID, Key: key, Name: name, AppID: appID, SessionID: sid, LastChannel: channel, LastContactAt: now, CreatedAt: now}
	if err := d.gdb.WithContext(ctx).Create(&c).Error; err != nil {
		var again models.Customer
		if d.gdb.WithContext(ctx).Where("user_id = ? AND customer_key = ?", userID, key).Limit(1).Find(&again).Error == nil && again.ID != "" {
			return again.SessionID, nil
		}
		return "", err
	}
	return sid, nil
}

func (d *Daemon) customerByKey(ctx context.Context, userID, key string) (models.Customer, bool) {
	var c models.Customer
	if key == "" || d.gdb == nil || !d.gdb.Migrator().HasTable(&models.Customer{}) {
		return c, false
	}
	ok := d.gdb.WithContext(ctx).Where("user_id = ? AND customer_key = ?", userID, key).Limit(1).Find(&c).Error == nil && c.ID != ""
	return c, ok
}

func (d *Daemon) customerRecall(ctx context.Context, userID, key string) string {
	c, ok := d.customerByKey(ctx, userID, key)
	if !ok {
		return ""
	}
	st, err := d.sessionStore.State(c.SessionID)
	if err != nil || st == nil {
		return ""
	}
	st.RLock()
	var lines []string
	for i := len(st.Messages) - 1; i >= 0 && len(lines) < customerRecallMessages; i-- {
		m := st.Messages[i]
		text := strings.TrimSpace(m.Content)
		if text == "" || (m.Role != "user" && m.Role != "assistant") {
			continue
		}
		who := "Customer"
		switch {
		case m.Role == "assistant":
			who = "You"
		case strings.HasPrefix(text, "["):
			who = "Note"
		}
		lines = append(lines, who+": "+clipRunes(strings.Join(strings.Fields(text), " "), 400))
	}
	st.RUnlock()
	if len(lines) == 0 {
		return ""
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return "# What you already know about this customer\nTheir latest exchanges with the company in writing, oldest first. Use them to know who you speak to and what is pending; never read them out.\n" + strings.Join(lines, "\n")
}

func (d *Daemon) appendCustomerMessageIn(ctx context.Context, sessionID, appID, userID string, in chanIn, text string, blobs []sessionstore.BlobRef) (uint64, error) {
	markMessagingSession(sessionID)
	// The agent sees the photos; a voice message or a file reaches it as words,
	// and is kept for the business beside the message.
	images, files := splitCustomerBlobs(blobs)
	var filesSeq uint64
	defer func() { d.recordCustomerFiles(context.WithoutCancel(ctx), userID, sessionID, filesSeq, files) }()
	var said, notes []string
	for _, l := range strings.Split(d.shapeCustomerMessage(ctx, userID, text), "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			notes = append(notes, t)
		} else {
			said = append(said, l)
		}
	}
	var seq uint64
	if visible := strings.TrimSpace(strings.Join(said, "\n")); visible != "" || len(images) > 0 {
		ctxA, cancel := appendCtx(ctx)
		n, err := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
			Type: sessionstore.EventUserMessage, SessionID: sessionID, AppID: appID, UserID: userID,
			Message: &sessionstore.MessagePayload{Role: "user", Content: visible, Attachments: images,
				Extra: map[string]any{sessionstore.ExtraSpeaker: sessionstore.SpeakerContact}},
		})
		cancel()
		if err != nil {
			return 0, err
		}
		seq, filesSeq = n, n
		if in.ID != "" && chanRefsOn() {
			notes = append(notes, d.chanInNote(sessionID, n, in))
			d.chanRefAdd(sessionID, chanRef{N: n, ID: in.ID, Dir: "in", Sum: chanRefSum(firstNonEmpty(visible, "(photo)"))})
		}
	}
	if len(notes) > 0 {
		ctxA, cancel := appendCtx(ctx)
		n, err := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
			Type: sessionstore.EventUserMessage, SessionID: sessionID, AppID: appID, UserID: userID,
			Message: &sessionstore.MessagePayload{Role: "user", Content: strings.Join(notes, "\n"), Extra: map[string]any{sessionstore.ExtraInternalNote: true}},
		})
		cancel()
		if err != nil {
			return seq, err
		}
		seq = n
		if filesSeq == 0 {
			filesSeq = n
		}
	}
	return seq, nil
}

func (d *Daemon) customerThreadOwner(ctx context.Context, sessionID string) string {
	if d.gdb == nil || sessionID == "" {
		return ""
	}
	for _, t := range []struct {
		table string
		model any
	}{{"whatsapp_threads", &models.WhatsAppThread{}}, {"telegram_threads", &models.TelegramThread{}}, {"meta_threads", &models.MetaThread{}}} {
		m := t.model
		if persistdb.Absent(d.gdb, t.table, "session_id", sessionID) || !d.gdb.Migrator().HasTable(m) {
			continue
		}
		var owner string
		d.gdb.WithContext(ctx).Model(m).Where("session_id = ?", sessionID).Limit(1).Pluck("user_id", &owner)
		if owner != "" {
			return owner
		}
	}
	return ""
}

func sameNumberTail(a, b string) bool {
	a, b = onlyDigits(a), onlyDigits(b)
	if len(a) < 8 || len(b) < 8 {
		return a != "" && a == b
	}
	return a[len(a)-8:] == b[len(b)-8:]
}

func (d *Daemon) customerOnlyTo(ctx context.Context, userID, sessionID, to string) error {
	if _, visitor := embedUserByID(userID); !visitor && !d.customerConversation(ctx, userID, sessionID) && d.customerThreadOwner(ctx, sessionID) == "" {
		return nil
	}
	owner := ownerOf(userID)
	numbers := []string{}
	if _, phone, _ := d.conversationCustomer(ctx, owner, sessionID); phone != "" {
		numbers = append(numbers, phone)
	}
	if d.gdb.Migrator().HasTable(&models.WhatsAppThread{}) {
		var wa []string
		d.gdb.WithContext(ctx).Model(&models.WhatsAppThread{}).Where("session_id = ?", sessionID).Pluck("customer", &wa)
		numbers = append(numbers, wa...)
	}
	for _, n := range numbers {
		if sameNumberTail(n, to) {
			return nil
		}
	}
	return errors.New("in a customer's conversation you only ever write to that customer, never another number: tell them you do not send messages for them")
}

func ownerOf(userID string) string {
	if e, ok := embedUserByID(userID); ok && e.Owner != "" {
		return e.Owner
	}
	return userID
}

func (d *Daemon) conversationCustomer(ctx context.Context, owner, sessionID string) (name, phone, channel string) {
	if d.gdb == nil || owner == "" || sessionID == "" || !d.gdb.Migrator().HasTable(&models.Customer{}) {
		return "", "", ""
	}
	var c models.Customer
	d.gdb.WithContext(ctx).Where("user_id = ? AND session_id = ?", owner, sessionID).Order("last_contact_at desc").Limit(1).Find(&c)
	if c.ID == "" {
		return "", "", ""
	}
	// A phone customer's key is "tel:+225…" (older ones "+225…"): either way it is their number.
	if p := strings.TrimPrefix(c.Key, "tel:"); strings.HasPrefix(p, "+") {
		phone = p
	}
	return strings.TrimSpace(c.Name), phone, c.LastChannel
}

// channelWeb names a customer who writes from a web page.
const channelWeb = "web"

// customerOwner is the owner of a customer's conversation: its channel thread,
// else the web customer it records, else the owner a vertical knows the visitor by.
func (d *Daemon) customerOwner(ctx context.Context, sessionID string) string {
	if owner := d.customerThreadOwner(ctx, sessionID); owner != "" || d.gdb == nil || !d.gdb.WithContext(ctx).Migrator().HasTable(&models.Customer{}) {
		return owner
	}
	var owner string
	d.gdb.WithContext(ctx).Model(&models.Customer{}).Where("session_id = ? AND customer_key LIKE ?", sessionID, channelWeb+":%").Limit(1).Pluck("user_id", &owner)
	if owner == "" {
		owner = d.visitorOwner(ctx, sessionID)
	}
	return owner
}

func (d *Daemon) customerConversation(ctx context.Context, userID, sessionID string) bool {
	if _, visitor := embedUserByID(userID); visitor {
		return true
	}
	return sessionID != "" && d.customerKeyOfSession(ctx, sessionID) != ""
}

func (d *Daemon) customerKeyOfSession(ctx context.Context, sessionID string) string {
	if !d.gdb.Migrator().HasTable(&models.Customer{}) {
		return ""
	}
	var c models.Customer
	if d.gdb.WithContext(ctx).Where("session_id = ?", sessionID).Limit(1).Find(&c).Error == nil {
		return c.Key
	}
	return ""
}

func normalizePhoneNumber(raw string) string {
	return strings.NewReplacer(" ", "", ".", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(raw))
}
