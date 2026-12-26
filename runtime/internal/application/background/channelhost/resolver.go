package channelhost

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// UsersResolver asks the app's own server who writes and what to do.
const UsersResolver UsersMode = "resolver"

// Resolver is the app's server that decides for each message.
type Resolver struct {
	URL    string
	Secret string
	// Timeout bounds one call. 0 means 10 s.
	Timeout time.Duration
	// Apps are the other apps an answer may choose.
	Apps []string
}

type resolveKind string

const (
	resolveMessage resolveKind = "message"
	// resolveToken asks for a fresh token of a user the resolver already named.
	resolveToken resolveKind = "token"
)

// resolveRequest is what the app's server receives. ID is the same each time one message is asked about.
type resolveRequest struct {
	Type         resolveKind    `json:"type"`
	ID           string         `json:"id"`
	Instance     string         `json:"instance"`
	App          string         `json:"app"`
	Sender       channel.Party  `json:"sender"`
	User         string         `json:"user,omitempty"`
	Conversation string         `json:"conversation,omitempty"`
	Message      *resolvedEvent `json:"message,omitempty"`
}

type resolvedEvent struct {
	ID          string               `json:"id"`
	Type        channel.EventType    `json:"type"`
	At          time.Time            `json:"at"`
	Text        string               `json:"text,omitempty"`
	Choice      string               `json:"choice,omitempty"`
	Command     *channel.Command     `json:"command,omitempty"`
	Attachments []resolvedAttachment `json:"attachments,omitempty"`
}

type resolvedAttachment struct {
	Type channel.PartType `json:"type"`
	Name string           `json:"name,omitempty"`
	MIME string           `json:"mime,omitempty"`
	Size int64            `json:"size,omitempty"`
	// URL serves the file for a short time. It is absent when the runtime has no public address.
	URL string `json:"url,omitempty"`
}

type resolution struct {
	Action       string         `json:"action"`
	User         string         `json:"user"`
	Token        string         `json:"token"`
	App          string         `json:"app"`
	Conversation string         `json:"conversation"`
	Context      map[string]any `json:"context"`
	Append       string         `json:"append"`
	Text         string         `json:"text"`
	Files        *bool          `json:"files"`
	Replies      []string       `json:"replies"`
}

const (
	maxResolution = 1 << 20
	mediaURLLasts = 15 * time.Minute
	mediaPath     = "_media/"
)

var appClient = &http.Client{
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, DialContext: safehttp.DialContext(), ForceAttemptHTTP2: true,
		MaxIdleConnsPerHost: 256, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
	},
	// The signed body must reach the address the app names, and no other.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (h *Host) resolve(ctx context.Context, spec InstanceSpec, it cq.Item, ev channel.Event) (Verdict, error) {
	id := fmt.Sprintf("channel-%d", it.ID)
	link := spec.known(it.Link)
	ask := resolveRequest{Type: resolveMessage, ID: id, Instance: spec.ID, App: spec.App, Sender: ev.Sender, Message: h.resolvedEvent(spec, ev)}
	if link != nil {
		ask.User, ask.Conversation = link.UserID, link.Conversation
	}
	got, err := callResolver(ctx, spec.Users.Resolver, ask)
	if err != nil {
		return Verdict{}, err
	}
	switch got.Action {
	case "ignore":
		return Verdict{}, nil
	case "reply":
		return Verdict{Replies: got.Replies}, nil
	case "run":
	default:
		return Verdict{}, fmt.Errorf("the resolver answered the unknown action %q", got.Action)
	}
	if got.User == "" {
		return Verdict{}, errors.New("the resolver answered run without a user")
	}
	app := got.App
	if app == "" {
		app = spec.App
	}
	if app != spec.App && !slices.Contains(spec.Users.Resolver.Apps, app) {
		return Verdict{}, fmt.Errorf("the resolver chose the app %q, which is not in conversation.users.resolver.apps", app)
	}
	person := Person{UserID: got.User, App: app, Conversation: got.Conversation, Context: got.Context, Append: got.Append, Text: got.Text, NoFiles: got.Files != nil && !*got.Files, Token: got.Token, Sender: ev.Sender.ID}
	same := link != nil && link.UserID == person.UserID && link.App == app
	if same && (person.Conversation == "" || person.Conversation == link.Conversation) {
		person.Conversation = link.Conversation
		return Verdict{Person: &person}, nil
	}
	// Another user, app or conversation: what the former one was asked is not theirs to answer.
	kept := cq.Link{Instance: spec.ID, Sender: ev.Sender.ID, UserID: person.UserID, App: app, Conversation: person.Conversation, Chat: ev.Chat.ID}
	first := link == nil && it.Link != nil
	if first {
		// Nobody had them before: what a human wrote to them is for this user's agent.
		kept.Told = it.Link.Told
	}
	if err := h.people.KeepLink(ctx, kept); err != nil {
		return Verdict{}, channel.Temporary(0, "the link could not be stored")
	}
	return Verdict{Person: &person, Moved: !first}, nil
}

// Renew returns a fresh token for a person whose own has expired, or who never had one here.
func (h *Host) Renew(ctx context.Context, instance string, person Person) (string, error) {
	spec, _, ok := h.instance(instance)
	if !ok || spec.Users.Mode != UsersResolver {
		return "", nil
	}
	got, err := callResolver(ctx, spec.Users.Resolver, resolveRequest{Type: resolveToken, ID: "token-" + person.UserID, Instance: spec.ID, App: person.App,
		Sender: channel.Party{ID: person.Sender}, User: person.UserID, Conversation: person.Conversation})
	if err != nil {
		return "", err
	}
	if got.User != person.UserID {
		return "", errors.New("the resolver no longer names this user")
	}
	return got.Token, nil
}

// callResolver posts a request signed as the Standard Webhooks specification says.
func callResolver(ctx context.Context, r Resolver, ask resolveRequest) (resolution, error) {
	var got resolution
	body, err := json.Marshal(ask)
	if err != nil {
		return got, err
	}
	raw, err := postSigned(ctx, "resolver", r.URL, r.Secret, ask.ID, r.Timeout, body)
	if err != nil {
		return got, err
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return got, errors.New("the resolver's answer is not the expected JSON")
	}
	return got, nil
}

// postSigned calls the app's server and returns its answer. what names the call in errors.
func postSigned(ctx context.Context, what, to, secret, id string, timeout time.Duration, body []byte) ([]byte, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("the address of the %s is not valid", what)
	}
	req.Header.Set("Content-Type", "application/json")
	sign(req.Header, secret, id, time.Now(), body)
	resp, err := appClient.Do(req)
	if err != nil {
		return nil, channel.Temporary(0, "the %s does not answer: %v", what, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResolution+1))
	switch {
	case err != nil:
		return nil, channel.Temporary(0, "the answer of the %s was cut: %v", what, err)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		// Any refusal may be a deploy or a setting being fixed: the call is made again.
		after, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return nil, channel.Temporary(time.Duration(after)*time.Second, "the %s answered %d", what, resp.StatusCode)
	case len(raw) > maxResolution:
		return nil, fmt.Errorf("the answer of the %s is larger than 1 MB", what)
	}
	return raw, nil
}

func signingKey(secret string) []byte {
	if encoded, ok := strings.CutPrefix(secret, "whsec_"); ok {
		if key, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			return key
		}
	}
	return []byte(secret)
}

func mac(secret, content string) []byte {
	m := hmac.New(sha256.New, signingKey(secret))
	m.Write([]byte(content))
	return m.Sum(nil)
}

func sign(to http.Header, secret, id string, at time.Time, body []byte) {
	stamp := strconv.FormatInt(at.Unix(), 10)
	to.Set("Webhook-Id", id)
	to.Set("Webhook-Timestamp", stamp)
	to.Set("Webhook-Signature", "v1,"+base64.StdEncoding.EncodeToString(mac(secret, id+"."+stamp+"."+string(body))))
}

func (h *Host) resolvedEvent(spec InstanceSpec, ev channel.Event) *resolvedEvent {
	out := &resolvedEvent{ID: ev.ID, Type: ev.Type, At: ev.At, Text: messageText(ev), Choice: ev.Choice, Command: ev.Command}
	for _, p := range ev.Parts {
		if p.Type == channel.PartText {
			continue
		}
		a := resolvedAttachment{Type: p.Type, Name: p.Name, MIME: p.MIME, Size: p.Size}
		if spec.Instance.WebhookURL != "" && p.Ref != "" {
			a.URL = mediaURL(spec, p, time.Now().Add(mediaURLLasts))
		}
		out.Attachments = append(out.Attachments, a)
	}
	return out
}

func mediaURL(spec InstanceSpec, p channel.Part, until time.Time) string {
	q := url.Values{"ref": {p.Ref}, "until": {strconv.FormatInt(until.Unix(), 10)}}
	q.Set("sig", mediaSignature(spec, q))
	return spec.Instance.WebhookURL + "/" + mediaPath + url.PathEscape(fileName(p.Name)) + "?" + q.Encode()
}

func fileName(name string) string {
	if name = filepath.Base(name); name == "." || name == "/" {
		return "file"
	}
	return name
}

func mediaSignature(spec InstanceSpec, q url.Values) string {
	return base64.RawURLEncoding.EncodeToString(mac(spec.Users.Resolver.Secret, "media\n"+spec.ID+"\n"+q.Get("until")+"\n"+q.Get("ref")))
}

// serveMedia gives the app's server a file named by a URL this host signed.
func (h *Host) serveMedia(w http.ResponseWriter, r *http.Request, spec InstanceSpec, plugin *Supervisor) {
	q := r.URL.Query()
	until, _ := strconv.ParseInt(q.Get("until"), 10, 64)
	if r.Method != http.MethodGet || spec.Users.Resolver.Secret == "" || time.Now().Unix() > until || !hmac.Equal([]byte(q.Get("sig")), []byte(mediaSignature(spec, q))) {
		http.NotFound(w, r)
		return
	}
	dir, err := os.MkdirTemp("", "channel-media-")
	if err != nil {
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "file")
	var limit int64
	if caps, err := plugin.Capabilities(r.Context()); err == nil && caps.Files != nil {
		limit = caps.Files.MaxBytes
	}
	var media channel.Media
	if err := plugin.Call(r.Context(), channel.MethodMediaFetch, channel.MediaFetchParams{Instance: spec.ID, Ref: q.Get("ref"), MaxBytes: limit, Path: path}, &media); err != nil {
		h.set.Plugin.Log.Warn("channel: a file could not be given to the resolver", "instance", spec.ID, "err", err.Error())
		http.Error(w, "the file could not be read", http.StatusBadGateway)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "the file could not be read", http.StatusBadGateway)
		return
	}
	defer func() { _ = f.Close() }()
	kind := media.MIME
	if kind == "" {
		kind = "application/octet-stream"
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName(media.Name)}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, f)
}
