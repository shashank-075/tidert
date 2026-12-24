package server

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type JWKSConfig struct {
	Issuer          string
	JWKSURL         string
	RefreshInterval time.Duration
	FailureBackoff  time.Duration
	HTTPClient      *http.Client
	Logger          *slog.Logger
}

type JWKS struct {
	cfg    JWKSConfig
	static bool

	current atomic.Pointer[jwksSet]

	mu            sync.Mutex
	resolvedURL   string
	lastFailUnix  atomic.Int64
	lastForceNano atomic.Int64
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	started       atomic.Bool

	refreshes atomic.Uint64
	failures  atomic.Uint64
	missKid   atomic.Uint64
}

type jwksSet struct {
	keysByKID map[string]crypto.PublicKey
	fallback  crypto.PublicKey
	loadedAt  time.Time
	raw       []byte
}

type jwkKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type jwksDoc struct {
	Keys []jwkKey `json:"keys"`
}

type oidcDoc struct {
	JWKSURI string `json:"jwks_uri"`
}

var (
	ErrJWKSNotStarted = errors.New("jwks: not started")
	ErrJWKSEmpty      = errors.New("jwks: empty keyset")
	ErrJWKSKidMissing = errors.New("jwks: kid not found")
	errJWKSNoAddress  = errors.New("jwks: issuer and jwks_url both empty")
)

func NewJWKS(cfg JWKSConfig) *JWKS {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if cfg.RefreshInterval <= 0 {
		cfg.RefreshInterval = 24 * time.Hour
	}
	if cfg.FailureBackoff <= 0 {
		cfg.FailureBackoff = 30 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &JWKS{cfg: cfg}
}

// NewStaticJWKS holds one key known from the start; it fetches nothing.
func NewStaticJWKS(kid string, key crypto.PublicKey) *JWKS {
	j := NewJWKS(JWKSConfig{})
	j.static = true
	j.current.Store(&jwksSet{keysByKID: map[string]crypto.PublicKey{kid: key}, loadedAt: time.Now()})
	return j
}

// Start reads the keys. An issuer that is away does not stop the runtime: its tokens are refused until its keys are
// read, which is tried again in the background, and those of the other issuers work.
func (j *JWKS) Start(ctx context.Context) error {
	if j.static {
		return nil
	}
	if !j.started.CompareAndSwap(false, true) {
		return nil
	}
	j.ctx, j.cancel = context.WithCancel(ctx)
	switch err := j.discoverAndFetch(j.ctx); {
	case errors.Is(err, errJWKSNoAddress):
		j.started.Store(false)
		j.cancel()
		return err
	case err != nil:
		j.cfg.Logger.Error("jwks: the keys of an issuer could not be read; its tokens are refused until they are",
			slog.String("issuer", j.cfg.Issuer), slog.String("err", err.Error()), slog.Duration("retry_in", j.cfg.FailureBackoff))
	}
	j.wg.Add(1)
	safego.Go("server.refreshLoop", func() { j.refreshLoop() })
	return nil
}

func (j *JWKS) Stop(ctx context.Context) error {
	if !j.started.Load() {
		return nil
	}
	j.cancel()
	done := make(chan struct{})
	go func() {
		defer safego.Recover("server.Stop")
		j.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// GetKey returns the signing key with this kid: an *rsa.PublicKey or a P-256
// *ecdsa.PublicKey.
func (j *JWKS) GetKey(kid string) (crypto.PublicKey, error) {
	set := j.current.Load()
	if set == nil {
		if !j.started.Load() || !j.allowForceRefresh() || j.discoverAndFetch(j.ctx) != nil {
			return nil, ErrJWKSNotStarted
		}
		set = j.current.Load()
	}
	if kid != "" {
		if k, ok := set.keysByKID[kid]; ok {
			return k, nil
		}
	}
	if set.fallback != nil && kid == "" {
		return set.fallback, nil
	}
	j.missKid.Add(1)
	if !j.static && j.allowForceRefresh() {
		_ = j.refreshOnce(j.ctx)
		set = j.current.Load()
		if k, ok := set.keysByKID[kid]; ok {
			return k, nil
		}
	}
	if kid == "" && set.fallback != nil {
		return set.fallback, nil
	}
	return nil, ErrJWKSKidMissing
}

func (j *JWKS) KeyCount() int {
	set := j.current.Load()
	if set == nil {
		return 0
	}
	return len(set.keysByKID)
}

type JWKSStats struct {
	Refreshes uint64
	Failures  uint64
	MissKid   uint64
	Keys      int
	LoadedAt  time.Time
}

func (j *JWKS) Stats() JWKSStats {
	set := j.current.Load()
	loadedAt := time.Time{}
	keys := 0
	if set != nil {
		loadedAt = set.loadedAt
		keys = len(set.keysByKID)
	}
	return JWKSStats{
		Refreshes: j.refreshes.Load(),
		Failures:  j.failures.Load(),
		MissKid:   j.missKid.Load(),
		Keys:      keys,
		LoadedAt:  loadedAt,
	}
}

func (j *JWKS) refreshLoop() {
	defer j.wg.Done()
	for {
		wait, read := j.cfg.RefreshInterval, j.refreshOnce
		if j.current.Load() == nil {
			wait, read = j.cfg.FailureBackoff, j.discoverAndFetch
		}
		t := time.NewTimer(wait)
		select {
		case <-t.C:
			safego.Run("server.jwks.refresh", func() { _ = read(j.ctx) })
		case <-j.ctx.Done():
			t.Stop()
			return
		}
	}
}

const (
	jwksMaxResponseBytes = 2 << 20
	jwksForceCooldownMax = 10 * time.Second
)

func (j *JWKS) allowForceRefresh() bool {
	if last := j.lastFailUnix.Load(); last != 0 {
		if time.Since(time.Unix(last, 0)) < j.cfg.FailureBackoff {
			return false
		}
	}
	cooldown := jwksForceCooldownMax
	if j.cfg.FailureBackoff > 0 && j.cfg.FailureBackoff < cooldown {
		cooldown = j.cfg.FailureBackoff
	}
	now := time.Now().UnixNano()
	prev := j.lastForceNano.Load()
	if prev != 0 && time.Duration(now-prev) < cooldown {
		return false
	}
	return j.lastForceNano.CompareAndSwap(prev, now)
}

func (j *JWKS) discoverAndFetch(ctx context.Context) error {
	j.mu.Lock()
	if j.resolvedURL == "" {
		j.resolvedURL = j.cfg.JWKSURL
	}
	if j.resolvedURL == "" {
		if j.cfg.Issuer == "" {
			j.mu.Unlock()
			return errJWKSNoAddress
		}
		issuer := strings.TrimRight(j.cfg.Issuer, "/")
		u := issuer + "/.well-known/openid-configuration"
		if uri, err := j.fetchOIDCJWKSURI(ctx, u); err == nil && uri != "" {
			j.resolvedURL = uri
			j.cfg.Logger.Info("jwks: OIDC discovery", slog.String("jwks_uri", uri))
		} else {
			j.resolvedURL = issuer + "/.well-known/jwks.json"
			j.cfg.Logger.Info("jwks: discovery fallback", slog.String("jwks_uri", j.resolvedURL))
		}
	}
	j.mu.Unlock()
	err := j.refreshOnce(ctx)
	if err != nil && j.cfg.JWKSURL == "" && j.current.Load() == nil {
		// The address was found while the issuer was away: it is looked for again.
		j.mu.Lock()
		j.resolvedURL = ""
		j.mu.Unlock()
	}
	return err
}

func (j *JWKS) fetchOIDCJWKSURI(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := j.cfg.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("oidc discovery: status %d", resp.StatusCode)
	}
	var doc oidcDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, jwksMaxResponseBytes)).Decode(&doc); err != nil {
		return "", err
	}
	return doc.JWKSURI, nil
}

func (j *JWKS) refreshOnce(ctx context.Context) error {
	j.mu.Lock()
	url := j.resolvedURL
	j.mu.Unlock()
	if url == "" {
		return errors.New("jwks: unresolved URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		j.recordFailure()
		return err
	}
	resp, err := j.cfg.HTTPClient.Do(req)
	if err != nil {
		j.recordFailure()
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		j.recordFailure()
		return fmt.Errorf("jwks: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, jwksMaxResponseBytes))
	if err != nil {
		j.recordFailure()
		return err
	}
	set, err := parseJWKS(raw)
	if err != nil {
		j.recordFailure()
		return fmt.Errorf("jwks parse: %w", err)
	}
	set.loadedAt = time.Now()
	j.current.Store(set)
	j.refreshes.Add(1)
	j.lastFailUnix.Store(0)
	j.cfg.Logger.Info("jwks: refreshed",
		slog.Int("keys", len(set.keysByKID)),
		slog.String("url", url))
	return nil
}

func (j *JWKS) recordFailure() {
	j.failures.Add(1)
	j.lastFailUnix.Store(time.Now().Unix())
}

func parseJWKS(raw []byte) (*jwksSet, error) {
	var doc jwksDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if len(doc.Keys) == 0 {
		return nil, ErrJWKSEmpty
	}
	out := &jwksSet{
		keysByKID: make(map[string]crypto.PublicKey, len(doc.Keys)),
		raw:       raw,
	}
	var usable int
	var only crypto.PublicKey
	for _, k := range doc.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		pub, err := decodeJWK(k)
		if err != nil {
			continue
		}
		usable++
		only = pub
		if k.Kid != "" {
			out.keysByKID[k.Kid] = pub
		}
	}
	if usable == 1 {
		out.fallback = only
	}
	if len(out.keysByKID) == 0 && out.fallback == nil {
		return nil, ErrJWKSEmpty
	}
	return out, nil
}

// decodeJWK reads an RSA key or a P-256 EC key; other key types are skipped.
func decodeJWK(k jwkKey) (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		return decodeRSA(k.N, k.E)
	case "EC":
		return decodeP256(k.Crv, k.X, k.Y)
	}
	return nil, fmt.Errorf("jwk: unsupported key type %q", k.Kty)
}

func decodeP256(crv, xB64, yB64 string) (*ecdsa.PublicKey, error) {
	if crv != "P-256" {
		return nil, fmt.Errorf("ec: unsupported curve %q", crv)
	}
	x, err := base64.RawURLEncoding.DecodeString(xB64)
	if err != nil {
		return nil, fmt.Errorf("x: %w", err)
	}
	y, err := base64.RawURLEncoding.DecodeString(yB64)
	if err != nil {
		return nil, fmt.Errorf("y: %w", err)
	}
	if len(x) != 32 || len(y) != 32 {
		return nil, errors.New("ec: P-256 coordinates are 32 bytes")
	}
	// The uncompressed point; ParseUncompressedPublicKey refuses a point off the curve.
	return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
}

func decodeRSA(nB64, eB64 string) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(nB64)
	if err != nil {
		nBytes, err = base64.URLEncoding.DecodeString(nB64)
		if err != nil {
			return nil, fmt.Errorf("n: %w", err)
		}
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(eB64)
	if err != nil {
		eBytes, err = base64.URLEncoding.DecodeString(eB64)
		if err != nil {
			return nil, fmt.Errorf("e: %w", err)
		}
	}
	n := new(big.Int).SetBytes(nBytes)
	var e int
	for _, b := range eBytes {
		e = e<<8 | int(b)
	}
	if e == 0 {
		return nil, errors.New("rsa: exponent zero")
	}
	return &rsa.PublicKey{N: n, E: e}, nil
}
