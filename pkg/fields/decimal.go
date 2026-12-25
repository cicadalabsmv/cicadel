package fields

import (
	"bytes"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"strings"
)

// maxDecimalDigits bounds parsed input to PostgreSQL's numeric limits
// (131072 digits before the point and 16383 after), so hostile input cannot
// force arbitrarily large allocations.
const maxDecimalDigits = 131072 + 16383

var (
	bigOne = big.NewInt(1)
	bigTwo = big.NewInt(2)
	bigTen = big.NewInt(10)

	pow10Int64 = [19]int64{
		1,
		10,
		100,
		1_000,
		10_000,
		100_000,
		1_000_000,
		10_000_000,
		100_000_000,
		1_000_000_000,
		10_000_000_000,
		100_000_000_000,
		1_000_000_000_000,
		10_000_000_000_000,
		100_000_000_000_000,
		1_000_000_000_000_000,
		10_000_000_000_000_000,
		100_000_000_000_000_000,
		1_000_000_000_000_000_000,
	}

	pow10Big = [19]*big.Int{
		big.NewInt(1),
		big.NewInt(10),
		big.NewInt(100),
		big.NewInt(1_000),
		big.NewInt(10_000),
		big.NewInt(100_000),
		big.NewInt(1_000_000),
		big.NewInt(10_000_000),
		big.NewInt(100_000_000),
		big.NewInt(1_000_000_000),
		big.NewInt(10_000_000_000),
		big.NewInt(100_000_000_000),
		big.NewInt(1_000_000_000_000),
		big.NewInt(10_000_000_000_000),
		big.NewInt(100_000_000_000_000),
		big.NewInt(1_000_000_000_000_000),
		big.NewInt(10_000_000_000_000_000),
		big.NewInt(100_000_000_000_000_000),
		big.NewInt(1_000_000_000_000_000_000),
	}
)

func bigPow10(n int32) *big.Int {
	if n >= 0 && int(n) < len(pow10Big) {
		return pow10Big[n]
	}
	return new(big.Int).Exp(bigTen, big.NewInt(int64(n)), nil)
}

// Decimal is an exact base-10 number for PostgreSQL numeric columns, such as
// money stored as numeric(12,2). Its value is coef × 10^-scale. The zero value
// is 0. Decimals are immutable: every operation returns a new value, so they are
// safe to copy and share.
//
// String keeps the scale, as PostgreSQL does: "12.50" stays "12.50". Cmp and
// Equal compare numerically, so 12.5 equals 12.50.
type Decimal struct {
	small int64    // inline coefficient when coef == nil
	coef  *big.Int // non-nil only when the coefficient exceeds int64
	scale int32
}

// NewDecimal returns unscaled × 10^-scale; NewDecimal(1250, 2) is 12.50.
func NewDecimal(unscaled int64, scale int32) Decimal {
	if scale < 0 {
		panic("fields: negative decimal scale")
	}
	return Decimal{small: unscaled, scale: scale}
}

// DecimalFromInt returns the integer n with scale 0.
func DecimalFromInt(n int64) Decimal { return NewDecimal(n, 0) }

func fromBig(c *big.Int, scale int32) Decimal {
	if c.IsInt64() {
		return Decimal{small: c.Int64(), scale: scale}
	}
	return Decimal{coef: c, scale: scale}
}

// ParseDecimal parses a plain decimal literal: an optional sign, digits and an
// optional fractional part, such as "-12.50" or "7". Exponents, NaN and
// infinities are rejected because they cannot be stored exactly.
func ParseDecimal(s string) (Decimal, error) {
	text := s
	if len(text) > maxDecimalDigits+2 {
		return Decimal{}, fmt.Errorf("fields: decimal %.20q... is too long", s)
	}
	negative := false
	if text != "" && (text[0] == '+' || text[0] == '-') {
		negative = text[0] == '-'
		text = text[1:]
	}
	whole, frac, dotted := strings.Cut(text, ".")
	if whole == "" || dotted && frac == "" || !digitsOnly(whole) || !digitsOnly(frac) {
		return Decimal{}, fmt.Errorf("fields: invalid decimal %q", s)
	}
	// Strip leading zeros for fast-path inline int64 sizing.
	wTrim := whole
	for len(wTrim) > 1 && wTrim[0] == '0' {
		wTrim = wTrim[1:]
	}
	totalDigits := len(wTrim) + len(frac)
	if wTrim == "0" {
		// All leading zeros before decimal point; trim leading zeros from frac too.
		fTrim := frac
		for len(fTrim) > 0 && fTrim[0] == '0' {
			fTrim = fTrim[1:]
		}
		if len(fTrim) <= 18 {
			var acc int64
			for i := 0; i < len(fTrim); i++ {
				acc = acc*10 + int64(fTrim[i]-'0')
			}
			if negative {
				acc = -acc
			}
			return Decimal{small: acc, scale: int32(len(frac))}, nil
		}
	} else if totalDigits <= 18 {
		var acc int64
		for i := 0; i < len(wTrim); i++ {
			acc = acc*10 + int64(wTrim[i]-'0')
		}
		for i := 0; i < len(frac); i++ {
			acc = acc*10 + int64(frac[i]-'0')
		}
		if negative {
			acc = -acc
		}
		return Decimal{small: acc, scale: int32(len(frac))}, nil
	}

	var combined string
	if frac == "" {
		combined = whole
	} else {
		combined = whole + frac
	}
	coef, ok := new(big.Int).SetString(combined, 10)
	if !ok {
		return Decimal{}, fmt.Errorf("fields: invalid decimal %q", s)
	}
	if negative {
		coef.Neg(coef)
	}
	return fromBig(coef, int32(len(frac))), nil
}

func parseDecimalBytes(raw []byte) (Decimal, error) {
	if len(raw) > maxDecimalDigits+2 {
		return Decimal{}, fmt.Errorf("fields: decimal %.20q... is too long", string(raw))
	}
	text := raw
	negative := false
	if len(text) > 0 && (text[0] == '+' || text[0] == '-') {
		negative = text[0] == '-'
		text = text[1:]
	}
	dot := bytes.IndexByte(text, '.')
	var whole, frac []byte
	dotted := dot >= 0
	if dotted {
		whole = text[:dot]
		frac = text[dot+1:]
	} else {
		whole = text
	}
	if len(whole) == 0 || (dotted && len(frac) == 0) || !digitsOnlyBytes(whole) || !digitsOnlyBytes(frac) {
		return Decimal{}, fmt.Errorf("fields: invalid decimal %q", string(raw))
	}
	wTrim := whole
	for len(wTrim) > 1 && wTrim[0] == '0' {
		wTrim = wTrim[1:]
	}
	if len(wTrim) == 1 && wTrim[0] == '0' {
		fTrim := frac
		for len(fTrim) > 0 && fTrim[0] == '0' {
			fTrim = fTrim[1:]
		}
		if len(fTrim) <= 18 {
			var acc int64
			for i := 0; i < len(fTrim); i++ {
				acc = acc*10 + int64(fTrim[i]-'0')
			}
			if negative {
				acc = -acc
			}
			return Decimal{small: acc, scale: int32(len(frac))}, nil
		}
	} else if len(wTrim)+len(frac) <= 18 {
		var acc int64
		for i := 0; i < len(wTrim); i++ {
			acc = acc*10 + int64(wTrim[i]-'0')
		}
		for i := 0; i < len(frac); i++ {
			acc = acc*10 + int64(frac[i]-'0')
		}
		if negative {
			acc = -acc
		}
		return Decimal{small: acc, scale: int32(len(frac))}, nil
	}
	return ParseDecimal(string(raw))
}

// MustParseDecimal is ParseDecimal for trusted constants; it panics on error.
func MustParseDecimal(s string) Decimal {
	d, err := ParseDecimal(s)
	if err != nil {
		panic(err)
	}
	return d
}

func digitsOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func digitsOnlyBytes(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] < '0' || b[i] > '9' {
			return false
		}
	}
	return true
}

func (d Decimal) bigVal() *big.Int {
	if d.coef != nil {
		return d.coef
	}
	return big.NewInt(d.small)
}

func mulPow10Int64(v int64, exp int32) (int64, bool) {
	if v == 0 || exp == 0 {
		return v, true
	}
	if exp < 0 || int(exp) >= len(pow10Int64) {
		return 0, false
	}
	factor := pow10Int64[exp]
	if v > 0 {
		if v > math.MaxInt64/factor {
			return 0, false
		}
		return v * factor, true
	}
	if v < math.MinInt64/factor {
		return 0, false
	}
	return v * factor, true
}

// rescaleReadOnly returns the coefficient of d at scale >= d.scale without
// copying when scale == d.scale and d.coef != nil. Callers must not mutate it.
func (d Decimal) rescaleReadOnly(scale int32) *big.Int {
	if scale == d.scale {
		return d.bigVal()
	}
	return new(big.Int).Mul(d.bigVal(), bigPow10(scale-d.scale))
}

// rescale returns an owned *big.Int coefficient of d at scale >= d.scale.
func (d Decimal) rescale(scale int32) *big.Int {
	if scale == d.scale {
		if d.coef != nil {
			return new(big.Int).Set(d.coef)
		}
		return big.NewInt(d.small)
	}
	return new(big.Int).Mul(d.bigVal(), bigPow10(scale-d.scale))
}

// Scale returns the number of digits after the decimal point.
func (d Decimal) Scale() int32 { return d.scale }

// Sign returns -1, 0 or +1.
func (d Decimal) Sign() int {
	if d.coef != nil {
		return d.coef.Sign()
	}
	if d.small < 0 {
		return -1
	}
	if d.small > 0 {
		return 1
	}
	return 0
}

// IsZero reports whether d is numerically zero.
func (d Decimal) IsZero() bool { return d.Sign() == 0 }

func addInt64Checked(a, b int64) (int64, bool) {
	sum := a + b
	if (b > 0 && sum < a) || (b < 0 && sum > a) {
		return 0, false
	}
	return sum, true
}

func subInt64Checked(a, b int64) (int64, bool) {
	diff := a - b
	if (b > 0 && diff > a) || (b < 0 && diff < a) {
		return 0, false
	}
	return diff, true
}

func mulInt64Checked(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if a == math.MinInt64 && b == -1 || b == math.MinInt64 && a == -1 {
		return 0, false
	}
	neg := (a < 0) != (b < 0)
	var ua, ub uint64
	if a < 0 {
		ua = uint64(-a)
	} else {
		ua = uint64(a)
	}
	if b < 0 {
		ub = uint64(-b)
	} else {
		ub = uint64(b)
	}
	hi, lo := bits.Mul64(ua, ub)
	if hi != 0 {
		return 0, false
	}
	if neg {
		if lo > 1<<63 {
			return 0, false
		}
		if lo == 1<<63 {
			return math.MinInt64, true
		}
		return -int64(lo), true
	}
	if lo > math.MaxInt64 {
		return 0, false
	}
	return int64(lo), true
}

// Add returns d + e at the larger of the two scales.
func (d Decimal) Add(e Decimal) Decimal {
	scale := max(d.scale, e.scale)
	if d.coef == nil && e.coef == nil {
		if a, ok1 := mulPow10Int64(d.small, scale-d.scale); ok1 {
			if b, ok2 := mulPow10Int64(e.small, scale-e.scale); ok2 {
				if sum, ok3 := addInt64Checked(a, b); ok3 {
					return Decimal{small: sum, scale: scale}
				}
			}
		}
	}
	return fromBig(new(big.Int).Add(d.rescaleReadOnly(scale), e.rescaleReadOnly(scale)), scale)
}

// Sub returns d - e at the larger of the two scales.
func (d Decimal) Sub(e Decimal) Decimal {
	scale := max(d.scale, e.scale)
	if d.coef == nil && e.coef == nil {
		if a, ok1 := mulPow10Int64(d.small, scale-d.scale); ok1 {
			if b, ok2 := mulPow10Int64(e.small, scale-e.scale); ok2 {
				if diff, ok3 := subInt64Checked(a, b); ok3 {
					return Decimal{small: diff, scale: scale}
				}
			}
		}
	}
	return fromBig(new(big.Int).Sub(d.rescaleReadOnly(scale), e.rescaleReadOnly(scale)), scale)
}

// Mul returns d × e exactly; its scale is the sum of both scales.
func (d Decimal) Mul(e Decimal) Decimal {
	scale := d.scale + e.scale
	if d.coef == nil && e.coef == nil {
		if prod, ok := mulInt64Checked(d.small, e.small); ok {
			return Decimal{small: prod, scale: scale}
		}
	}
	return fromBig(new(big.Int).Mul(d.bigVal(), e.bigVal()), scale)
}

// Neg returns -d.
func (d Decimal) Neg() Decimal {
	if d.coef == nil && d.small != math.MinInt64 {
		return Decimal{small: -d.small, scale: d.scale}
	}
	return fromBig(new(big.Int).Neg(d.bigVal()), d.scale)
}

// Abs returns |d|.
func (d Decimal) Abs() Decimal {
	if d.coef == nil {
		if d.small >= 0 {
			return d
		}
		if d.small != math.MinInt64 {
			return Decimal{small: -d.small, scale: d.scale}
		}
	}
	return fromBig(new(big.Int).Abs(d.bigVal()), d.scale)
}

// Cmp compares numerically and returns -1, 0 or +1.
func (d Decimal) Cmp(e Decimal) int {
	if d.coef == nil && e.coef == nil {
		if d.scale == e.scale {
			if d.small < e.small {
				return -1
			}
			if d.small > e.small {
				return 1
			}
			return 0
		}
		scale := max(d.scale, e.scale)
		if a, ok1 := mulPow10Int64(d.small, scale-d.scale); ok1 {
			if b, ok2 := mulPow10Int64(e.small, scale-e.scale); ok2 {
				if a < b {
					return -1
				}
				if a > b {
					return 1
				}
				return 0
			}
		}
	}
	scale := max(d.scale, e.scale)
	return d.rescaleReadOnly(scale).Cmp(e.rescaleReadOnly(scale))
}

// Equal reports whether d and e are numerically equal.
func (d Decimal) Equal(e Decimal) bool { return d.Cmp(e) == 0 }

// Round returns d with exactly places digits after the point, rounding half
// away from zero as PostgreSQL's round(numeric, int) does.
func (d Decimal) Round(places int32) Decimal {
	if places < 0 {
		panic("fields: negative decimal places")
	}
	if places >= d.scale {
		if d.coef == nil {
			if scaled, ok := mulPow10Int64(d.small, places-d.scale); ok {
				return Decimal{small: scaled, scale: places}
			}
		}
		return fromBig(d.rescale(places), places)
	}
	diff := d.scale - places
	if d.coef == nil && int(diff) < len(pow10Int64) {
		divisor := pow10Int64[diff]
		q := d.small / divisor
		r := d.small % divisor
		if r != 0 {
			var absR uint64
			if r < 0 {
				absR = uint64(-r)
			} else {
				absR = uint64(r)
			}
			if absR >= uint64(divisor)-absR {
				if d.small < 0 {
					q--
				} else {
					q++
				}
			}
		}
		return Decimal{small: q, scale: places}
	}
	divisor := bigPow10(diff)
	q, r := new(big.Int).QuoRem(d.bigVal(), divisor, new(big.Int))
	if r.Sign() != 0 {
		r.Abs(r)
		r.Mul(r, bigTwo)
		if r.Cmp(divisor) >= 0 {
			if d.Sign() < 0 {
				q.Sub(q, bigOne)
			} else {
				q.Add(q, bigOne)
			}
		}
	}
	return fromBig(q, places)
}

func (d Decimal) appendFormatted(dst []byte) []byte {
	var digitStack [64]byte
	var digits []byte
	neg := false
	if d.coef == nil {
		if d.small < 0 {
			neg = true
			if d.small == math.MinInt64 {
				digits = append(digitStack[:0], "9223372036854775808"...)
			} else {
				digits = strconv.AppendInt(digitStack[:0], -d.small, 10)
			}
		} else {
			digits = strconv.AppendInt(digitStack[:0], d.small, 10)
		}
	} else {
		neg = d.coef.Sign() < 0
		digits = d.coef.Append(digitStack[:0], 10)
		if len(digits) > 0 && digits[0] == '-' {
			digits = digits[1:]
		}
	}
	if neg {
		dst = append(dst, '-')
	}
	if d.scale == 0 {
		return append(dst, digits...)
	}
	scale := int(d.scale)
	if len(digits) <= scale {
		dst = append(dst, '0', '.')
		for i := 0; i < scale-len(digits); i++ {
			dst = append(dst, '0')
		}
		return append(dst, digits...)
	}
	point := len(digits) - scale
	dst = append(dst, digits[:point]...)
	dst = append(dst, '.')
	return append(dst, digits[point:]...)
}

// String formats d with its scale, such as "-12.50".
func (d Decimal) String() string {
	var buf [64]byte
	return string(d.appendFormatted(buf[:0]))
}

// GormDataType reports PostgreSQL numeric. Declare money columns with an
// explicit precision and scale, for example gorm:"type:numeric(12,2)".
func (Decimal) GormDataType() string { return "numeric" }

// Value stores the decimal as its exact text form.
func (d Decimal) Value() (driver.Value, error) { return d.String(), nil }

// Scan reads PostgreSQL numeric text. NULL is rejected; use *Decimal for a
// nullable column.
func (d *Decimal) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		return errors.New("fields: cannot scan NULL into Decimal; use *fields.Decimal")
	case string:
		parsed, err := ParseDecimal(v)
		if err != nil {
			return err
		}
		*d = parsed
		return nil
	case []byte:
		parsed, err := parseDecimalBytes(v)
		if err != nil {
			return err
		}
		*d = parsed
		return nil
	case int64:
		*d = DecimalFromInt(v)
		return nil
	default:
		return fmt.Errorf("fields: cannot scan %T into Decimal", src)
	}
}

// MarshalText returns String.
func (d Decimal) MarshalText() ([]byte, error) {
	return d.appendFormatted(make([]byte, 0, 24)), nil
}

// AppendText appends the formatted decimal to dst (encoding.TextAppender).
func (d Decimal) AppendText(dst []byte) ([]byte, error) {
	return d.appendFormatted(dst), nil
}

// UnmarshalText parses a decimal literal.
func (d *Decimal) UnmarshalText(text []byte) error {
	parsed, err := parseDecimalBytes(text)
	if err != nil {
		return err
	}
	*d = parsed
	return nil
}

// MarshalJSON encodes d as a JSON string so no client parses it as a float.
func (d Decimal) MarshalJSON() ([]byte, error) {
	out := make([]byte, 0, 26)
	out = append(out, '"')
	out = d.appendFormatted(out)
	out = append(out, '"')
	return out, nil
}

// UnmarshalJSON accepts a JSON string or a plain JSON number without an
// exponent. JSON null leaves d unchanged.
func (d *Decimal) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		return nil
	}
	if len(data) >= 2 && data[0] == '"' && data[len(data)-1] == '"' {
		data = data[1 : len(data)-1]
	}
	return d.UnmarshalText(data)
}
