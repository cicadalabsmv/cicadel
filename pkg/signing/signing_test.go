package signing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	keyA = strings.Repeat("a", MinKeyLength)
	keyB = strings.Repeat("b", MinKeyLength)
	keyC = strings.Repeat("c", MinKeyLength)
)

func signer(t testing.TB, keys Keys, purpose string) *Signer {
	t.Helper()
	k, err := NewKeyring(keys)
	if err != nil {
		t.Fatal(err)
	}
	s, err := k.Signer(purpose)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fixed(at time.Time) func() time.Time { return func() time.Time { return at } }

func TestRoundTripAndTamper(t *testing.T) {
	s := signer(t, Keys{Current: keyA}, "accounts.confirm")
	for _, payload := range [][]byte{nil, []byte("user:42"), []byte("a.b.c=+/\x00\xff"), make([]byte, MaxPayload)} {
		token, err := s.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(token, "+/=?&# ") {
			t.Fatalf("token is not URL-safe: %q", token)
		}
		got, err := s.Verify(token, time.Hour)
		if err != nil || string(got) != string(payload) {
			t.Fatalf("round trip: %q %v", got, err)
		}
		for i := range token {
			for _, c := range []byte{'A', '0', '.', '_'} {
				if token[i] == c {
					continue
				}
				forged := token[:i] + string(c) + token[i+1:]
				if _, err := s.Verify(forged, time.Hour); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrExpired) {
					t.Fatalf("forged token at %d accepted: %v", i, err)
				}
			}
			if len(payload) > 64 {
				break // Exhaustive mutation is covered by the small payloads.
			}
		}
	}
	if _, err := s.Sign(make([]byte, MaxPayload+1)); err == nil {
		t.Fatal("oversized payload signed")
	}
}

func TestMalformedTokens(t *testing.T) {
	s := signer(t, Keys{Current: keyA}, "p")
	good, _ := s.Sign([]byte("x"))
	parts := strings.Split(good, ".")
	for _, token := range []string{"", ".", "..", "...", "a.b", "a.b.c.d", good + ".", "." + good, good + "=", parts[0] + "." + parts[1] + "." + parts[2] + "A", parts[0] + "." + parts[1] + ".", strings.Repeat("A", maxToken+1), parts[0] + "=." + parts[1] + "." + parts[2], parts[0] + "." + parts[1] + "." + parts[2][:4] + "\r\n" + parts[2][4:], parts[0] + "." + "+" + parts[1] + "." + parts[2]} {
		if _, err := s.VerifyNoExpiry(token); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted malformed token %q", token)
		}
	}
}

func TestPurposeSeparation(t *testing.T) {
	reset := signer(t, Keys{Current: keyA}, "accounts.reset")
	confirm := signer(t, Keys{Current: keyA}, "accounts.confirm")
	token, _ := reset.Sign([]byte("42"))
	if _, err := confirm.Verify(token, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatal("token verified for another purpose")
	}
	// Prefix and separator collisions must not cross purposes either.
	ab := signer(t, Keys{Current: keyA}, "ab")
	a := signer(t, Keys{Current: keyA}, "a")
	token, _ = ab.Sign(nil)
	if _, err := a.VerifyNoExpiry(token); !errors.Is(err, ErrInvalid) {
		t.Fatal("prefix purpose verified")
	}
	other := signer(t, Keys{Current: keyB}, "accounts.reset")
	token, _ = reset.Sign([]byte("42"))
	if _, err := other.Verify(token, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatal("token verified under another key")
	}
}

func TestExpiryAndClock(t *testing.T) {
	issued := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	s := signer(t, Keys{Current: keyA}, "p").WithClock(fixed(issued))
	token, _ := s.Sign([]byte("v"))
	if at, err := s.Issued(token); err != nil || !at.Equal(issued) {
		t.Fatal(at, err)
	}
	if _, err := s.WithClock(fixed(issued.Add(time.Hour))).Verify(token, time.Hour); err != nil {
		t.Fatal("token at exactly max age rejected:", err)
	}
	_, err := s.WithClock(fixed(issued.Add(time.Hour+time.Second))).Verify(token, time.Hour)
	if !errors.Is(err, ErrExpired) || !errors.Is(err, ErrInvalid) {
		t.Fatal("expired token:", err)
	}
	if _, err := s.WithClock(fixed(issued.Add(1000 * time.Hour))).VerifyNoExpiry(token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(token, 0); err == nil || errors.Is(err, ErrInvalid) {
		t.Fatal("zero max age must be a programming error:", err)
	}
	if _, err := s.WithClock(fixed(issued.Add(-ClockSkew))).Verify(token, time.Hour); err != nil {
		t.Fatal("token within clock skew rejected:", err)
	}
	if _, err := s.WithClock(fixed(issued.Add(-ClockSkew-time.Second))).Verify(token, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatal("token from the future accepted:", err)
	}
	if _, err := s.WithClock(fixed(time.Unix(-1, 0))).Sign(nil); err == nil {
		t.Fatal("signed before epoch")
	}
	if s.WithClock(nil).now == nil {
		t.Fatal("nil clock")
	}
}

func TestRotation(t *testing.T) {
	old := signer(t, Keys{Current: keyA}, "p")
	oldToken, _ := old.Sign([]byte("old"))
	rotated := signer(t, Keys{Current: keyB, Fallbacks: []string{keyA}}, "p")
	if got, err := rotated.Verify(oldToken, time.Hour); err != nil || string(got) != "old" {
		t.Fatal("fallback key did not verify:", err)
	}
	newToken, _ := rotated.Sign([]byte("new"))
	if _, err := old.Verify(newToken, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatal("new tokens must be signed with the current key")
	}
	if _, err := signer(t, Keys{Current: keyB}, "p").Verify(newToken, time.Hour); err != nil {
		t.Fatal(err)
	}
	retired := signer(t, Keys{Current: keyB, Fallbacks: []string{keyC}}, "p")
	if _, err := retired.Verify(oldToken, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatal("removed key still verifies")
	}
}

func TestKeyValidation(t *testing.T) {
	many := make([]string, MaxFallbacks+1)
	for i := range many {
		many[i] = strings.Repeat(string(rune('d'+i)), MinKeyLength)
	}
	for name, keys := range map[string]Keys{
		"empty":              {},
		"short":              {Current: "short"},
		"long":               {Current: strings.Repeat("x", MaxKeyLength+1)},
		"fallback only":      {Fallbacks: []string{keyA}},
		"short fallback":     {Current: keyA, Fallbacks: []string{"short"}},
		"duplicate":          {Current: keyA, Fallbacks: []string{keyA}},
		"duplicate fallback": {Current: keyA, Fallbacks: []string{keyB, keyB}},
		"too many":           {Current: keyA, Fallbacks: many},
	} {
		err := keys.Validate()
		if err == nil {
			t.Errorf("%s accepted", name)
			continue
		}
		for _, k := range append([]string{keys.Current}, keys.Fallbacks...) {
			if len(k) >= MinKeyLength && strings.Contains(err.Error(), k) {
				t.Errorf("%s error reveals a key", name)
			}
		}
		if _, err := NewKeyring(keys); err == nil {
			t.Errorf("%s keyring created", name)
		}
	}
	if !errors.Is(Keys{}.Validate(), ErrNoKey) {
		t.Fatal("missing key must report ErrNoKey")
	}
	generated := GenerateKey()
	if len(generated) < MinKeyLength || generated == GenerateKey() || (Keys{Current: generated}).Validate() != nil {
		t.Fatal("generated key unusable")
	}
	k, _ := NewKeyring(Keys{Current: keyA})
	for _, purpose := range []string{"", "has space", "tab\t", "é", strings.Repeat("p", MaxPurposeLength+1)} {
		if _, err := k.Signer(purpose); err == nil {
			t.Errorf("purpose %q accepted", purpose)
		}
	}
	var none *Keyring
	if _, err := none.Signer("p"); !errors.Is(err, ErrNoKey) {
		t.Fatal(err)
	}
	if s, _ := k.Signer("x.y"); s.Purpose() != "x.y" {
		t.Fatal("purpose")
	}
}

func TestKeyringCopiesKeys(t *testing.T) {
	fallbacks := []string{keyB}
	k, _ := NewKeyring(Keys{Current: keyA, Fallbacks: fallbacks})
	fallbacks[0] = keyC
	s, _ := k.Signer("p")
	token, _ := signer(t, Keys{Current: keyB}, "p").Sign(nil)
	if _, err := s.VerifyNoExpiry(token); err != nil {
		t.Fatal("keyring kept a reference to caller keys")
	}
}

type invite struct {
	Email string `json:"email"`
	Team  int64  `json:"team"`
}

func TestJSON(t *testing.T) {
	s := signer(t, Keys{Current: keyA}, "teams.invite")
	token, err := SignJSON(s, invite{"a@example.com", 7})
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyJSON[invite](s, token, time.Hour)
	if err != nil || got != (invite{"a@example.com", 7}) {
		t.Fatal(got, err)
	}
	if got, err = VerifyJSONNoExpiry[invite](s, token); err != nil || got.Team != 7 {
		t.Fatal(got, err)
	}
	extra, _ := s.Sign([]byte(`{"email":"a","team":1,"admin":true}`))
	if _, err := VerifyJSON[invite](s, extra, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatal("unknown field accepted")
	}
	trailing, _ := s.Sign([]byte(`{"email":"a","team":1} {}`))
	if _, err := VerifyJSON[invite](s, trailing, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatal("trailing data accepted")
	}
	if _, err := VerifyJSON[invite](s, "bad", time.Hour); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := VerifyJSONNoExpiry[invite](s, "bad"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := SignJSON(s, func() {}); err == nil {
		t.Fatal("unencodable payload signed")
	}
}

func TestContext(t *testing.T) {
	if _, err := For(context.Background(), "p"); !errors.Is(err, ErrNoKey) {
		t.Fatal(err)
	}
	k, _ := NewKeyring(Keys{Current: keyA})
	s, err := For(WithKeyring(context.Background(), k), "p")
	if err != nil || s.Purpose() != "p" {
		t.Fatal(err)
	}
	if _, err := For(WithKeyring(context.Background(), nil), "p"); !errors.Is(err, ErrNoKey) {
		t.Fatal(err)
	}
}

func TestConcurrentUse(t *testing.T) {
	s := signer(t, Keys{Current: keyB, Fallbacks: []string{keyA}}, "p")
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			payload := []byte{byte(i)}
			token, err := s.Sign(payload)
			if err != nil {
				t.Error(err)
				return
			}
			if got, err := s.Verify(token, time.Minute); err != nil || got[0] != byte(i) {
				t.Error(got, err)
			}
		})
	}
	wg.Wait()
}

func TestKeyringSignerCacheBounded(t *testing.T) {
	k, err := NewKeyring(Keys{Current: keyA, Fallbacks: []string{keyB}})
	if err != nil {
		t.Fatal(err)
	}
	s1, err := k.Signer("cookie:prefs:theme")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := k.Signer("cookie:prefs:theme")
	if err != nil {
		t.Fatal(err)
	}
	if s1 != s2 {
		t.Fatal("expected cached Signer pointer reuse")
	}
	for i := range maxCachedSigners + 50 {
		s, err := k.Signer(fmt.Sprintf("purpose.%d", i))
		if err != nil || s == nil {
			t.Fatalf("purpose %d: %v", i, err)
		}
	}
	if got := k.signerSize.Load(); got > maxCachedSigners+16 {
		t.Fatalf("cache size exceeded bound: %d", got)
	}
}

func BenchmarkKeyringSignerAndVerify3Keys(b *testing.B) {
	k, _ := NewKeyring(Keys{
		Current:   keyA,
		Fallbacks: []string{keyB, "cccccccccccccccccccccccccccccccc"},
	})
	s, _ := k.Signer("cookie:prefs:theme")
	tok, _ := s.Sign([]byte("dark-mode"))
	b.ResetTimer()
	for range b.N {
		sg, _ := k.Signer("cookie:prefs:theme")
		_, _ = sg.Verify(tok, time.Hour)
	}
}

// FuzzVerify checks that arbitrary input never panics and that no token
// other than the one the signer produced verifies.
func FuzzVerify(f *testing.F) {
	// A fixed clock keeps the genuine token identical across runs, so tokens
	// cached in the fuzz corpus from earlier runs stay comparable.
	s := signer(f, Keys{Current: keyA, Fallbacks: []string{keyB}}, "fuzz").WithClock(fixed(time.Unix(1_800_000_000, 0)))
	good, _ := s.Sign([]byte("seed"))
	for _, seed := range []string{good, "", "a.b.c", good + "x", strings.Replace(good, ".", "..", 1)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, token string) {
		payload, err := s.VerifyNoExpiry(token)
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		// Only the genuine token verifies; every encoding is canonical.
		if token != good || string(payload) != "seed" {
			t.Fatalf("forged token %q accepted with payload %q", token, payload)
		}
	})
}
