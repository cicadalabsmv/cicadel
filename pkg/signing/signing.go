// Package signing issues and verifies tamper-proof, timestamped tokens.
//
// Tokens are signed, not encrypted: anyone holding a token can read its
// payload. Every token is bound to a purpose, carries the time it was issued
// and is signed with HMAC-SHA256 under a key derived from the project's secret
// key and that purpose. Verification accepts tokens signed with the current
// key or any fallback key, so secrets can be rotated without invalidating
// tokens that are still in use.
package signing

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MinKeyLength is the minimum length of a secret key in bytes.
	MinKeyLength = 32
	// MaxKeyLength is the maximum length of a secret key in bytes.
	MaxKeyLength = 1024
	// MaxFallbacks bounds how many previous keys verification tries.
	MaxFallbacks = 8
	// MaxPayload is the largest payload Sign accepts, in bytes.
	MaxPayload = 8 << 10
	// MaxPurposeLength bounds a purpose name in bytes.
	MaxPurposeLength = 128
	// ClockSkew is how far in the future a token's issue time may be before
	// it is rejected. It tolerates small clock differences between servers.
	ClockSkew = time.Minute

	domain    = "cicadel-signing-v1"
	macLength = sha256.Size
	// encodedMACLength is base64.RawURLEncoding.EncodedLen(sha256.Size) == 43.
	encodedMACLength = 43
	// maxCachedSigners bounds per-keyring cached purpose Signers so dynamic
	// purposes cannot grow memory unboundedly.
	maxCachedSigners = 512
	// maxToken is the encoded length of a MaxPayload token plus timestamp
	// and signature, rounded up. Longer input is rejected before decoding.
	maxToken = MaxPayload*4/3 + 128
)

var (
	// ErrInvalid reports a malformed or tampered token, a token for another
	// purpose, or a token signed with a key that is no longer configured.
	ErrInvalid = errors.New("signing: invalid token")
	// ErrExpired reports a genuine token older than the allowed age.
	// errors.Is(ErrExpired, ErrInvalid) is true, so callers that only need to
	// reject bad tokens can test for ErrInvalid alone.
	ErrExpired = fmt.Errorf("signing: token expired: %w", ErrInvalid)
	// ErrNoKey reports that no secret key is configured.
	ErrNoKey = errors.New("signing: no secret key configured; set CICADEL_SECRET_KEY (generate one with `cicadel secretkey`)")
)

// Keys are the secret keys a Keyring signs and verifies with. Current signs
// new tokens; Fallbacks only verify. Keep keys out of source control.
type Keys struct {
	Current   string
	Fallbacks []string
}

// Validate reports whether the keys are usable without revealing them.
func (k Keys) Validate() error {
	if k.Current == "" {
		if len(k.Fallbacks) > 0 {
			return fmt.Errorf("secret key fallbacks require a current secret key")
		}
		return ErrNoKey
	}
	if len(k.Fallbacks) > MaxFallbacks {
		return fmt.Errorf("at most %d secret key fallbacks are allowed", MaxFallbacks)
	}
	seen := map[string]bool{}
	for i, key := range append([]string{k.Current}, k.Fallbacks...) {
		name := "secret key"
		if i > 0 {
			name = fmt.Sprintf("secret key fallback %d", i)
		}
		if len(key) < MinKeyLength || len(key) > MaxKeyLength {
			return fmt.Errorf("%s must contain %d to %d bytes", name, MinKeyLength, MaxKeyLength)
		}
		if seen[key] {
			return fmt.Errorf("%s repeats another configured key", name)
		}
		seen[key] = true
	}
	return nil
}

// GenerateKey returns a new random secret key suitable for Keys.Current.
func GenerateKey() string {
	var b [32]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails.
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// Keyring holds validated keys. It is safe for concurrent use.
type Keyring struct {
	keys       [][]byte
	signers    sync.Map // map[string]*Signer
	signerSize atomic.Int32
}

// NewKeyring validates keys and returns a keyring. It copies the keys.
func NewKeyring(keys Keys) (*Keyring, error) {
	if err := keys.Validate(); err != nil {
		return nil, err
	}
	k := &Keyring{keys: make([][]byte, 0, 1+len(keys.Fallbacks))}
	k.keys = append(k.keys, []byte(keys.Current))
	for _, key := range keys.Fallbacks {
		k.keys = append(k.keys, []byte(key))
	}
	return k, nil
}

// Signer returns a signer for purpose. Tokens signed for one purpose never
// verify for another. Use a distinct, stable purpose per kind of token, such
// as "accounts.email-confirmation".
func (k *Keyring) Signer(purpose string) (*Signer, error) {
	if k == nil {
		return nil, ErrNoKey
	}
	if v, ok := k.signers.Load(purpose); ok {
		return v.(*Signer), nil
	}
	if purpose == "" || len(purpose) > MaxPurposeLength {
		return nil, fmt.Errorf("signing purpose must contain 1 to %d bytes", MaxPurposeLength)
	}
	for i := 0; i < len(purpose); i++ {
		c := purpose[i]
		if c < 0x21 || c > 0x7e {
			return nil, fmt.Errorf("signing purpose must be printable ASCII without spaces")
		}
	}
	var msg [len(domain) + 1 + MaxPurposeLength]byte
	n := copy(msg[:], domain)
	msg[n] = 0
	n++
	n += copy(msg[n:], purpose)
	msgBytes := msg[:n]

	s := &Signer{
		purpose: purpose,
		keys:    make([][]byte, len(k.keys)),
		now:     time.Now,
	}
	for i, key := range k.keys {
		m := hmac.New(sha256.New, key)
		m.Write(msgBytes)
		s.keys[i] = m.Sum(nil)
	}
	if k.signerSize.Load() < maxCachedSigners {
		actual, loaded := k.signers.LoadOrStore(purpose, s)
		if !loaded {
			k.signerSize.Add(1)
		}
		return actual.(*Signer), nil
	}
	return s, nil
}

// Signer signs and verifies tokens for one purpose. It is safe for concurrent
// use.
type Signer struct {
	purpose string
	keys    [][]byte
	now     func() time.Time
}

// Purpose returns the signer's purpose.
func (s *Signer) Purpose() string { return s.purpose }

// WithClock returns a copy of s that reads the time from now. Tests use it
// to issue tokens at a fixed time and to check expiry.
func (s *Signer) WithClock(now func() time.Time) *Signer {
	if now == nil {
		now = time.Now
	}
	c := *s
	c.now = now
	return &c
}

func macBytes(key, body []byte, out *[macLength]byte) {
	m := hmac.New(sha256.New, key)
	m.Write(body)
	m.Sum(out[:0])
}

func macString(key []byte, body string, out *[macLength]byte) {
	m := hmac.New(sha256.New, key)
	var chunk [512]byte
	for len(body) > 0 {
		n := copy(chunk[:], body)
		m.Write(chunk[:n])
		body = body[n:]
	}
	m.Sum(out[:0])
}

// Sign returns a URL-safe token carrying payload and the current time. The
// payload is readable by anyone holding the token.
func (s *Signer) Sign(payload []byte) (string, error) {
	if len(payload) > MaxPayload {
		return "", fmt.Errorf("signing payload exceeds %d bytes", MaxPayload)
	}
	issued := s.now().Unix()
	if issued < 0 {
		return "", fmt.Errorf("signing clock is before 1970")
	}
	encLen := base64.RawURLEncoding.EncodedLen(len(payload))
	var stampBuf [16]byte
	stamp := strconv.AppendInt(stampBuf[:0], issued, 36)
	bodyLen := encLen + 1 + len(stamp)
	totalLen := bodyLen + 1 + encodedMACLength

	buf := make([]byte, totalLen)
	base64.RawURLEncoding.Encode(buf[:encLen], payload)
	buf[encLen] = '.'
	copy(buf[encLen+1:bodyLen], stamp)

	var sum [macLength]byte
	macBytes(s.keys[0], buf[:bodyLen], &sum)
	buf[bodyLen] = '.'
	base64.RawURLEncoding.Encode(buf[bodyLen+1:], sum[:])
	return string(buf), nil
}

// Verify returns the payload of a genuine token issued for this purpose no
// more than maxAge ago. maxAge must be positive; use VerifyNoExpiry for
// tokens that deliberately never expire.
func (s *Signer) Verify(token string, maxAge time.Duration) ([]byte, error) {
	if maxAge <= 0 {
		return nil, fmt.Errorf("signing max age must be positive")
	}
	payload, issued, err := s.open(token)
	if err != nil {
		return nil, err
	}
	if s.now().Sub(issued) > maxAge {
		return nil, ErrExpired
	}
	return payload, nil
}

// VerifyNoExpiry returns the payload of a genuine token regardless of age.
// Rotating the secret key, then removing the old key from the fallbacks, is
// the only way to revoke such tokens.
func (s *Signer) VerifyNoExpiry(token string) ([]byte, error) {
	payload, _, err := s.open(token)
	return payload, err
}

// Issued returns when a genuine token was issued.
func (s *Signer) Issued(token string) (time.Time, error) {
	_, issued, err := s.open(token)
	return issued, err
}

func (s *Signer) open(token string) ([]byte, time.Time, error) {
	if len(token) > maxToken || strings.Count(token, ".") != 2 {
		return nil, time.Time{}, ErrInvalid
	}
	// The base64 decoder skips CR and LF even in strict mode; only the
	// URL-safe alphabet is accepted so each token has one encoding.
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return nil, time.Time{}, ErrInvalid
		}
	}
	split := strings.LastIndexByte(token, '.')
	body, signature := token[:split], token[split+1:]
	if len(signature) != encodedMACLength {
		return nil, time.Time{}, ErrInvalid
	}
	var sigSrc [encodedMACLength]byte
	copy(sigSrc[:], signature)
	var givenBuf [macLength]byte
	n, err := base64.RawURLEncoding.Strict().Decode(givenBuf[:], sigSrc[:])
	if err != nil || n != macLength {
		return nil, time.Time{}, ErrInvalid
	}
	valid := false
	var expected [macLength]byte
	for _, key := range s.keys {
		macString(key, body, &expected)
		if hmac.Equal(givenBuf[:], expected[:]) {
			valid = true
			break
		}
	}
	if !valid {
		return nil, time.Time{}, ErrInvalid
	}
	encoded, stamp, _ := strings.Cut(body, ".")
	seconds, err := strconv.ParseInt(stamp, 36, 64)
	if err != nil || seconds < 0 {
		return nil, time.Time{}, ErrInvalid
	}
	issued := time.Unix(seconds, 0)
	if issued.Sub(s.now()) > ClockSkew {
		return nil, time.Time{}, ErrInvalid
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, time.Time{}, ErrInvalid
	}
	return payload, issued, nil
}

// SignJSON signs the JSON encoding of v.
func SignJSON[T any](s *Signer, v T) (string, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("signing: encode payload: %w", err)
	}
	return s.Sign(payload)
}

// VerifyJSON verifies token like Signer.Verify and decodes its JSON payload.
// Unknown fields are rejected, so changing T's fields invalidates older
// tokens instead of silently dropping data.
func VerifyJSON[T any](s *Signer, token string, maxAge time.Duration) (T, error) {
	var v T
	payload, err := s.Verify(token, maxAge)
	if err != nil {
		return v, err
	}
	return v, decode(payload, &v)
}

// VerifyJSONNoExpiry is VerifyJSON for tokens that deliberately never expire.
func VerifyJSONNoExpiry[T any](s *Signer, token string) (T, error) {
	var v T
	payload, err := s.VerifyNoExpiry(token)
	if err != nil {
		return v, err
	}
	return v, decode(payload, &v)
}

func decode(payload []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(payload))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil || d.More() {
		return ErrInvalid
	}
	return nil
}

type contextKey struct{}

// WithKeyring makes k available to request handlers through For.
// Applications install their keyring on every request automatically.
func WithKeyring(ctx context.Context, k *Keyring) context.Context {
	return context.WithValue(ctx, contextKey{}, k)
}

// For returns a signer for purpose from the request's keyring. It returns
// ErrNoKey when the application has no secret key.
func For(ctx context.Context, purpose string) (*Signer, error) {
	k, _ := ctx.Value(contextKey{}).(*Keyring)
	if k == nil {
		return nil, ErrNoKey
	}
	return k.Signer(purpose)
}
