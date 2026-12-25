package accounts

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/security"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

// MaxPasswordBytes bounds work before a password reaches a hasher or validator.
const MaxPasswordBytes = 1024

// PasswordHasher stores a self-describing hash and verifies hashes of its own
// algorithm. Applications can add a verifier for imported hashes after the
// preferred hasher. Recognizes selects the stored format. Implementations must
// bound parameters before expensive work and compare derived keys in constant
// time. Hash must be able to produce one dummy hash for timing equalization.
type PasswordHasher interface {
	Name() string
	Recognizes(string) bool
	Hash(string) (string, error)
	Verify(string, string) bool
	NeedsRehash(string) bool
}

// PasswordValidator returns one or more user-facing failures. Validators run
// in order, after the built-in checks.
type PasswordValidator func(context.Context, string, User) []string

// PasswordErrors carries every validation failure.
type PasswordErrors []string

func (e PasswordErrors) Error() string      { return strings.Join(e, "; ") }
func (e PasswordErrors) Messages() []string { return append([]string(nil), e...) }

type bcryptHasher struct{ cost int }

// BcryptHasher returns the legacy verifier and optional preferred bcrypt
// hasher. Cost must be in the supported 10–16 range.
func BcryptHasher(cost int) (PasswordHasher, error) {
	if cost < 10 || cost > 16 {
		return nil, errors.New("bcrypt cost must be 10–16")
	}
	return bcryptHasher{cost}, nil
}

func (bcryptHasher) Name() string                { return "bcrypt" }
func (bcryptHasher) Recognizes(hash string) bool { return strings.HasPrefix(hash, "$2") }
func (h bcryptHasher) Hash(p string) (string, error) {
	if len(p) > 72 {
		return "", errors.New("bcrypt passwords must not exceed 72 bytes")
	}
	v, e := bcrypt.GenerateFromPassword([]byte(p), h.cost)
	return string(v), e
}
func (bcryptHasher) Verify(hash, p string) bool {
	if len(p) > 72 || len(hash) > 128 {
		return false
	}
	c, e := bcrypt.Cost([]byte(hash))
	if e != nil || c < 4 || c > 16 {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(p)) == nil
}
func (h bcryptHasher) NeedsRehash(hash string) bool {
	c, e := bcrypt.Cost([]byte(hash))
	return e != nil || c < h.cost
}

type argonHasher struct {
	memory     uint32
	iterations uint32
	lanes      uint8
}

// Argon2idHasher returns an OWASP-minimum-or-stronger hasher. Memory is KiB.
func Argon2idHasher(memory, iterations, parallelism int) (PasswordHasher, error) {
	if e := (Options{ArgonMemory: memory, ArgonIterations: iterations, ArgonParallelism: parallelism}).Validate(); e != nil {
		return nil, e
	}
	if memory == 0 {
		memory = 19456
	}
	if iterations == 0 {
		iterations = 2
	}
	if parallelism == 0 {
		parallelism = 1
	}
	return argonHasher{uint32(memory), uint32(iterations), uint8(parallelism)}, nil
}

func (argonHasher) Name() string                { return "argon2id" }
func (argonHasher) Recognizes(hash string) bool { return strings.HasPrefix(hash, "$argon2id$") }
func (h argonHasher) Hash(p string) (string, error) {
	if len(p) > MaxPasswordBytes {
		return "", errors.New("password must not exceed 1024 bytes")
	}
	salt := make([]byte, 16)
	if _, e := rand.Read(salt); e != nil {
		return "", e
	}
	key := argon2.IDKey([]byte(p), salt, h.iterations, h.memory, h.lanes, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", h.memory, h.iterations, h.lanes, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}
func parseArgon(hash string) (uint32, uint32, uint8, []byte, []byte, bool) {
	if len(hash) > 256 {
		return 0, 0, 0, nil, nil, false
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return 0, 0, 0, nil, nil, false
	}
	params := strings.Split(parts[3], ",")
	if len(params) != 3 {
		return 0, 0, 0, nil, nil, false
	}
	names := []string{"m=", "t=", "p="}
	values := make([]uint64, 3)
	for i, v := range params {
		if !strings.HasPrefix(v, names[i]) {
			return 0, 0, 0, nil, nil, false
		}
		n, e := strconv.ParseUint(strings.TrimPrefix(v, names[i]), 10, 32)
		if e != nil {
			return 0, 0, 0, nil, nil, false
		}
		values[i] = n
	}
	minMemory := uint64(8192)
	if security.UseFastTestPasswordHashing() {
		minMemory = 64
	}
	if values[0] < minMemory || values[0] > 65536 || values[1] < 1 || values[1] > 6 || values[2] < 1 || values[2] > 4 {
		return 0, 0, 0, nil, nil, false
	}
	salt, e := base64.RawStdEncoding.DecodeString(parts[4])
	if e != nil || len(salt) < 16 || len(salt) > 32 {
		return 0, 0, 0, nil, nil, false
	}
	key, e := base64.RawStdEncoding.DecodeString(parts[5])
	if e != nil || len(key) != 32 {
		return 0, 0, 0, nil, nil, false
	}
	return uint32(values[0]), uint32(values[1]), uint8(values[2]), salt, key, true
}
func (argonHasher) Verify(hash, p string) bool {
	if len(p) > MaxPasswordBytes {
		return false
	}
	m, t, lanes, salt, key, ok := parseArgon(hash)
	if !ok {
		return false
	}
	actual := argon2.IDKey([]byte(p), salt, t, m, lanes, uint32(len(key)))
	return subtle.ConstantTimeCompare(actual, key) == 1
}
func (h argonHasher) NeedsRehash(hash string) bool {
	m, t, lanes, _, _, ok := parseArgon(hash)
	return !ok || m < h.memory || t < h.iterations || lanes != h.lanes
}

func (s *Service) hashers() []PasswordHasher {
	if len(s.options.Hashers) > 0 {
		return s.options.Hashers
	}
	fastTest := security.UseFastTestPasswordHashing()
	a := argonHasher{memory: uint32(s.options.ArgonMemory), iterations: uint32(s.options.ArgonIterations), lanes: uint8(s.options.ArgonParallelism)}
	if fastTest && a.memory == 0 && a.iterations == 0 && a.lanes == 0 {
		a = argonHasher{memory: 64, iterations: 1, lanes: 1}
	} else {
		if a.memory == 0 {
			a.memory = 19456
		}
		if a.iterations == 0 {
			a.iterations = 2
		}
		if a.lanes == 0 {
			a.lanes = 1
		}
	}
	b := bcryptHasher{cost: s.options.Cost}
	if fastTest {
		b.cost = bcrypt.MinCost
	} else if b.cost == 0 {
		b.cost = 12
	}
	if s.options.PreferredHasher == "argon2id" {
		return []PasswordHasher{a, b}
	}
	if s.options.PreferredHasher == "bcrypt" {
		return []PasswordHasher{b, a}
	}
	return []PasswordHasher{b}
}

// Only admission failures should bypass the uniform registration response.
// Delivery errors (including timeouts) can depend on account existence.
var errPasswordAdmission = errors.New("password check unavailable")

func (s *Service) acquirePasswordSlot(ctx context.Context) error {
	select {
	case s.passwordSlots <- struct{}{}:
		// Cancellation and a free slot can both be ready.
		if ctx.Err() == nil {
			return nil
		}
		s.releasePasswordSlot()
	case <-ctx.Done():
	}
	return fmt.Errorf("%w: %w", errPasswordAdmission, ctx.Err())
}

func (s *Service) releasePasswordSlot() { <-s.passwordSlots }

// hashPassword also covers login upgrades, which skip new-password policy.
func (s *Service) hashPassword(ctx context.Context, password string) (string, error) {
	if err := s.acquirePasswordSlot(ctx); err != nil {
		return "", err
	}
	defer s.releasePasswordSlot()
	return s.hashers()[0].Hash(password)
}

// verify returns whether a successful match needs an upgrade. One slot covers
// the entire pass, including every dummy check for missing or unusable hashes.
func (s *Service) verify(ctx context.Context, hash, p string) (upgrade bool, err error) {
	if len(p) > MaxPasswordBytes {
		return false, ErrCredentials
	}
	if err := s.acquirePasswordSlot(ctx); err != nil {
		return false, err
	}
	defer s.releasePasswordSlot()
	matched := false
	for i, h := range s.hashers() {
		recognized := hash != "" && h.Recognizes(hash)
		candidate := hash
		if !recognized {
			candidate = s.dummyHashes[i]
		}
		if h.Verify(candidate, p) && recognized {
			matched = true
			upgrade = i != 0 || h.NeedsRehash(hash)
		}
	}
	if !matched {
		return false, ErrCredentials
	}
	return upgrade, nil
}

//go:embed common-passwords.txt.gz
var commonPasswordData []byte
var commonOnce sync.Once
var commonPasswords map[string]bool

func loadCommonPasswords() {
	commonPasswords = map[string]bool{}
	r, e := gzip.NewReader(bytes.NewReader(commonPasswordData))
	if e != nil {
		return
	}
	defer r.Close()
	s := bufio.NewScanner(r)
	for s.Scan() {
		commonPasswords[strings.TrimSpace(s.Text())] = true
	}
}

func (s *Service) validatePassword(ctx context.Context, p string, u User) error {
	var failures PasswordErrors
	if !s.options.StandardPasswordValidators && s.hashers()[0].Name() == "bcrypt" && s.options.MinimumPasswordLength == 0 && len(s.options.PasswordValidators) == 0 {
		if len(p) < 12 || len(p) > 72 {
			return errors.New("password must contain 12–72 bytes")
		}
		if s.options.Policy != nil {
			return s.options.Policy(ctx, p)
		}
		return nil
	}
	if len(p) > MaxPasswordBytes {
		return PasswordErrors{"Password must not exceed 1024 bytes."}
	}
	minimum := s.options.MinimumPasswordLength
	if minimum == 0 {
		minimum = 12
	}
	if utf8.RuneCountInString(p) < minimum {
		failures = append(failures, fmt.Sprintf("Password must contain at least %d characters.", minimum))
	}
	if s.hashers()[0].Name() == "bcrypt" && len(p) > 72 {
		failures = append(failures, "Password must contain 12–72 bytes.")
	}
	lower := strings.ToLower(p)
	parts := []string{u.Username, u.Email, u.FirstName, u.LastName}
	if local, _, ok := strings.Cut(u.Email, "@"); ok {
		parts = append(parts, local)
	}
	for _, part := range parts {
		if s.options.DisablePasswordSimilarity {
			break
		}
		part = strings.ToLower(strings.TrimSpace(part))
		if len([]rune(part)) >= 4 && similarPassword(lower, part) {
			failures = append(failures, "Password is too similar to your account information.")
			break
		}
	}
	commonOnce.Do(loadCommonPasswords)
	if !s.options.DisableCommonPasswords && commonPasswords[strings.TrimSpace(lower)] {
		failures = append(failures, "Password is too common.")
	}
	numeric := p != ""
	for _, r := range p {
		if !unicode.IsDigit(r) {
			numeric = false
			break
		}
	}
	if numeric && !s.options.DisableNumericPasswords {
		failures = append(failures, "Password cannot be entirely numeric.")
	}
	for _, validator := range s.options.PasswordValidators {
		failures = append(failures, validator(ctx, p, u)...)
	}
	if s.options.Policy != nil {
		if e := s.options.Policy(ctx, p); e != nil {
			failures = append(failures, e.Error())
		}
	}
	if len(failures) > 0 {
		return failures
	}
	return nil
}

func similarPassword(password, attribute string) bool {
	a, b := []rune(password), []rune(attribute)
	if len(a) > 256 || len(b) > 256 {
		return false
	}
	if strings.Contains(password, attribute) && float64(len(b))/float64(len(a)) >= 0.5 {
		return true
	}
	if len(a) < 4 || len(b) < 4 {
		return false
	}
	max := len(a)
	if len(b) > max {
		max = len(b)
	}
	if float64(min(len(a), len(b)))/float64(max) < 0.7 {
		return false
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, ar := range a {
		curr[0] = i + 1
		for j, br := range b {
			cost := 0
			if ar != br {
				cost = 1
			}
			curr[j+1] = min(prev[j+1]+1, curr[j]+1, prev[j]+cost)
		}
		prev, curr = curr, prev
	}
	return 1-float64(prev[len(b)])/float64(max) >= 0.7
}
