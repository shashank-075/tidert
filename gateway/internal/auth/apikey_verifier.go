package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"
)

const APIKeyPrefix = "sk-tide-"

const (
	apiKeyCacheTTL              = 60 * time.Second
	apiKeyShardCount            = 256
	apiKeyPerShardMax           = 4096
	apiKeyUnknownPerShardMax    = 1024
	apiKeyMissTTL               = 30 * time.Second
	apiKeyDBTimeout             = 5 * time.Second
	apiKeyLastUsedFlushInterval = 5 * time.Second
	apiKeyLastUsedBatchMax      = 512
	apiKeyLastUsedChannelBuf    = 16384
)

type apiKeyShard struct {
	cache   *lru.Cache[string, apiKeyCacheEntry]
	unknown *lru.Cache[string, time.Time]
	sf      singleflight.Group
}

type APIKeyVerifier struct {
	pool   APIKeyStore
	shards [apiKeyShardCount]apiKeyShard
	ready  bool

	keyIDIndex     sync.Map
	pendingUpdates chan string

	hits   atomic.Uint64
	misses atomic.Uint64

	bgCancel context.CancelFunc
	bgDone   chan struct{}
}

type apiKeyCacheEntry struct {
	principal *Principal
	keyID     string
	expiresAt time.Time
}

type APIKeyStore interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func NewAPIKeyVerifier(ctx context.Context, pool APIKeyStore) (*APIKeyVerifier, error) {
	if pool == nil {
		return nil, errors.New("apikey: pool is required")
	}
	v := &APIKeyVerifier{
		pool:           pool,
		pendingUpdates: make(chan string, apiKeyLastUsedChannelBuf),
		bgDone:         make(chan struct{}),
		ready:          true,
	}
	evict := func(h string, e apiKeyCacheEntry) {
		v.keyIDIndex.CompareAndDelete(e.keyID, h)
	}
	for i := range v.shards {
		cache, err := lru.NewWithEvict[string, apiKeyCacheEntry](apiKeyPerShardMax, evict)
		if err != nil {
			return nil, fmt.Errorf("apikey: lru init: %w", err)
		}
		unknown, err := lru.New[string, time.Time](apiKeyUnknownPerShardMax)
		if err != nil {
			return nil, fmt.Errorf("apikey: lru init: %w", err)
		}
		v.shards[i] = apiKeyShard{cache: cache, unknown: unknown}
	}
	bgCtx, cancel := context.WithCancel(ctx)
	v.bgCancel = cancel
	go v.lastUsedFlushLoop(bgCtx)
	return v, nil
}

func (v *APIKeyVerifier) shardForHash(h string) *apiKeyShard {
	if len(h) >= 2 {
		hi := unhexNibble(h[0])
		lo := unhexNibble(h[1])
		return &v.shards[(hi<<4)|lo]
	}
	return &v.shards[0]
}

func unhexNibble(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	default:
		return 0
	}
}

func (v *APIKeyVerifier) Close() {
	if v == nil || !v.ready {
		return
	}
	v.bgCancel()
	<-v.bgDone
}

func (v *APIKeyVerifier) Stats() (hits, misses uint64) {
	return v.hits.Load(), v.misses.Load()
}

func (v *APIKeyVerifier) Verify(token string) (*Principal, error) {
	if !strings.HasPrefix(token, APIKeyPrefix) {
		return nil, errors.New("invalid_token: not_an_api_key")
	}
	if v == nil || !v.ready || v.pool == nil {
		return nil, errors.New("invalid_token: api_keys_disabled")
	}

	sum := sha256.Sum256([]byte(token))
	var hexBuf [64]byte
	hex.Encode(hexBuf[:], sum[:])
	h := string(hexBuf[:])
	sh := &v.shards[sum[0]]
	now := time.Now()

	if hit, ok := sh.cache.Get(h); ok {
		if now.Before(hit.expiresAt) {
			v.hits.Add(1)
			v.touchLastUsed(hit.keyID)
			return hit.principal, nil
		}
		sh.cache.Remove(h)
	}
	if until, ok := sh.unknown.Get(h); ok && now.Before(until) {
		return nil, errors.New("invalid_token: api_key_not_found")
	}
	v.misses.Add(1)

	res, err, _ := sh.sf.Do(h, func() (any, error) {
		if hit, ok := sh.cache.Get(h); ok && time.Now().Before(hit.expiresAt) {
			return hit, nil
		}
		if until, ok := sh.unknown.Get(h); ok && time.Now().Before(until) {
			return nil, errors.New("invalid_token: api_key_not_found")
		}
		return v.lookupAndCache(sh, h)
	})
	if err != nil {
		return nil, err
	}
	entry := res.(apiKeyCacheEntry)
	v.touchLastUsed(entry.keyID)
	return entry.principal, nil
}

func (v *APIKeyVerifier) lookupAndCache(sh *apiKeyShard, h string) (apiKeyCacheEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), apiKeyDBTimeout)
	defer cancel()

	var (
		keyID     string
		userID    string
		scopes    []string
		expiresAt *time.Time
	)
	err := v.pool.QueryRow(ctx, `
		SELECT id::text, user_id, scopes, expires_at
		FROM gateway_api_keys
		WHERE hash = $1
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > NOW())
	`, h).Scan(&keyID, &userID, &scopes, &expiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			sh.unknown.Add(h, time.Now().Add(apiKeyMissTTL))
		}
		log.Debug().Err(err).Msg("api key lookup failed")
		return apiKeyCacheEntry{}, errors.New("invalid_token: api_key_not_found")
	}

	p := &Principal{
		UserID:    userID,
		Roles:     scopes,
		TokenType: "api_key",
		JTI:       keyID,
		RawClaims: map[string]any{
			"api_key_id":  keyID,
			"auth_method": "api_key",
			"scopes":      scopes,
		},
	}
	if expiresAt != nil {
		p.ExpiresAt = expiresAt.Unix()
	}

	ttl := apiKeyCacheTTL
	if p.ExpiresAt > 0 {
		until := time.Until(time.Unix(p.ExpiresAt, 0))
		if until < ttl {
			ttl = until
		}
	}
	entry := apiKeyCacheEntry{
		principal: p,
		keyID:     keyID,
		expiresAt: time.Now().Add(max(ttl, 0)),
	}
	if ttl > 0 {
		sh.cache.Add(h, entry)
		v.keyIDIndex.Store(keyID, h)
	}
	return entry, nil
}

func (v *APIKeyVerifier) Invalidate(keyID string) {
	if v == nil || !v.ready || keyID == "" {
		return
	}
	if h, ok := v.keyIDIndex.LoadAndDelete(keyID); ok {
		hs := h.(string)
		v.shardForHash(hs).cache.Remove(hs)
	}
}

// touchLastUsed schedules an async last_used_at = NOW() update.
// Drops on channel-full — last_used_at is observability, never gates auth.
func (v *APIKeyVerifier) touchLastUsed(keyID string) {
	select {
	case v.pendingUpdates <- keyID:
	default:
		// Channel full; the user just won't see last_used_at updated
		// for this hit. Their previous hits already updated it.
	}
}

// lastUsedFlushLoop batches last_used_at updates. Flushes every
// apiKeyLastUsedFlushInterval, or earlier if the batch reaches
// apiKeyLastUsedBatchMax. On Close, drains the pending channel.
func (v *APIKeyVerifier) lastUsedFlushLoop(ctx context.Context) {
	defer close(v.bgDone)
	ticker := time.NewTicker(apiKeyLastUsedFlushInterval)
	defer ticker.Stop()

	batch := make(map[string]bool, apiKeyLastUsedBatchMax)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		ids := make([]string, 0, len(batch))
		for id := range batch {
			ids = append(ids, id)
		}
		clear(batch)

		flushCtx, cancel := context.WithTimeout(context.Background(), apiKeyDBTimeout)
		_, err := v.pool.Exec(flushCtx,
			`UPDATE gateway_api_keys SET last_used_at = NOW() WHERE id::text = ANY($1)`,
			ids,
		)
		cancel()
		if err != nil {
			log.Debug().Err(err).Int("batch", len(ids)).Msg("api key last_used_at flush failed")
		}
	}

	for {
		select {
		case <-ctx.Done():
			// Drain remaining pending IDs, then flush, then exit.
			for {
				select {
				case id := <-v.pendingUpdates:
					batch[id] = true
				default:
					flush()
					return
				}
			}
		case <-ticker.C:
			flush()
		case id := <-v.pendingUpdates:
			batch[id] = true
			if len(batch) >= apiKeyLastUsedBatchMax {
				flush()
			}
		}
	}
}

// apiKeyHash computes the SHA-256 of a token, hex-encoded (64 chars).
// Full hash (not truncated) — collision-resistant + matches the UNIQUE
// constraint on gateway_api_keys.hash.
func apiKeyHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// GenerateAPIKey creates a new random API key. Returns three values
// the create endpoint uses:
//
//	token  — the full secret (sk-tide-XXXXX...). Show to user ONCE.
//	prefix — the first ~12 chars after sk-tide-, for display only.
//	hash   — SHA-256(token) hex, what gets stored in gateway_api_keys.hash.
//
// The token entropy is 32 bytes (256 bits) — enough to be unguessable
// even with the entire universe trying.
func GenerateAPIKey() (token, prefix, hash string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", "", "", fmt.Errorf("apikey: rand: %w", err)
	}
	body := base64.RawURLEncoding.EncodeToString(b)
	token = APIKeyPrefix + body
	// Display prefix = full prefix + first 12 chars of body, so the
	// dashboard can show "sk-tide-xK3pQ7vR2NfW..." to disambiguate
	// between keys.
	prefixBodyLen := 12
	if len(body) < prefixBodyLen {
		prefixBodyLen = len(body)
	}
	prefix = APIKeyPrefix + body[:prefixBodyLen]
	hash = apiKeyHash(token)
	return
}

// MaskAPIKey returns a redacted form ("sk-tide-xK3p...****") safe
// to put in logs. Used by the audit plugin and error responses.
func MaskAPIKey(token string) string {
	if !strings.HasPrefix(token, APIKeyPrefix) {
		return "****"
	}
	body := token[len(APIKeyPrefix):]
	keep := 6
	if len(body) < keep {
		return APIKeyPrefix + strings.Repeat("*", len(body))
	}
	return APIKeyPrefix + body[:keep] + "****"
}
