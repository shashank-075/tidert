package server

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

const (
	v1FileMaxBytes   = 32 << 20
	v1MaxAttachments = 10
)

type v1Attachment struct {
	Hash string `json:"hash"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
	Name string `json:"name"`
}

func (d *Daemon) v1UploadFile(w http.ResponseWriter, r *http.Request) {
	if d.blobStore == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "files_unavailable", Message: "file storage is not available"})
		return
	}
	rawCT := strings.TrimSpace(r.Header.Get("Content-Type"))
	mime := strings.TrimSpace(strings.Split(rawCT, ";")[0])
	name := r.URL.Query().Get("name")
	if strings.HasPrefix(strings.ToLower(mime), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, int64(v1FileMaxBytes)+(1<<20))
		if err := r.ParseMultipartForm(v1FileMaxBytes); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "file_refused", Message: "the file is empty or larger than 32 MB"})
			return
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			v1Invalid(w, r, "file", "multipart form field file is required")
			return
		}
		defer file.Close()
		partMime := strings.TrimSpace(strings.Split(hdr.Header.Get("Content-Type"), ";")[0])
		if partMime == "" {
			partMime = "application/octet-stream"
		}
		if name == "" {
			name = hdr.Filename
		}
		ref, err := d.blobStore.Put(r.Context(), partMime, http.MaxBytesReader(w, file, v1FileMaxBytes))
		if err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "file_refused", Message: "the file is empty or larger than 32 MB"})
			return
		}
		if ref.Size == 0 {
			v1Invalid(w, r, "file", "the file is empty")
			return
		}
		d.v1GrantUpload(r.Context(), ref.Hash, v1UploadOwners(v1PrincipalOf(r.Context()))...)
		v1OK(w, http.StatusCreated, v1Attachment{Hash: ref.Hash, Mime: ref.Mime, Size: ref.Size, Name: v1FileName(name)})
		return
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	ref, err := d.blobStore.Put(r.Context(), mime, http.MaxBytesReader(w, r.Body, v1FileMaxBytes))
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "file_refused", Message: "the file is empty or larger than 32 MB"})
		return
	}
	if ref.Size == 0 {
		v1Invalid(w, r, "body", "the file is empty")
		return
	}
	d.v1GrantUpload(r.Context(), ref.Hash, v1UploadOwners(v1PrincipalOf(r.Context()))...)
	v1OK(w, http.StatusCreated, v1Attachment{Hash: ref.Hash, Mime: ref.Mime, Size: ref.Size, Name: v1FileName(name)})
}

func v1FileName(name string) string {
	name = strings.Map(func(c rune) rune {
		if c < 0x20 || c == '/' || c == '\\' {
			return -1
		}
		return c
	}, strings.TrimSpace(name))
	if len(name) > 200 {
		name = name[:200]
	}
	return name
}

func (d *Daemon) v1Attachments(w http.ResponseWriter, r *http.Request, in []v1Attachment) ([]sessionstore.BlobRef, bool) {
	if len(in) == 0 {
		return nil, true
	}
	if len(in) > v1MaxAttachments {
		v1Invalid(w, r, "attachments", "at most 10 files per message")
		return nil, false
	}
	if d.blobStore == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "files_unavailable", Message: "file storage is not available"})
		return nil, false
	}
	out := make([]sessionstore.BlobRef, 0, len(in))
	for _, a := range in {
		if !isHexHash(a.Hash) {
			v1Invalid(w, r, "attachments", "each file needs the hash POST /v1/files returned")
			return nil, false
		}
		size, err := d.blobStore.Size(r.Context(), a.Hash)
		if err != nil || !d.v1UploadAllowed(r.Context(), a.Hash, v1UploadOwners(v1PrincipalOf(r.Context()))...) {
			v1Invalid(w, r, "attachments", "no file with hash "+a.Hash+": upload it with POST /v1/files first")
			return nil, false
		}
		mime := strings.TrimSpace(a.Mime)
		if mime == "" {
			mime = d.v1SniffMime(r.Context(), a.Hash)
		}
		out = append(out, sessionstore.BlobRef{Hash: a.Hash, Mime: mime, Size: size, Name: v1FileName(a.Name)})
	}
	return out, true
}

func (d *Daemon) v1SniffMime(ctx context.Context, hash string) string {
	rc, err := d.blobStore.Get(ctx, hash)
	if err != nil {
		return "application/octet-stream"
	}
	defer rc.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(rc, head)
	mime, _, _ := strings.Cut(http.DetectContentType(head[:n]), ";")
	return strings.TrimSpace(mime)
}
