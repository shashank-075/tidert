package auth

import (
	"strings"
	"testing"
	"time"
)

func TestLocalSignIn_ACodeOpensOneShortAdminSessionOnceAndOnlyBeforeItExpires(t *testing.T) {
	l := NewLocalSignIn()
	clock := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return clock }
	v, err := NewAdminOnlyVerifier()
	if err != nil {
		t.Fatal(err)
	}
	v.SetLocalSignIn(l)

	code, exp, err := l.NewCode()
	if err != nil {
		t.Fatal(err)
	}
	if len(code) < 43 || !exp.Equal(clock.Add(LocalCodeTTL)) {
		t.Fatalf("code of %d characters expiring at %v", len(code), exp)
	}
	other := "B" + code[1:]
	if code[0] == 'B' {
		other = "C" + code[1:]
	}
	if _, _, ok := l.Exchange(other); ok {
		t.Fatal("a different code opened a session")
	}
	token, sessionExp, ok := l.Exchange(code)
	if !ok || !strings.HasPrefix(token, LocalSessionPrefix) || !sessionExp.Equal(clock.Add(LocalSessionTTL)) {
		t.Fatalf("exchange: ok=%v token prefix=%v exp=%v", ok, strings.HasPrefix(token, LocalSessionPrefix), sessionExp)
	}
	if _, _, ok := l.Exchange(code); ok {
		t.Fatal("a code opened a second session")
	}
	p, err := v.Verify(token)
	if err != nil || !p.IsAdmin() || p.TokenType != "local_session" {
		t.Fatalf("session: %+v %v", p, err)
	}
	if _, err := v.Verify(LocalSessionPrefix + strings.Repeat("x", 43)); err == nil {
		t.Fatal("an invented session was accepted")
	}

	late, _, _ := l.NewCode()
	clock = clock.Add(LocalCodeTTL)
	if _, _, ok := l.Exchange(late); ok {
		t.Fatal("an expired code opened a session")
	}
	clock = clock.Add(LocalSessionTTL)
	if _, err := v.Verify(token); err == nil {
		t.Fatal("an expired session was accepted")
	}

	for range maxLocalCodes {
		if _, _, err := l.NewCode(); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := l.NewCode(); err != ErrTooManyLocalCodes {
		t.Fatalf("code beyond the limit: %v", err)
	}
	clock = clock.Add(LocalCodeTTL)
	if _, _, err := l.NewCode(); err != nil {
		t.Fatalf("expired codes still count: %v", err)
	}
}

func TestLocalSignIn_AVerifierWithoutItRefusesLocalSessions(t *testing.T) {
	l := NewLocalSignIn()
	code, _, _ := l.NewCode()
	token, _, _ := l.Exchange(code)
	v, err := NewAdminOnlyVerifier()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(token); err == nil {
		t.Fatal("a gateway without local sign-in accepted a local session")
	}
}
