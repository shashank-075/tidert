package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tidert/tidert/runtime/pkg/harness/attachments"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func agentCanReadFiles(agent *schema.Agent) bool {
	if agent == nil {
		return false
	}
	for _, m := range agent.Modules {
		if m.ID != "filesystem" {
			continue
		}
		if len(m.Tools) == 0 {
			return true
		}
		for _, t := range m.Tools {
			if t == "read" {
				return true
			}
		}
	}
	return false
}

func latestUserAttachments(snap sessionstore.SessionSnapshot) []sessionstore.BlobRef {
	for i := len(snap.Messages) - 1; i >= 0; i-- {
		if snap.Messages[i].Role == "user" {
			return snap.Messages[i].Attachments
		}
	}
	return nil
}

// attachmentDescriptions lists the files the user attached across the WHOLE
// conversation (not just the latest message), so a file attached in an earlier
// turn stays usable — the files persist in the workdir across turns and the
// workdir is shared by every agent in the session. It lists only the user's
// actual attachment refs (never a raw directory scan), so a coding agent's
// project files or files an agent wrote are never mislabelled as attachments;
// each is confirmed present on disk before being advertised. No attachments →
// empty, so nothing changes for sessions that never attach a file.
func attachmentDescriptions(snap sessionstore.SessionSnapshot) []string {
	wd := strings.TrimSpace(snap.Workdir)
	if wd == "" {
		return nil
	}
	seen := map[string]struct{}{}
	names := attachments.Names(snap)
	var out []string
	for _, msg := range snap.Messages {
		if msg.Role != "user" {
			continue
		}
		for _, a := range msg.Attachments {
			name := names[a.Hash]
			if _, dup := seen[name]; dup {
				continue
			}
			fi, err := os.Stat(filepath.Join(wd, attachments.Dir, name))
			if err != nil || fi.IsDir() {
				continue
			}
			seen[name] = struct{}{}
			rel := filepath.ToSlash(filepath.Join(attachments.Dir, name))
			var meta []string
			if a.Mime != "" {
				meta = append(meta, a.Mime)
			}
			if a.Size > 0 {
				meta = append(meta, humanSize(a.Size))
			}
			if len(meta) > 0 {
				rel += " (" + strings.Join(meta, ", ") + ")"
			}
			if sub := attachments.UnzipDirFor(filepath.Join(wd, attachments.Dir, name)); sub != "" {
				if st, err := os.Stat(filepath.Join(wd, attachments.Dir, sub)); err == nil && st.IsDir() {
					rel += " — already unpacked into " + filepath.ToSlash(filepath.Join(attachments.Dir, sub)) + "/, read the files there"
				}
			}
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func (e *Engine) materializeAttachments(ctx context.Context, snap sessionstore.SessionSnapshot) {
	attachments.Materialize(ctx, e.Blobs, snap)
}

// keepRecentImages leaves the max most recent photos the user sent; an older
// one is replaced by a line naming its file in attachments/, where it always
// is, so the agent opens it again with its tools when it needs it and old
// photos stop travelling with every call. max <= 0 keeps them all.
func keepRecentImages(msgs []sessionstore.Message, max int, names map[string]string, inWorkdir bool) []sessionstore.Message {
	if max <= 0 {
		return msgs
	}
	isImage := func(mime string) bool { return strings.HasPrefix(mime, "image/") }
	where := func(a sessionstore.BlobRef) string {
		name := names[a.Hash]
		if name == "" {
			name = attachments.SafeName(a)
		}
		if !inWorkdir {
			return name
		}
		return filepath.ToSlash(filepath.Join(attachments.Dir, name))
	}
	out := msgs
	copied := false
	kept := 0
	verdict := map[string]bool{}
	keep := func(a sessionstore.BlobRef) bool {
		if v, ok := verdict[a.Hash]; ok && a.Hash != "" {
			return v
		}
		v := kept < max
		if v {
			kept++
		}
		if a.Hash != "" {
			verdict[a.Hash] = v
		}
		return v
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != "user" {
			continue
		}
		var gone []string
		noted := map[string]bool{}
		drop := func(a sessionstore.BlobRef) {
			w := where(a)
			if !noted[w] {
				noted[w] = true
				gone = append([]string{w}, gone...)
			}
		}
		var atts []sessionstore.BlobRef
		for j := len(m.Attachments) - 1; j >= 0; j-- {
			a := m.Attachments[j]
			if isImage(a.Mime) && !keep(a) {
				drop(a)
				continue
			}
			atts = append([]sessionstore.BlobRef{a}, atts...)
		}
		var parts []sessionstore.MessagePart
		for j := len(m.Parts) - 1; j >= 0; j-- {
			p := m.Parts[j]
			if p.Blob != nil && p.Type == sessionstore.PartTypeImage && !keep(*p.Blob) {
				drop(*p.Blob)
				continue
			}
			parts = append([]sessionstore.MessagePart{p}, parts...)
		}
		if len(gone) == 0 {
			continue
		}
		if !copied {
			out = append([]sessionstore.Message(nil), msgs...)
			copied = true
		}
		note := "[earlier photos, not shown again: " + strings.Join(gone, ", ") + "; open one with your image tools to see it again]"
		if !inWorkdir {
			note = "[earlier photos, not shown again: " + strings.Join(gone, ", ") + "; ask the user to send one again if you need to see it]"
		}
		m.Attachments = atts
		if len(m.Parts) > 0 {
			m.Parts = append(parts, sessionstore.MessagePart{Type: sessionstore.PartTypeText, Text: note})
		} else {
			m.Content = strings.TrimSpace(m.Content + "\n" + note)
		}
		out[i] = m
	}
	return out
}
