package auth

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// These tests cover the pure-logic surface of APIKeyVerifier that does
// not require a live Postgres. The DB-dependent lookup is covered via
// integration tests in a separate file (with build tag) once the live
// DB env is wired.

// TestGenerateAPIKey_Shape proves the generator produces a token in
// the documented format: prefix + body, prefix matches the constant,
// hash is SHA-256 hex (64 chars), and re-hashing the token matches.
func TestGenerateAPIKey_Shape(t *testing.T) {
	token, prefix, hash, err := GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey: %v", err)
	}
	if !strings.HasPrefix(token, APIKeyPrefix) {
		t.Errorf("token missing prefix %q: %s", APIKeyPrefix, token)
	}
	if !strings.HasPrefix(prefix, APIKeyPrefix) {
		t.Errorf("prefix missing %q: %s", APIKeyPrefix, prefix)
	}
	if len(hash) != 64 {
		t.Errorf("hash len = %d, want 64", len(hash))
	}
	if got := apiKeyHash(token); got != hash {
		t.Errorf("apiKeyHash(token) = %s, want %s (returned by Generate)", got, hash)
	}
	// Body entropy : sk-tide- (12) + base64(32 bytes) ≈ 43 chars
	bodyLen := len(token) - len(APIKeyPrefix)
	if bodyLen < 40 || bodyLen > 50 {
		t.Errorf("token body len = %d, expected ~43 (32B base64url)", bodyLen)
	}
}

// TestGenerateAPIKey_Uniqueness: 1 000 successive calls produce 1 000
// distinct hashes. If the rand source ever degrades this catches it.
func TestGenerateAPIKey_Uniqueness(t *testing.T) {
	const N = 1000
	seen := make(map[string]struct{}, N)
	for i := 0; i < N; i++ {
		_, _, h, err := GenerateAPIKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, dup := seen[h]; dup {
			t.Fatalf("collision after %d generations — entropy source broken", i)
		}
		seen[h] = struct{}{}
	}
}

// TestVerify_RejectsNonPrefix: a token without the sk-tide- prefix
// must be rejected immediately, never hitting the DB. This is the
// guard the Verifier dispatch relies on.
func TestVerify_RejectsNonPrefix(t *testing.T) {
	// nil pool is fine — we expect the prefix check to short-circuit
	// before any DB access.
	v := &APIKeyVerifier{}
	cases := []string{
		"",
		"eyJhbGciOiJSUzI1NiIs...",      // looks like a JWT
		"sk-ant-api03-foobar",          // Anthropic style
		"sk-or-v1-abc123",              // OpenRouter style
		"sk-proj-xxxxxxxxxxxxxxxxxxxx", // OpenAI org-scoped style
		"Bearer sk-tide-foo",           // raw Authorization header (Bearer not stripped)
	}
	for _, tok := range cases {
		_, err := v.Verify(tok)
		if err == nil {
			t.Errorf("expected reject for %q, got nil", tok)
			continue
		}
		if !strings.Contains(err.Error(), "not_an_api_key") {
			t.Errorf("reject reason for %q = %v, want 'not_an_api_key'", tok, err)
		}
	}
}

// TestVerify_NilReceiver: when API keys are disabled (verifier nil),
// even a well-formed sk-tide-* token must return a controlled
// error, not panic.
func TestVerify_NilReceiver(t *testing.T) {
	var v *APIKeyVerifier
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Verify on nil receiver panicked: %v", r)
		}
	}()
	_, err := v.Verify("sk-tide-doesnotmatter")
	if err == nil {
		t.Fatal("expected error on nil receiver")
	}
}

// TestMaskAPIKey covers the redaction helper used in logs and audit.
func TestMaskAPIKey(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"sk-tide-xK3pQ7vR2NfWtY8aB4cD9hG6mE1iJ5kL", "sk-tide-xK3pQ7****"},
		// body "short" is shorter than the 6-char keep window → fully masked.
		{"sk-tide-short", "sk-tide-*****"},
		{"sk-tide-", "sk-tide-"}, // empty body
		{"not-a-key", "****"},
		{"", "****"},
	}
	for _, c := range cases {
		got := MaskAPIKey(c.in)
		if got != c.want {
			t.Errorf("MaskAPIKey(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestAPIKeyHash_Deterministic: same input → same hash, every time.
// Different input → different hash with overwhelming probability.
func TestAPIKeyHash_Deterministic(t *testing.T) {
	a := apiKeyHash("sk-tide-abc")
	b := apiKeyHash("sk-tide-abc")
	c := apiKeyHash("sk-tide-abd")
	if a != b {
		t.Errorf("non-deterministic hash: %q vs %q", a, b)
	}
	if a == c {
		t.Errorf("hash collision on near-identical input")
	}
	if len(a) != 64 {
		t.Errorf("hash len = %d, want 64 (SHA-256 hex)", len(a))
	}
}

// TestNewAPIKeyVerifier_NilPool: rejects nil pool cleanly. We never
// want a half-built verifier in the call chain.
func TestNewAPIKeyVerifier_NilPool(t *testing.T) {
	ctx := context.Background()
	_, err := NewAPIKeyVerifier(ctx, nil)
	if err == nil {
		t.Fatal("expected error with nil pool")
	}
}

type validKeyRow struct {
	keyID  string
	userID string
	scopes []string
}

func (r validKeyRow) Scan(dest ...any) error {
	*(dest[0].(*string)) = r.keyID
	*(dest[1].(*string)) = r.userID
	*(dest[2].(*[]string)) = r.scopes
	*(dest[3].(**time.Time)) = nil
	return nil
}

type fakeValidKeyStore struct {
	queries atomic.Int64
	delay   time.Duration
	keys    map[string]validKeyRow
}

func (s *fakeValidKeyStore) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	s.queries.Add(1)
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	h, _ := args[0].(string)
	if row, ok := s.keys[h]; ok {
		return row
	}
	return noRow{}
}

func (s *fakeValidKeyStore) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestAPIKeyVerifier_ShardedCacheHitSingleflightAndInvalidate(t *testing.T) {
	token, _, hash, err := GenerateAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeValidKeyStore{
		delay: 15 * time.Millisecond,
		keys: map[string]validKeyRow{
			hash: {keyID: "key-1", userID: "user-1", scopes: []string{"chat:write"}},
		},
	}
	v, err := NewAPIKeyVerifier(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	const callers = 64
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	wg.Add(callers)
	for range callers {
		go func() {
			defer wg.Done()
			p, verr := v.Verify(token)
			if verr != nil {
				errs <- verr
				return
			}
			if p.UserID != "user-1" || p.JTI != "key-1" {
				errs <- pgx.ErrNoRows
			}
		}()
	}
	wg.Wait()
	close(errs)
	for verr := range errs {
		t.Fatalf("concurrent Verify failed: %v", verr)
	}
	if got := store.queries.Load(); got != 1 {
		t.Fatalf("singleflight queries = %d, want 1", got)
	}

	if _, err := v.Verify(token); err != nil {
		t.Fatalf("cached Verify failed: %v", err)
	}
	if got := store.queries.Load(); got != 1 {
		t.Fatalf("cached Verify queried DB %d times, want 1", got)
	}

	v.Invalidate("key-1")
	store.delay = 0
	if _, err := v.Verify(token); err != nil {
		t.Fatalf("post-Invalidate Verify failed: %v", err)
	}
	if got := store.queries.Load(); got != 2 {
		t.Fatalf("post-Invalidate queries = %d, want 2", got)
	}
}

func BenchmarkAPIKeyVerifier_ParallelHit(b *testing.B) {
	const numKeys = 4096
	tokens := make([]string, numKeys)
	keys := make(map[string]validKeyRow, numKeys)
	for i := range numKeys {
		tok := APIKeyPrefix + "bench-key-token-number-" + strconv.Itoa(i)
		h := apiKeyHash(tok)
		tokens[i] = tok
		keys[h] = validKeyRow{
			keyID:  "kid-" + strconv.Itoa(i),
			userID: "uid-" + strconv.Itoa(i),
			scopes: []string{"chat:write"},
		}
	}
	store := &fakeValidKeyStore{keys: keys}
	v, err := NewAPIKeyVerifier(context.Background(), store)
	if err != nil {
		b.Fatal(err)
	}
	defer v.Close()
	for _, tok := range tokens {
		if _, err := v.Verify(tok); err != nil {
			b.Fatal(err)
		}
	}

	var seq atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			idx := seq.Add(1) & (numKeys - 1)
			if _, err := v.Verify(tokens[idx]); err != nil {
				b.Fatal(err)
			}
		}
	})
}
