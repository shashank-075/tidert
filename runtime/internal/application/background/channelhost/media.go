package channelhost

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// maxFiles is how many files the runtime takes with one message.
const maxFiles = 10

// Attachment is a file the runtime holds for a person.
type Attachment struct {
	Hash string `json:"hash"`
	MIME string `json:"mime"`
	Size int64  `json:"size"`
	Name string `json:"name"`
	// Grant lets the host read a file the app gave for a message. Without it the file is one of the conversation's.
	Grant string `json:"grant,omitempty"`
}

// read turns the parts of a message into the text and the files of a turn. A voice note becomes its transcription. A part
// that cannot be read is said in the text, so the agent can tell the person instead of ignoring it.
func (h *Host) read(ctx context.Context, spec InstanceSpec, plugin *Supervisor, limit int64, person Person, ev channel.Event) (string, []Attachment, error) {
	var texts []string
	var files []Attachment
	var dir string
	defer func() {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
	}()
	for i, p := range ev.Parts {
		if p.Text != "" {
			texts = append(texts, p.Text)
		}
		if p.Type == channel.PartText || p.Ref == "" {
			continue
		}
		if (limit > 0 && p.Size > limit) || (p.Type != channel.PartAudio && len(files) == maxFiles) {
			texts = append(texts, unread(p))
			continue
		}
		if dir == "" {
			var err error
			if dir, err = os.MkdirTemp("", "channel-media-"); err != nil {
				return "", nil, channel.Temporary(0, "no room for a received file: %v", err)
			}
		}
		text, file, err := h.readPart(ctx, spec, plugin, limit, person, p, filepath.Join(dir, strconv.Itoa(i)))
		switch {
		case channel.IsRetryable(err) || ctx.Err() != nil:
			return "", nil, err
		case err != nil:
			h.set.Plugin.Log.Warn("channel: a received file could not be read", "instance", spec.ID, "type", p.Type, "err", err.Error())
			texts = append(texts, unread(p))
		case file != nil:
			files = append(files, *file)
		default:
			texts = append(texts, text)
		}
	}
	if len(texts) == 0 && len(files) > 0 {
		names := make([]string, len(files))
		for i, f := range files {
			if names[i] = f.Name; f.Name == "" {
				names[i] = "a file"
			}
		}
		texts = append(texts, "[The person sent "+strings.Join(names, ", ")+" without a message.]")
	}
	return strings.Join(texts, "\n"), files, nil
}

func (h *Host) readPart(ctx context.Context, spec InstanceSpec, plugin *Supervisor, limit int64, person Person, p channel.Part, path string) (string, *Attachment, error) {
	var media channel.Media
	if err := plugin.Call(ctx, channel.MethodMediaFetch, channel.MediaFetchParams{Instance: spec.ID, Ref: p.Ref, MaxBytes: limit, Path: path}, &media); err != nil {
		return "", nil, err
	}
	name, mime := p.Name, p.MIME
	if name == "" {
		name = media.Name
	}
	if mime == "" {
		mime = media.MIME
	}
	if p.Type == channel.PartAudio {
		said, err := h.runtime.Transcribe(ctx, spec.ID, spec.App, person, path, name, mime)
		if err != nil {
			return "", nil, err
		}
		return "[Voice note] " + said, nil, nil
	}
	file, err := h.runtime.Upload(ctx, spec.ID, person, path, name, mime)
	if err != nil {
		return "", nil, err
	}
	return "", &file, nil
}

func unread(p channel.Part) string {
	what := map[channel.PartType]string{channel.PartAudio: "a voice note", channel.PartImage: "an image"}[p.Type]
	if what == "" {
		what = "a file"
	}
	if p.Name != "" {
		what += " (" + p.Name + ")"
	}
	return "[The person sent " + what + " that could not be read.]"
}

// heldFile is a file the runtime keeps in a conversation.
type heldFile struct {
	Attachment
	User         string `json:"user"`
	App          string `json:"app,omitempty"`
	Sender       string `json:"sender,omitempty"`
	Conversation string `json:"conversation"`
}

func (h *Host) fileReplies(it cq.Item, a Answer) []cq.NewItem {
	chat := chatOf(it)
	var out []cq.NewItem
	for i, f := range a.Files {
		payload, err := json.Marshal(outbound{Target: channel.Target{ChatID: chat}, Message: channel.Message{Type: channel.MessageFile}, File: &heldFile{Attachment: f, User: a.User, Conversation: a.Conversation, App: a.App, Sender: a.Sender}})
		if err != nil {
			continue
		}
		out = append(out, cq.NewItem{Direction: cq.Outbound, Instance: it.Instance, Chat: chat, Sender: it.Sender, Key: fmt.Sprintf("reply:%d:file:%d", it.ID, i), Payload: payload})
	}
	return out
}

// deliverFile sends a file, or tells the person that it could not be sent.
func (h *Host) deliverFile(ctx context.Context, it cq.Item, plugin *Supervisor, f heldFile, send func(channel.Message, string) error) error {
	err := func() error {
		caps, err := plugin.Capabilities(ctx)
		if err != nil {
			return err
		}
		if caps.Files == nil {
			return channel.Errorf(channel.CodeUnsupported, "this channel sends no file")
		}
		if limit := caps.Files.MaxBytes; limit > 0 && f.Size > limit {
			return channel.Errorf(channel.CodeUnsupported, "the file is larger than %d bytes", limit)
		}
		dir, err := os.MkdirTemp("", "channel-media-")
		if err != nil {
			return channel.Temporary(0, "no room for a file to send: %v", err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		path := filepath.Join(dir, "file")
		person := Person{UserID: f.User, Conversation: f.Conversation, App: f.App, Sender: f.Sender}
		if f.Grant == "" {
			if person.Token, err = h.Renew(ctx, it.Instance, person); err != nil {
				return err
			}
		}
		if err := h.runtime.Download(ctx, it.Instance, person, f.Attachment, path); err != nil {
			return err
		}
		return send(channel.Message{Type: channel.MessageFile, File: &channel.OutboundFile{Path: path, Name: f.Name, MIME: f.MIME}}, it.Key)
	}()
	// The app learns that its own file was not sent. The person did not ask for it.
	if err == nil || ctx.Err() != nil || f.Grant != "" || (channel.IsRetryable(err) && it.Attempts < h.set.MaxAttempts) {
		return err
	}
	spec, _, _ := h.instance(it.Instance)
	h.set.Plugin.Log.Error("channel: a file could not be sent", "instance", it.Instance, "item", it.ID, "err", err.Error())
	return send(channel.Message{Type: channel.MessageText, Text: strings.ReplaceAll(spec.Texts.withDefaults().FileFailed, "%s", f.Name)}, it.Key+":failed")
}
