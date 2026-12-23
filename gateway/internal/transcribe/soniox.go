package transcribe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/safego"
)

// SonioxDialect is the gateway_providers.compat value of Soniox.
const SonioxDialect = "soniox"

const (
	sonioxBaseURL     = "https://api.soniox.com/v1"
	sonioxFirstPoll   = 200 * time.Millisecond
	sonioxSlowestPoll = time.Second
	sonioxDeadline    = 120 * time.Second
	sonioxCleanup     = 15 * time.Second
	sonioxMaxAnswer   = 32 << 20
)

// SonioxRequest is one recording to transcribe.
type SonioxRequest struct {
	Audio    []byte
	Filename string
	Model    string
	// Languages are the languages the speaker may use; none means detect.
	Languages []string
	// Prompt describes the recording; Terms are names and words to spell right.
	Prompt string
	Terms  []string
}

// Soniox transcribes through Soniox's file API, which works in steps: upload, start, wait, read. It returns the
// shape of OpenAI's verbose_json, with the duration Soniox measured, and the HTTP status to answer on an error.
// The recording and its transcript are deleted at Soniox afterwards, whatever the outcome.
func Soniox(ctx context.Context, client *http.Client, cred *credentials.Resolved, in SonioxRequest) ([]byte, int, error) {
	if client == nil {
		client = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, sonioxDeadline)
	defer cancel()
	s := soniox{client: client, base: sonioxBaseURL}
	if cred != nil {
		s.key, s.headers = cred.APIKey, cred.DispatchHeader
		if cred.BaseURL != "" {
			s.base = strings.TrimRight(cred.BaseURL, "/")
			if !strings.HasSuffix(s.base, "/v1") {
				s.base += "/v1"
			}
		}
	}

	var made []string
	defer func() {
		if len(made) > 0 {
			safego.Go("transcribe.soniox_cleanup", func() { s.remove(made) })
		}
	}()

	fileID, err := s.upload(ctx, in.Audio, in.Filename)
	if err != nil {
		return nil, sonioxStatus(err), err
	}
	made = append(made, "/files/"+url.PathEscape(fileID))

	job, err := s.start(ctx, fileID, in)
	if err != nil {
		return nil, sonioxStatus(err), err
	}
	path := "/transcriptions/" + url.PathEscape(job.ID)
	made = append([]string{path}, made...)

	for wait := sonioxFirstPoll; job.Status != "completed"; wait = min(wait*2, sonioxSlowestPoll) {
		if job.Status == "error" {
			return nil, http.StatusUnprocessableEntity, fmt.Errorf("soniox: %s: %s", job.ErrorType, job.ErrorMessage)
		}
		select {
		case <-ctx.Done():
			return nil, http.StatusGatewayTimeout, fmt.Errorf("soniox: the transcription did not finish: %w", ctx.Err())
		case <-time.After(wait):
		}
		if err := s.call(ctx, http.MethodGet, path, "", nil, &job); err != nil {
			return nil, sonioxStatus(err), err
		}
	}

	var transcript struct {
		Text   string `json:"text"`
		Tokens []struct {
			Text    string  `json:"text"`
			StartMS float64 `json:"start_ms"`
			EndMS   float64 `json:"end_ms"`
		} `json:"tokens"`
	}
	if err := s.call(ctx, http.MethodGet, path+"/transcript", "", nil, &transcript); err != nil {
		return nil, sonioxStatus(err), err
	}

	// A segment ends with a sentence, as subtitles need.
	type segment struct {
		ID    int     `json:"id"`
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Text  string  `json:"text"`
	}
	segments := []segment{}
	open := false
	for _, t := range transcript.Tokens {
		if !open {
			segments = append(segments, segment{ID: len(segments), Start: t.StartMS / 1000})
			open = true
		}
		last := &segments[len(segments)-1]
		last.Text += t.Text
		last.End = t.EndMS / 1000
		if strings.HasSuffix(t.Text, ".") || strings.HasSuffix(t.Text, "?") || strings.HasSuffix(t.Text, "!") {
			open = false
		}
	}
	out, err := json.Marshal(map[string]any{
		"text":     strings.TrimSpace(transcript.Text),
		"duration": job.AudioDurationMS / 1000,
		"segments": segments,
	})
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	return out, http.StatusOK, nil
}

type soniox struct {
	client  *http.Client
	base    string
	key     string
	headers map[string]string
}

type sonioxJob struct {
	ID              string  `json:"id"`
	Status          string  `json:"status"`
	AudioDurationMS float64 `json:"audio_duration_ms"`
	ErrorType       string  `json:"error_type"`
	ErrorMessage    string  `json:"error_message"`
}

type sonioxError struct {
	status int
	body   string
}

func (e *sonioxError) Error() string { return fmt.Sprintf("soniox %d: %s", e.status, e.body) }

// sonioxStatus is what the caller is told: its own mistakes and a full queue as they are, anything about the
// gateway's account as a provider failure.
func sonioxStatus(err error) int {
	var e *sonioxError
	if errors.As(err, &e) {
		switch e.status {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
			return e.status
		}
		return http.StatusBadGateway
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

func (s *soniox) upload(ctx context.Context, audio []byte, filename string) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(audio); err != nil {
		return "", err
	}
	if err := form.Close(); err != nil {
		return "", err
	}
	var file struct {
		ID string `json:"id"`
	}
	if err := s.call(ctx, http.MethodPost, "/files", form.FormDataContentType(), &body, &file); err != nil {
		return "", err
	}
	if file.ID == "" {
		return "", errors.New("soniox: the upload has no id")
	}
	return file.ID, nil
}

func (s *soniox) start(ctx context.Context, fileID string, in SonioxRequest) (sonioxJob, error) {
	ask := map[string]any{"model": in.Model, "file_id": fileID}
	if len(in.Languages) > 0 {
		ask["language_hints"] = in.Languages
	}
	about := map[string]any{}
	if in.Prompt != "" {
		about["text"] = in.Prompt
	}
	if len(in.Terms) > 0 {
		about["terms"] = in.Terms
	}
	if len(about) > 0 {
		ask["context"] = about
	}
	var job sonioxJob
	body, err := json.Marshal(ask)
	if err != nil {
		return job, err
	}
	if err := s.call(ctx, http.MethodPost, "/transcriptions", "application/json", bytes.NewReader(body), &job); err != nil {
		return job, err
	}
	if job.ID == "" {
		return job, errors.New("soniox: the transcription has no id")
	}
	return job, nil
}

func (s *soniox) remove(paths []string) {
	ctx, cancel := context.WithTimeout(context.Background(), sonioxCleanup)
	defer cancel()
	for _, path := range paths {
		_ = s.call(ctx, http.MethodDelete, path, "", nil, nil)
	}
}

func (s *soniox) call(ctx context.Context, method, path, contentType string, body io.Reader, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, body)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if s.key != "" {
		req.Header.Set("Authorization", "Bearer "+s.key)
	}
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, sonioxMaxAnswer))
	if err != nil {
		return err
	}
	if res.StatusCode >= 400 {
		return &sonioxError{status: res.StatusCode, body: truncate(string(raw), 500)}
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("soniox: %s %s: %w", method, path, err)
	}
	return nil
}

// Hints reads what the caller says about the recording. `language` may be repeated or hold a list ("fr,en"), and
// `terms` holds names and words to spell right, repeated or one per line.
func Hints(r *http.Request) (languages, terms []string) {
	if r.MultipartForm == nil {
		return nil, nil
	}
	for _, value := range r.MultipartForm.Value["language"] {
		languages = append(languages, fields(value, ",")...)
	}
	for _, value := range r.MultipartForm.Value["terms"] {
		terms = append(terms, fields(value, "\n")...)
	}
	return languages, terms
}

// OpenAIHints fits the hints in OpenAI's own fields: one language or none, and the terms in the prompt, where it
// reads spellings.
func OpenAIHints(languages, terms []string, prompt string) (language, withTerms string) {
	if len(languages) == 1 {
		language = languages[0]
	}
	if len(terms) > 0 {
		prompt = strings.TrimSpace(prompt + "\n" + strings.Join(terms, ", "))
	}
	return language, prompt
}

func fields(value, separator string) []string {
	var out []string
	for _, f := range strings.Split(value, separator) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
