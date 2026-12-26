package channelhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// Person is who a sender is for the app. No person, no turn.
type Person struct {
	UserID       string
	Conversation string
	Context      map[string]any
	// App is the app that answers. Empty: the instance's.
	App string
	// Append is added to the message for the agent.
	Append string
	// Text replaces the words of the message, its voice notes included: they are not transcribed.
	Text string
	// NoFiles keeps the files of the message from the agent.
	NoFiles bool
	// Token is the user's own, used instead of the project key. It is never stored.
	Token string
	// Sender is the id a new token is asked with.
	Sender string
	// BilledTo is the user of the app whose usage this person's messages count as. Empty: the person's own.
	BilledTo string
}

// Verdict is what to do with a message: run a turn as Person, or only send Replies.
type Verdict struct {
	// Moved says that the link of the message is no longer the person's.
	Moved bool
	// Linked says that the message has just linked its sender.
	Linked  bool
	Person  *Person
	Replies []string
}

// People decides who is writing. An error keeps the message for later: nobody is answered on a doubt.
type People interface {
	// link is the sender's, or nil when they have none.
	Identify(ctx context.Context, instance InstanceSpec, ev channel.Event, link *cq.Link) (Verdict, error)
	// KeepConversation records the conversation of a person and their chat, for their next messages.
	KeepConversation(ctx context.Context, instance InstanceSpec, sender, chat string, person Person) error
	// Tell stores messages of the app for a person, once, and what the agent must know of them.
	Tell(ctx context.Context, link cq.Link, text string, limit int, items ...cq.NewItem) (bool, error)
	// ClearTold forgets what the app told a sender, once the agent has read it.
	ClearTold(ctx context.Context, instance, sender string, read []byte) error
	KeepLink(ctx context.Context, link cq.Link) error
	// KeepAsk keeps what the conversation waits for from the sender. nil: nothing.
	KeepAsk(ctx context.Context, instance, sender string, ask []byte) error
}

type Turn struct {
	Instance string
	App      string
	Person   Person
	// MessageID is the same each time one message is tried again, so that the runtime runs it once.
	MessageID string
	Text      string
	Files     []Attachment
	// Texts are the words of an approval.
	Texts Texts
	// LastOnly leaves out what the agent says between its tool calls.
	LastOnly bool
	// Asked says that the app asks for the turn: its text answers nothing in the person's place.
	Asked bool
}

// Runtime runs a turn to its end. An error is retried when channel.IsRetryable says so.
type Runtime interface {
	// Open starts the conversation of a person who has none.
	Open(ctx context.Context, instance, app string, person Person) (conversation string, err error)
	Run(ctx context.Context, turn Turn) (Answer, error)
	// Decide answers an ask and waits for the turn it frees. ErrAskClosed means that nothing waits for this decision.
	Decide(ctx context.Context, turn Turn, ask string, d Decision) (Answer, error)
	// Waits says whether a turn of the person's conversation is stopped until they answer an ask.
	Waits(ctx context.Context, instance string, person Person) (bool, error)
	// Cancel stops the turn of a conversation, if there is one.
	Cancel(ctx context.Context, instance string, person Person) error
	// Upload gives the runtime a file of this person, to send with a message.
	Upload(ctx context.Context, instance string, person Person, path, name, mime string) (Attachment, error)
	Transcribe(ctx context.Context, instance, app string, person Person, path, name, mime string) (string, error)
	// Download writes a file of a conversation to path.
	Download(ctx context.Context, instance string, person Person, file Attachment, path string) error
}

type InstanceSpec struct {
	ID      string
	App     string
	Channel string
	Users   Users
	Batch   Batch
	Events  EventSink
	Texts   Texts
	// LastOnly sends the last text of a turn, and not what the agent says between its tool calls.
	LastOnly bool
	// StopWords are the messages that stop the agent, besides /stop.
	StopWords []string
	// HumanPause is how long the agent leaves a chat to the human who wrote in it. 0: it goes on answering.
	HumanPause time.Duration
	// Owner is the user of the app whose account the instance is. Empty when the instance is the app's.
	Owner    string
	Instance channel.Instance
}

// Answer is what a turn says to the person, and the files it gives them.
type Answer struct {
	Text  string
	Files []Attachment
	// Asks are what the turn waits for, oldest first.
	Asks []Ask
	// User and Conversation say where the files are read from.
	User         string
	Conversation string
	App          string
	Sender       string
	// Tools are the calls the turn made, in order. They are absent when the app hides its work.
	Tools []ToolCall
}

// ToolCall is a call the agent made, without its result.
type ToolCall struct {
	// Name is "server.tool", or the tool's own name when it comes from no server.
	Name       string         `json:"name"`
	Server     string         `json:"server,omitempty"`
	Tool       string         `json:"tool,omitempty"`
	Input      map[string]any `json:"input,omitempty"`
	Status     string         `json:"status"`
	Error      string         `json:"error,omitempty"`
	DurationMs int64          `json:"duration_ms,omitempty"`
}

// Texts are the words of the host itself. An empty one has a default, except Group and NoAnswer: nothing is sent.
type Texts struct {
	// Failed is what a person reads when their message could not be answered.
	Failed string
	// FileFailed is what they read when a file could not be sent. %s is its name.
	FileFailed string
	// NoAnswer is what they read when the agent ended its turn with nothing to say.
	NoAnswer string
	// Group answers a message from a group.
	Group         string
	ApproveAction string
	Approve       string
	Deny          string
	ReplyNumber   string
	ReplySeveral  string
	OpenApp       string
	AskClosed     string
	Stopped       string
}

func (t Texts) withDefaults() Texts {
	for field, text := range map[*string]string{
		&t.Failed:        "Sorry, I couldn't answer that message. Please try again.",
		&t.FileFailed:    "Sorry, I couldn't send you the file %s.",
		&t.ApproveAction: "I need your approval for this action:",
		&t.Approve:       "Approve",
		&t.Deny:          "Refuse",
		&t.ReplyNumber:   "Reply with the number of your choice.",
		&t.ReplySeveral:  "Reply with the numbers of your choices, for example 1, 2.",
		&t.OpenApp:       "Open the app to answer.",
		&t.AskClosed:     "This question is already closed.",
		&t.Stopped:       "Stopped.",
	} {
		if *field == "" {
			*field = text
		}
	}
	return t
}

type Settings struct {
	// Turns and Sends are how many answers this instance waits for, and how many messages it delivers, at once.
	// They are separate: slow agents never hold back a message that is ready to go.
	Turns       int
	Sends       int
	Lease       time.Duration
	Poll        time.Duration
	MaxAttempts int
	// ToldBytes is how much of what the app sent the agent reads with the person's next message.
	ToldBytes int
	// MaxWebhookBytes bounds a platform's post. 0 means no limit.
	MaxWebhookBytes int64
	// Keep is how long a handled message stays stored. It must outlast the time a platform repeats a post.
	Keep   time.Duration
	Plugin Options
}

func (s Settings) withDefaults() Settings {
	if s.Turns <= 0 {
		s.Turns = 2000
	}
	if s.Sends <= 0 {
		s.Sends = 128
	}
	if s.Keep <= 0 {
		s.Keep = 7 * 24 * time.Hour
	}
	if s.Lease <= 0 {
		s.Lease = 20 * time.Second
	}
	if s.Poll <= 0 {
		s.Poll = 500 * time.Millisecond
	}
	if s.ToldBytes <= 0 {
		s.ToldBytes = 16 << 10
	}
	if s.MaxAttempts <= 0 {
		s.MaxAttempts = 8
	}
	s.Plugin = s.Plugin.withDefaults()
	return s
}

// Host runs the channels of the apps: it stores what comes in, has it answered, and delivers the answers.
type Host struct {
	// wanted says that an instance that is not open should be: it is opening, or cannot open for now.
	wanted func(instance string) bool
	// removed says that an account which is not open here no longer exists.
	removed func(ctx context.Context, instance string) bool
	queue   cq.Store
	catalog channel.Catalog
	people  People
	runtime Runtime
	set     Settings

	mu        sync.RWMutex
	instances map[string]InstanceSpec
	providers map[string]openCount
	plugins   map[string]*Supervisor

	atWork sync.Map // claim (id, token) → *work
	wake   map[cq.Direction]chan struct{}
}

type claimKey struct {
	id    uint64
	token string
}

type work struct {
	item cq.Item
	stop context.CancelFunc
}

func NewHost(queue cq.Store, catalog channel.Catalog, people People, runtime Runtime, set Settings) *Host {
	return &Host{queue: queue, catalog: catalog, people: people, runtime: runtime, set: set.withDefaults(),
		instances: map[string]InstanceSpec{}, providers: map[string]openCount{}, plugins: map[string]*Supervisor{}, wake: map[cq.Direction]chan struct{}{cq.Inbound: make(chan struct{}, 1), cq.Outbound: make(chan struct{}, 1), cq.Event: make(chan struct{}, 1)}}
}

// Open starts serving an instance. Its values are the app's settings, checked against the plugin's manifest.
func (h *Host) Open(ctx context.Context, spec InstanceSpec, values map[string]any) error {
	installed, err := h.catalog.Resolve(spec.Channel)
	if err != nil {
		return err
	}
	spec.Channel = installed.Name + "@" + installed.Version
	spec.Instance.ID = spec.ID
	split := installed.SplitConfig
	if spec.Instance.Shared {
		split = installed.SplitShared
	}
	if spec.Instance.Config, spec.Instance.Secrets, err = split(values); err != nil {
		return err
	}
	if spec.Instance.Shared && !installed.Accounts.SharedWebhook {
		return nil
	}
	plugin := h.plugin(installed.Manifest)
	if len(spec.Users.Allow) > 0 {
		caps, err := plugin.Capabilities(ctx)
		if err != nil {
			return fmt.Errorf("channel instance %s: %w", spec.ID, err)
		}
		allow := make([]string, len(spec.Users.Allow))
		for i, id := range spec.Users.Allow {
			if allow[i], err = senderID(caps.SenderID, id); err != nil {
				return fmt.Errorf("channel instance %s: users.allow, entry %d: %w", spec.ID, i+1, err)
			}
		}
		spec.Users.Allow = allow
	}
	h.mu.Lock()
	// Known before it opens: a polling plugin may hand over events at once.
	h.setInstance(spec.ID, &spec)
	h.mu.Unlock()
	if err := plugin.Open(ctx, spec.Instance); err != nil {
		if !channel.IsRetryable(err) {
			h.mu.Lock()
			h.setInstance(spec.ID, nil)
			h.mu.Unlock()
		}
		return fmt.Errorf("channel instance %s: %w", spec.ID, err)
	}
	return nil
}

// plugin is the process of a channel, which starts at its first call.
func (h *Host) plugin(m channel.Manifest) *Supervisor {
	name := m.Name + "@" + m.Version
	h.mu.Lock()
	defer h.mu.Unlock()
	plugin := h.plugins[name]
	if plugin == nil {
		plugin = NewSupervisor(m, h.answerPlugin(name), h.set.Plugin)
		h.plugins[name] = plugin
	}
	return plugin
}

func (h *Host) CloseInstance(ctx context.Context, id string) error {
	spec, plugin, ok := h.instance(id)
	if !ok {
		return nil
	}
	h.mu.Lock()
	h.setInstance(spec.ID, nil)
	h.mu.Unlock()
	return plugin.CloseInstance(ctx, id)
}

// open lists the providers that have items of a direction.
func (h *Host) open(direction cq.Direction) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []string
	for provider, open := range h.providers {
		if direction != cq.Event || open.events > 0 {
			out = append(out, provider)
		}
	}
	slices.Sort(out)
	return out
}

// setInstance records an instance, or forgets it when spec is nil. h.mu is held.
func (h *Host) setInstance(id string, spec *InstanceSpec) {
	provider := cq.Provider(id)
	n := h.providers[provider]
	if was, ok := h.instances[id]; ok {
		n.add(was, -1)
		delete(h.instances, id)
	}
	if spec != nil {
		n.add(*spec, 1)
		h.instances[id] = *spec
	}
	if n.all == 0 {
		delete(h.providers, provider)
		return
	}
	h.providers[provider] = n
}

// openCount is how many instances of a provider are open, and how many of them tell the app what happens.
type openCount struct{ all, events int }

func (c *openCount) add(spec InstanceSpec, by int) {
	c.all += by
	if spec.Events.URL != "" {
		c.events += by
	}
}

func (h *Host) instance(id string) (InstanceSpec, *Supervisor, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	spec, ok := h.instances[id]
	return spec, h.plugins[spec.Channel], ok
}

// answerPlugin serves the calls of one channel's plugin, which reaches the instances of that channel only.
func (h *Host) answerPlugin(owner string) channel.HostFunc {
	own := func(id string) error {
		if spec, _, ok := h.instance(id); !ok || spec.Channel != owner {
			return channel.Errorf(channel.CodeInvalidParams, "no instance %q in this channel", id)
		}
		return nil
	}
	return func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case channel.MethodEvents:
			var in channel.EventsParams
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, channel.Errorf(channel.CodeInvalidParams, "%v", err)
			}
			if err := own(in.Instance); err != nil {
				return nil, err
			}
			return struct{}{}, h.store(ctx, in.Instance, in.Events)
		case channel.MethodStateGet, channel.MethodStateSet:
			var in channel.StateParams
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, channel.Errorf(channel.CodeInvalidParams, "%v", err)
			}
			if err := own(in.Instance); err != nil {
				return nil, err
			}
			if method == channel.MethodStateSet {
				return struct{}{}, h.queue.SetPluginState(ctx, in.Instance, in.Key, in.Value)
			}
			value, err := h.queue.PluginState(ctx, in.Instance, in.Key)
			return channel.StateResult{Value: value}, err
		}
		return nil, channel.Errorf(channel.CodeMethodNotFound, "unknown method %q", method)
	}
}

func (h *Host) store(ctx context.Context, instance string, events []channel.Event) error {
	spec, _, _ := h.instance(instance)
	items := make([]cq.NewItem, 0, len(events))
	for _, ev := range events {
		if ev.ID == "" || ev.Chat.ID == "" || ev.Sender.ID == "" {
			return channel.Errorf(channel.CodeInvalidParams, "an event needs id, sender.id and chat.id")
		}
		if ev.Type == eventAsked {
			return channel.Errorf(channel.CodeInvalidParams, "a channel gives no event of the type %q", ev.Type)
		}
		payload, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		items = append(items, cq.NewItem{Direction: cq.Inbound, Instance: instance, Chat: spec.laneOf(ev), Sender: ev.Sender.ID, Key: ev.ID, Payload: payload})
		items = append(items, h.received(spec, ev)...)
	}
	if _, err := h.queue.Add(ctx, items...); err != nil {
		return channel.Temporary(0, "the events could not be stored")
	}
	h.nudge(cq.Inbound)
	if spec.Events.URL != "" {
		h.nudge(cq.Event)
	}
	return nil
}

func (h *Host) nudge(d cq.Direction) {
	select {
	case h.wake[d] <- struct{}{}:
	default:
	}
}

// ServeWebhook passes a platform's post to the plugin, and answers the platform once its events are stored:
// on any doubt it answers an error, and the platform sends them again.
func (h *Host) ServeWebhook(w http.ResponseWriter, r *http.Request, instanceID, path string) {
	_, plugin, ok := h.instance(instanceID)
	if !ok {
		if h.wanted != nil && h.wanted(instanceID) {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(path, mediaPath) {
		spec, _, _ := h.instance(instanceID)
		h.serveMedia(w, r, spec, plugin)
		return
	}
	reader := r.Body
	if h.set.MaxWebhookBytes > 0 {
		reader = http.MaxBytesReader(w, r.Body, h.set.MaxWebhookBytes)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	var answer channel.WebhookResponse
	err = plugin.Call(r.Context(), channel.MethodWebhook, channel.WebhookRequest{
		Instance: instanceID, Method: r.Method, Path: path, Query: r.URL.Query(), Headers: r.Header, Body: body,
	}, &answer)
	if err == nil && len(answer.Events) > 0 {
		err = h.store(r.Context(), instanceID, answer.Events)
	}
	if err != nil {
		h.set.Plugin.Log.Warn("channel: webhook not taken", "instance", instanceID, "err", err.Error())
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	for k, v := range answer.Headers {
		w.Header().Set(k, v)
	}
	if answer.Status == 0 {
		answer.Status = http.StatusOK
	}
	w.WriteHeader(answer.Status)
	_, _ = w.Write(answer.Body)
}

// Run answers and delivers until ctx ends, then lets the work in hand finish.
func (h *Host) Run(ctx context.Context) {
	working, workDone := context.WithCancel(context.WithoutCancel(ctx))
	var loops, upkeep sync.WaitGroup
	loops.Go(func() { h.always(ctx, "channel.event", func() { h.work(ctx, cq.Event, h.set.Sends) }) })
	loops.Go(func() { h.always(ctx, "channel.in", func() { h.work(ctx, cq.Inbound, h.set.Turns) }) })
	loops.Go(func() { h.always(ctx, "channel.out", func() { h.work(ctx, cq.Outbound, h.set.Sends) }) })
	upkeep.Go(func() { h.always(working, "channel.leases", func() { h.keepLeases(working) }) })
	upkeep.Go(func() { h.always(ctx, "channel.purge", func() { h.purge(ctx) }) })
	loops.Wait()
	workDone()
	upkeep.Wait()

	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, p := range h.plugins {
		p.Stop(stopCtx)
	}
}

// always runs a loop until ctx ends, and starts it again if it panics.
func (h *Host) always(ctx context.Context, name string, loop func()) {
	for ctx.Err() == nil {
		safego.Run(name, loop)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// claimBatch bounds one transaction; a full batch is followed by the next at once.
const claimBatch = 200

func (h *Host) work(ctx context.Context, direction cq.Direction, limit int) {
	slots := make(chan struct{}, limit)
	var running sync.WaitGroup
	defer running.Wait()
	tick := time.NewTicker(h.set.Poll)
	defer tick.Stop()
	for ctx.Err() == nil {
		batch := min(limit-len(slots), claimBatch)
		var items []cq.Item
		if open := h.open(direction); batch > 0 && len(open) > 0 {
			var err error
			if items, err = h.queue.Claim(ctx, direction, open, batch, h.set.Lease); err != nil && ctx.Err() == nil {
				h.set.Plugin.Log.Warn("channel: queue not read", "err", err.Error())
			}
		}
		for _, it := range items {
			slots <- struct{}{}
			running.Go(func() {
				// The next message of this chat, or a slot, may be waiting for this one.
				defer func() { <-slots; h.nudge(direction) }()
				safego.Run("channel.item", func() { h.handle(context.WithoutCancel(ctx), it) })
			})
		}
		if batch > 0 && len(items) == batch {
			continue
		}
		select {
		case <-ctx.Done():
		case <-h.wake[direction]:
		case <-tick.C:
		}
	}
}

// keepLeases holds every lease at work with one write, and stops the work another instance took over.
func (h *Host) keepLeases(ctx context.Context) {
	tick := time.NewTicker(h.set.Lease / 3)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var items []cq.Item
		h.atWork.Range(func(_, v any) bool {
			items = append(items, v.(*work).item)
			return true
		})
		for chunk := range slices.Chunk(items, 1000) {
			lost, err := h.queue.Extend(ctx, chunk, h.set.Lease)
			if err != nil && ctx.Err() == nil {
				h.set.Plugin.Log.Warn("channel: leases not kept", "err", err.Error())
			}
			for _, it := range lost {
				if v, ok := h.atWork.Load(claimKey{it.ID, it.ClaimToken}); ok {
					v.(*work).stop()
				}
			}
		}
	}
}

func (h *Host) purge(ctx context.Context) {
	tick := time.NewTicker(min(h.set.Keep, 10*time.Minute))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for ctx.Err() == nil {
			const batch = 1000
			n, err := h.queue.Purge(ctx, time.Now().UTC().Add(-h.set.Keep), batch)
			if err != nil && ctx.Err() == nil {
				h.set.Plugin.Log.Warn("channel: old messages not deleted", "err", err.Error())
			}
			if err != nil || n < batch {
				break
			}
		}
	}
}

// notOpenDelay is when a message of an account that is not open here is looked at again, here or by another worker.
const notOpenDelay = time.Second

func (h *Host) handle(ctx context.Context, it cq.Item) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if _, _, ok := h.instance(it.Instance); !ok {
		if h.removed != nil && h.removed(ctx, it.Instance) {
			if err := h.queue.Fail(ctx, it, "the account was removed"); err != nil {
				h.set.Plugin.Log.Warn("channel: message not recorded", "item", it.ID, "err", err.Error())
			}
			return
		}
		if err := h.queue.Release(ctx, it, notOpenDelay); err != nil {
			h.set.Plugin.Log.Warn("channel: message not given back", "item", it.ID, "err", err.Error())
		}
		return
	}
	key := claimKey{it.ID, it.ClaimToken}
	h.atWork.Store(key, &work{item: it, stop: cancel})
	defer h.atWork.Delete(key)

	produced, err := h.process(ctx, &it)
	if ctx.Err() != nil {
		return
	}
	asked := askedOf(it)
	if it.Direction == cq.Inbound && asked == nil {
		h.heard(ctx, it)
	}
	switch {
	case errors.Is(err, errHeld):
		return
	case err == nil:
		err = h.queue.Finish(ctx, it, produced...)
	case channel.IsRetryable(err) && it.Attempts < h.set.MaxAttempts:
		err = h.queue.Retry(ctx, it, retryDelay(err, it.Attempts), err.Error())
	default:
		h.set.Plugin.Log.Error("channel: gave up on a message", "instance", it.Instance, "item", it.ID, "direction", string(it.Direction), "attempts", it.Attempts, "err", err.Error())
		var apology []cq.NewItem
		if it.Direction == cq.Inbound {
			spec, _, _ := h.instance(it.Instance)
			// The person did not ask for an asked turn: only the app hears that it failed.
			if asked == nil && !strings.HasSuffix(it.Chat, humanLane) {
				apology = h.replies(it, 0, spec.Texts.withDefaults().Failed)
			}
			apology = append(apology, h.turnFailed(spec, it, err)...)
		}
		if it.Direction == cq.Outbound {
			apology = h.sent(it, err)
		}
		err = h.queue.Fail(ctx, it, err.Error(), apology...)
	}
	if err != nil {
		h.set.Plugin.Log.Warn("channel: message not recorded", "item", it.ID, "err", err.Error())
	}
	if it.Direction == cq.Inbound {
		h.nudge(cq.Outbound)
	}
	if spec, _, _ := h.instance(it.Instance); it.Direction != cq.Event && spec.Events.URL != "" {
		h.nudge(cq.Event)
	}
}

// process does the work of an item. A panic is an error like another, and an item whose workers keep dying is not
// tried forever: either would block its chat.
func (h *Host) process(ctx context.Context, it *cq.Item) (produced []cq.NewItem, err error) {
	defer safego.RecoverErr("channel.item", &err)
	if it.Attempts > h.set.MaxAttempts {
		return nil, fmt.Errorf("no worker finished it in %d attempts", h.set.MaxAttempts)
	}
	switch it.Direction {
	case cq.Event:
		return nil, h.tellApp(ctx, *it)
	case cq.Outbound:
		if err := h.deliver(ctx, it); err != nil {
			return nil, err
		}
		return h.sent(*it, nil), nil
	}
	return h.answer(ctx, *it)
}

func retryDelay(err error, attempts int) time.Duration {
	var e *channel.Error
	if errors.As(err, &e) && e.RetryAfter > 0 {
		return e.RetryAfter
	}
	return min(time.Second<<min(attempts, 10), 5*time.Minute)
}

func (h *Host) answer(ctx context.Context, it cq.Item) ([]cq.NewItem, error) {
	var ev channel.Event
	if err := json.Unmarshal(it.Payload, &ev); err != nil {
		return nil, err
	}
	spec, plugin, ok := h.instance(it.Instance)
	if !ok {
		return nil, channel.Temporary(0, "instance %s is not open here", it.Instance)
	}
	if ev.Type == channel.EventStatus {
		return h.undelivered(ctx, it, ev.Status)
	}
	if ev.Type == channel.EventHuman {
		return h.humanWrote(ctx, spec, it, ev)
	}
	texts := spec.Texts.withDefaults()
	// Groups need their own rules on whose rights a tool runs with (RFC 0004, open questions).
	if ev.Chat.Kind == channel.ChatGroup {
		return h.replies(it, 0, texts.Group), nil
	}
	if it.Link != nil && it.Link.PausedUntil.After(time.Now()) {
		return nil, h.keepForLater(ctx, it, ev)
	}
	caps, err := plugin.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	resolver := spec.Users.Mode == UsersResolver
	if resolver {
		// The app's server decides on a whole batch, not on each of its messages.
		if ev, err = h.gather(ctx, spec, it, ev); err != nil {
			return nil, err
		}
	}
	verdict, err := h.identify(ctx, spec, it, ev)
	if err != nil {
		return nil, err
	}
	if verdict.Moved {
		it.Link = nil
	}
	if verdict.Person == nil {
		out := h.replies(it, caps.Text.MaxLength, verdict.Replies...)
		if verdict.Linked {
			out = append(out, h.linked(spec, it)...)
		}
		return out, nil
	}
	person := *verdict.Person
	asked := askedOf(it)
	if asked != nil {
		asked.joins(&person)
	}
	if person.App != "" {
		spec.App = person.App
	}
	if spec.isStop(ev) {
		// What the person sent before is given up too: the turn at work, and the messages that wait behind it.
		dropped, err := h.queue.Drop(ctx, ev.Chat.ID, it)
		if err != nil {
			return nil, channel.Temporary(0, "the messages that wait could not be stopped")
		}
		if err := h.cancel(ctx, spec.ID, person, openAskOf(it.Link), dropped); err != nil {
			return nil, err
		}
		return h.replies(it, caps.Text.MaxLength, texts.Stopped), nil
	}
	if caps.Typing {
		stop := h.typing(ctx, plugin, it.Instance, channel.Target{ChatID: ev.Chat.ID, ReplyTo: ev.ID}, caps.TypingSeconds)
		defer stop()
	}
	if !resolver {
		if ev, err = h.gather(ctx, spec, it, ev); err != nil {
			return nil, err
		}
	}
	var limit int64
	if caps.Files != nil {
		limit = caps.Files.MaxBytes
	}
	text, files, err := h.read(ctx, spec, plugin, limit, person, person.reads(ev))
	if err != nil {
		return nil, err
	}
	if person.Append != "" {
		text = strings.TrimLeft(text+"\n"+person.Append, "\n")
	}
	if text == "" && len(files) == 0 && ev.Type != channel.EventChoice {
		return nil, nil
	}
	open := openAskOf(it.Link)
	turn := Turn{Instance: spec.ID, App: spec.App, Person: person, MessageID: fmt.Sprintf("channel-%d", it.ID), Text: text, Files: files, Texts: texts, LastOnly: spec.LastOnly, Asked: asked != nil}
	reply, err := Answer{}, errNoDecision
	apart, placed := "", placeOf(it)
	if placed == "" && open != nil {
		placed = open.Conversation
	}
	switch {
	case asked != nil && asked.New:
		reply, err = h.askApart(ctx, it, asked, turn)
		apart = asked.Conversation
	case asked != nil:
	case placed != "":
		turn.Person.Conversation = placed
		if reply, err = h.answerApart(ctx, it, ev, open, turn); errors.Is(err, errNoDecision) {
			turn.Person.Conversation = person.Conversation
		} else {
			apart = placed
		}
	default:
		reply, err = h.decide(ctx, ev, open, turn)
	}
	if errors.Is(err, errNoDecision) {
		var told []byte
		if it.Link != nil {
			told = it.Link.Told
		}
		if asked != nil {
			told = nil // it is for the person's next message
		}
		turn.Text = withTold(told, turn.Text)
		if reply, err = h.turn(ctx, spec, ev, turn); err == nil && len(told) > 0 {
			if err := h.people.ClearTold(ctx, spec.ID, ev.Sender.ID, told); err != nil {
				h.set.Plugin.Log.Warn("channel: the agent will read again what the app told", "instance", spec.ID, "err", err.Error())
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if asked != nil {
		reply.Asks = slices.DeleteFunc(reply.Asks, func(a Ask) bool { return a.Ended })
	}
	var asks []cq.NewItem
	// The ask that the person already had stays theirs when the app's turn asks nothing.
	if asked == nil || len(reply.Asks) > 0 {
		if asks, err = h.showAsk(ctx, it, ev.Sender.ID, caps, open, apart, reply.Asks, texts); err != nil {
			return nil, err
		}
	}
	turned := h.turnEnded(spec, it, turn.Person.UserID, text, reply)
	if asked == nil && reply.Text == "" && len(reply.Files) == 0 && len(reply.Asks) == 0 {
		reply.Text = texts.NoAnswer
	}
	out := append(h.replies(it, caps.Text.MaxLength, reply.Text), h.fileReplies(it, reply)...)
	out = append(out, asks...)
	if asked != nil {
		out = asked.marks(out)
	}
	if apart != "" {
		wrote := text
		if asked != nil {
			wrote = ""
		} else if ev.Type == channel.EventChoice {
			wrote = open.labelOf(ev.Choice)
		}
		if err := h.tellApart(ctx, cq.Link{Instance: spec.ID, Sender: ev.Sender.ID, UserID: person.UserID}, wrote, reply, out); err != nil {
			return nil, err
		}
	}
	return append(out, turned...), nil
}

// cancel stops the turns of a person: in their conversation, in the one that waits for them, and in those that were
// at work apart.
func (h *Host) cancel(ctx context.Context, instance string, person Person, open *openAsk, dropped []cq.Item) error {
	conversations := []string{person.Conversation}
	if open != nil {
		conversations = append(conversations, open.Conversation)
	}
	for _, it := range dropped {
		conversations = append(conversations, placeOf(it))
	}
	slices.Sort(conversations)
	var failed error
	for _, id := range slices.Compact(conversations) {
		if id == "" {
			continue
		}
		person.Conversation = id
		if err := h.runtime.Cancel(ctx, instance, person); err != nil && !errors.Is(err, ErrNoConversation) {
			failed = err
		}
	}
	return failed
}

// reads returns the event with the parts the agent is given.
func (p Person) reads(ev channel.Event) channel.Event {
	if p.Text == "" && !p.NoFiles {
		return ev
	}
	var parts []channel.Part
	if p.Text != "" {
		parts = append(parts, channel.Part{Type: channel.PartText, Text: p.Text})
	}
	for _, part := range ev.Parts {
		words := part.Type == channel.PartText || part.Type == channel.PartAudio
		if words && p.Text != "" {
			continue
		}
		if !words {
			if p.NoFiles {
				if part.Text == "" || p.Text != "" {
					continue
				}
				part = channel.Part{Type: channel.PartText, Text: part.Text}
			} else if p.Text != "" {
				part.Text = ""
			}
		}
		parts = append(parts, part)
	}
	ev.Parts = parts
	return ev
}

func (h *Host) identify(ctx context.Context, spec InstanceSpec, it cq.Item, ev channel.Event) (Verdict, error) {
	if spec.Users.Mode == UsersResolver {
		return h.resolve(ctx, spec, it, ev)
	}
	return h.people.Identify(ctx, spec, ev, it.Link)
}

var errNoDecision = errors.New("the message decides nothing")

// decide handles a message that answers the open ask: a button, or words when they do.
func (h *Host) decide(ctx context.Context, ev channel.Event, open *openAsk, turn Turn) (Answer, error) {
	button := ev.Type == channel.EventChoice
	var d *Decision
	switch {
	case open == nil:
	case button:
		d = open.pressed(ev.Choice)
	case len(turn.Files) == 0:
		d = open.typed(turn.Text)
	}
	if d == nil && !button {
		return Answer{}, errNoDecision
	}
	if d != nil {
		answer, err := h.runtime.Decide(ctx, turn, open.Ask.ID, *d)
		switch {
		case errors.Is(err, ErrAskClosed) && !button:
			return Answer{}, errNoDecision // it is an ordinary message now
		case !errors.Is(err, ErrAskClosed):
			return answer, err
		}
	}
	closed := Answer{Text: turn.Texts.AskClosed}
	if d == nil && open != nil {
		closed.Asks = []Ask{open.Ask} // an older button: the open ask is shown again
	}
	return closed, nil
}

func (h *Host) turn(ctx context.Context, spec InstanceSpec, ev channel.Event, turn Turn) (Answer, error) {
	if turn.Person.Conversation != "" {
		reply, err := h.runtime.Run(ctx, turn)
		if !errors.Is(err, ErrNoConversation) {
			return reply, err
		}
	}
	conversation, err := h.runtime.Open(ctx, turn.Instance, turn.App, turn.Person)
	if err != nil {
		return Answer{}, err
	}
	// Kept before the turn: a retry must find the conversation where the message already is.
	turn.Person.Conversation = conversation
	if err := h.people.KeepConversation(ctx, spec, ev.Sender.ID, ev.Chat.ID, turn.Person); err != nil {
		return Answer{}, channel.Temporary(0, "the conversation could not be kept")
	}
	return h.runtime.Run(ctx, turn)
}

func messageText(ev channel.Event) string {
	var text string
	for _, p := range ev.Parts {
		if p.Type == channel.PartText && p.Text != "" {
			if text != "" {
				text += "\n"
			}
			text += p.Text
		}
	}
	return text
}

func (h *Host) typing(ctx context.Context, plugin *Supervisor, instance string, to channel.Target, lasts int) func() {
	every := 5 * time.Second
	if lasts > 0 {
		// A little before it goes out.
		every = time.Duration(lasts) * time.Second * 4 / 5
	}
	ctx, cancel := context.WithCancel(ctx)
	safego.Go("channel.typing", func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			_ = plugin.Call(ctx, channel.MethodTyping, channel.TypingParams{Instance: instance, Target: to}, nil)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	return cancel
}

type outbound struct {
	Target  channel.Target  `json:"target"`
	Message channel.Message `json:"message"`
	// File is read from the runtime when the message goes out.
	File *heldFile `json:"file,omitempty"`
	// ID is the app's id of a message it sends.
	ID string `json:"id,omitempty"`
	// Parts is on the first message of a text the app sends: how many messages carry it.
	Parts int `json:"parts,omitempty"`
	// Template is sent in its place, once for all the parts, when the platform takes no free message.
	Template *channel.Template `json:"template,omitempty"`
}

// replies are the messages that answer an inbound item. Their keys depend on the item only.
func (h *Host) replies(it cq.Item, limit int, texts ...string) []cq.NewItem {
	var out []channel.Message
	for _, text := range texts {
		out = append(out, splitMessages(text, limit)...)
	}
	return h.messages(it, "text", out...)
}

func (h *Host) deliver(ctx context.Context, it *cq.Item) error {
	var out outbound
	if err := json.Unmarshal(it.Payload, &out); err != nil {
		return err
	}
	_, plugin, ok := h.instance(it.Instance)
	if !ok {
		return channel.Temporary(0, "instance %s is not open here", it.Instance)
	}
	send := func(m channel.Message, key string) error {
		var sent channel.SendResult
		err := plugin.Call(ctx, channel.MethodSend, channel.SendParams{Instance: it.Instance, Target: out.Target, Message: m, IdempotencyKey: key}, &sent)
		it.MessageID = sent.MessageID
		return err
	}
	if out.ID != "" && out.Message.Type != channel.MessageTemplate {
		caps, err := plugin.Capabilities(ctx)
		if err != nil {
			return err
		}
		if since, closed := closedFor(caps, it.Link); closed {
			return h.hold(ctx, it, out, since, send)
		}
	}
	if out.File == nil {
		return send(out.Message, it.Key)
	}
	return h.deliverFile(ctx, *it, plugin, *out.File, send)
}
