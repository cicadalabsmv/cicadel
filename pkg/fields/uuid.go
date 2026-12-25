package fields

import (
	"crypto/rand"
	"database/sql/driver"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// UUID is a 128-bit identifier stored in a PostgreSQL uuid column. The zero
// value is the nil UUID 00000000-0000-0000-0000-000000000000.
type UUID [16]byte

// NewUUID returns a random (version 4) UUID.
func NewUUID() UUID {
	var u UUID
	_, _ = rand.Read(u[:]) // crypto/rand.Read never returns an error.
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return u
}

// NewUUIDv7 returns a time-ordered (version 7) UUID: a 48-bit Unix millisecond
// timestamp followed by random bits. Values created in later milliseconds sort
// after earlier ones, which keeps primary-key indexes compact; order within one
// millisecond is random.
func NewUUIDv7() UUID {
	var u UUID
	_, _ = rand.Read(u[6:]) // crypto/rand.Read never returns an error.
	var ms [8]byte
	binary.BigEndian.PutUint64(ms[:], uint64(time.Now().UnixMilli()))
	copy(u[:6], ms[2:])
	u[6] = u[6]&0x0f | 0x70
	u[8] = u[8]&0x3f | 0x80
	return u
}

func fromHexNibble(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func decodeHexPair(hi, lo byte) (byte, bool) {
	a, ok1 := fromHexNibble(hi)
	b, ok2 := fromHexNibble(lo)
	return (a << 4) | b, ok1 && ok2
}

// ParseUUID parses the canonical form xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx,
// in either case, or the same 32 hex digits without hyphens.
func ParseUUID(s string) (UUID, error) {
	var u UUID
	switch len(s) {
	case 36:
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return u, fmt.Errorf("fields: invalid UUID %q", s)
		}
		offsets := [16]int{0, 2, 4, 6, 9, 11, 14, 16, 19, 21, 24, 26, 28, 30, 32, 34}
		for i, off := range offsets {
			b, ok := decodeHexPair(s[off], s[off+1])
			if !ok {
				return UUID{}, fmt.Errorf("fields: invalid UUID %q", s)
			}
			u[i] = b
		}
		return u, nil
	case 32:
		for i := 0; i < 16; i++ {
			b, ok := decodeHexPair(s[i*2], s[i*2+1])
			if !ok {
				return UUID{}, fmt.Errorf("fields: invalid UUID %q", s)
			}
			u[i] = b
		}
		return u, nil
	default:
		return u, fmt.Errorf("fields: invalid UUID %q", s)
	}
}

func parseUUIDBytes(s []byte) (UUID, error) {
	var u UUID
	switch len(s) {
	case 36:
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return u, fmt.Errorf("fields: invalid UUID %q", string(s))
		}
		offsets := [16]int{0, 2, 4, 6, 9, 11, 14, 16, 19, 21, 24, 26, 28, 30, 32, 34}
		for i, off := range offsets {
			b, ok := decodeHexPair(s[off], s[off+1])
			if !ok {
				return UUID{}, fmt.Errorf("fields: invalid UUID %q", string(s))
			}
			u[i] = b
		}
		return u, nil
	case 32:
		for i := 0; i < 16; i++ {
			b, ok := decodeHexPair(s[i*2], s[i*2+1])
			if !ok {
				return UUID{}, fmt.Errorf("fields: invalid UUID %q", string(s))
			}
			u[i] = b
		}
		return u, nil
	default:
		return u, fmt.Errorf("fields: invalid UUID %q", string(s))
	}
}

func (u UUID) encodeCanonical(dst []byte) {
	hex.Encode(dst[0:8], u[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], u[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], u[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], u[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], u[10:16])
}

// MustParseUUID is ParseUUID for trusted constants; it panics on error.
func MustParseUUID(s string) UUID {
	u, err := ParseUUID(s)
	if err != nil {
		panic(err)
	}
	return u
}

// IsZero reports whether u is the nil UUID.
func (u UUID) IsZero() bool { return u == UUID{} }

// String returns the canonical lowercase form.
func (u UUID) String() string {
	var b [36]byte
	u.encodeCanonical(b[:])
	return string(b[:])
}

// GormDataType reports PostgreSQL uuid.
func (UUID) GormDataType() string { return "uuid" }

// Value stores the canonical text form.
func (u UUID) Value() (driver.Value, error) { return u.String(), nil }

// Scan reads a uuid as text or as 16 raw bytes. NULL is rejected; use *UUID
// for a nullable column.
func (u *UUID) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		return errors.New("fields: cannot scan NULL into UUID; use *fields.UUID")
	case string:
		parsed, err := ParseUUID(v)
		if err != nil {
			return err
		}
		*u = parsed
		return nil
	case []byte:
		if len(v) == 16 {
			copy(u[:], v)
			return nil
		}
		parsed, err := parseUUIDBytes(v)
		if err != nil {
			return err
		}
		*u = parsed
		return nil
	}
	return fmt.Errorf("fields: cannot scan %T into UUID", src)
}

// MarshalText returns the canonical form; JSON encodes it as a string.
func (u UUID) MarshalText() ([]byte, error) {
	out := make([]byte, 36)
	u.encodeCanonical(out)
	return out, nil
}

// AppendText appends the canonical lowercase UUID to dst (encoding.TextAppender).
func (u UUID) AppendText(dst []byte) ([]byte, error) {
	var b [36]byte
	u.encodeCanonical(b[:])
	return append(dst, b[:]...), nil
}

// UnmarshalText parses the forms ParseUUID accepts.
func (u *UUID) UnmarshalText(text []byte) error {
	parsed, err := parseUUIDBytes(text)
	if err != nil {
		return err
	}
	*u = parsed
	return nil
}
