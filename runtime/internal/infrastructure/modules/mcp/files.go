package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
)

// maxFilesBytes bounds the files of one result. It is the limit of an uploaded file, and leaves room for the encoding in
// the message a worker answers with.
const maxFilesBytes = 32 << 20

func forUser(a *mcpsdk.Annotations) bool {
	return a != nil && slices.Contains(a.Audience, "user")
}

// onlyForUser says whether the model is left out: it is told that the file exists, and does not read it.
func onlyForUser(a *mcpsdk.Annotations) bool {
	return forUser(a) && !slices.Contains(a.Audience, "assistant")
}

// given is what the model is told about a file meant for the user.
type given struct {
	Name  string `json:"name"`
	MIME  string `json:"mimeType,omitempty"`
	Size  int    `json:"size,omitempty"`
	State string `json:"state"`
}

// userFiles takes out of a result the resources whose audience is the user.
func userFiles(ctx context.Context, res *mcpsdk.CallToolResult, read func(context.Context, string) (*mcpsdk.ReadResourceResult, error)) ([]tool.File, []given) {
	if res == nil || res.IsError {
		return nil, nil
	}
	var files []tool.File
	var told []given
	room := maxFilesBytes
	add := func(f tool.File, err error) {
		if err == nil && len(f.Bytes) == 0 {
			err = errors.New("it is empty")
		}
		if err == nil && len(f.Bytes) > room {
			err = fmt.Errorf("the files of a result are limited to %d MB", maxFilesBytes>>20)
		}
		if err != nil {
			told = append(told, given{Name: f.Name, State: "not given to the user: " + err.Error()})
			return
		}
		room -= len(f.Bytes)
		files = append(files, f)
		told = append(told, given{Name: f.Name, MIME: f.MIME, Size: len(f.Bytes), State: "given to the user with your reply"})
	}
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcpsdk.EmbeddedResource:
			if forUser(v.Annotations) && v.Resource != nil {
				add(tool.File{Name: resourceName("", v.Resource.URI), MIME: v.Resource.MIMEType, Bytes: resourceBytes(v.Resource)}, nil)
			}
		case *mcpsdk.ResourceLink:
			if forUser(v.Annotations) {
				f, err := readLink(ctx, v, room, read)
				add(f, err)
			}
		}
	}
	return files, told
}

func readLink(ctx context.Context, link *mcpsdk.ResourceLink, room int, read func(context.Context, string) (*mcpsdk.ReadResourceResult, error)) (tool.File, error) {
	f := tool.File{Name: resourceName(link.Name, link.URI), MIME: link.MIMEType}
	if u, err := url.Parse(link.URI); err == nil && (u.Scheme == "https" || u.Scheme == "http") {
		body, mime, err := download(ctx, link.URI, room)
		if f.MIME == "" {
			f.MIME = mime
		}
		f.Bytes = body
		return f, err
	}
	res, err := read(ctx, link.URI)
	if err != nil {
		return f, errors.New("the server did not return it")
	}
	for _, c := range res.Contents {
		if c == nil {
			continue
		}
		if f.MIME == "" {
			f.MIME = c.MIMEType
		}
		f.Bytes = resourceBytes(c)
		break
	}
	return f, nil
}

// download reads a public address. The address comes from the server, so private ones are refused, and its credentials
// are not sent.
func download(ctx context.Context, address string, room int) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, "", errors.New("its address is not valid")
	}
	resp, err := safehttp.Client(time.Minute, false, nil).Do(req)
	if err != nil {
		return nil, "", errors.New("its address does not answer")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("its address answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(room)+1))
	if err != nil {
		return nil, "", errors.New("its download was cut")
	}
	return body, resp.Header.Get("Content-Type"), nil
}

func resourceBytes(c *mcpsdk.ResourceContents) []byte {
	if len(c.Blob) > 0 {
		return c.Blob
	}
	return []byte(c.Text)
}

func resourceName(name, uri string) string {
	if name = strings.TrimSpace(name); name != "" {
		return path.Base(name)
	}
	if u, err := url.Parse(uri); err == nil {
		if base := path.Base(u.Path); base != "." && base != "/" {
			return base
		}
		if u.Host != "" && u.Scheme != "https" && u.Scheme != "http" {
			return u.Host // office://contract.pdf
		}
	}
	return "file"
}
