package fields

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

var (
	_ sql.Scanner   = (*Decimal)(nil)
	_ driver.Valuer = Decimal{}
	_ sql.Scanner   = (*UUID)(nil)
	_ driver.Valuer = UUID{}
	_ sql.Scanner   = (*JSON[int])(nil)
	_ driver.Valuer = JSON[int]{}
	_ sql.Scanner   = (*Int64Array)(nil)
	_ driver.Valuer = Int64Array{}
	_ sql.Scanner   = (*TextArray)(nil)
	_ driver.Valuer = TextArray{}
)

func TestDecimalParseAndFormat(t *testing.T) {
	for in, want := range map[string]string{
		"0": "0", "12.50": "12.50", "-12.50": "-12.50", "+7": "7", "0.001": "0.001",
		"-0.05": "-0.05", "000123.4500": "123.4500", "-0": "0",
		"123456789012345678901234567890.123456789": "123456789012345678901234567890.123456789",
	} {
		d, err := ParseDecimal(in)
		if err != nil || d.String() != want {
			t.Errorf("ParseDecimal(%q) = %s, %v; want %s", in, d, err, want)
		}
	}
	for _, in := range []string{"", "-", ".5", "5.", "1e5", "NaN", "Infinity", "1,5", " 1", "1.2.3", "0x10", "--1", strings.Repeat("9", maxDecimalDigits+3)} {
		if d, err := ParseDecimal(in); err == nil {
			t.Errorf("ParseDecimal(%.30q) accepted as %s", in, d)
		}
	}
	if (Decimal{}).String() != "0" || !(Decimal{}).IsZero() {
		t.Fatal("zero value is not 0")
	}
	if NewDecimal(5, 3).String() != "0.005" || NewDecimal(-1250, 2).String() != "-12.50" || DecimalFromInt(42).String() != "42" {
		t.Fatal("constructors")
	}
}

func TestDecimalArithmetic(t *testing.T) {
	a, b := MustParseDecimal("10.25"), MustParseDecimal("0.1")
	checks := map[string]Decimal{
		"10.35":   a.Add(b),
		"10.15":   a.Sub(b),
		"1.025":   a.Mul(b),
		"-10.25":  a.Neg(),
		"10.25":   a.Neg().Abs(),
		"0.30":    MustParseDecimal("0.1").Add(MustParseDecimal("0.20")),
		"1.03":    MustParseDecimal("1.025").Round(2),
		"-1.03":   MustParseDecimal("-1.025").Round(2),
		"1.02":    MustParseDecimal("1.0249").Round(2),
		"3":       MustParseDecimal("2.5").Round(0),
		"12.5000": MustParseDecimal("12.5").Round(4),
	}
	for want, got := range checks {
		if got.String() != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if !MustParseDecimal("12.5").Equal(MustParseDecimal("12.50")) || MustParseDecimal("2").Cmp(MustParseDecimal("10.00")) != -1 || MustParseDecimal("-1").Sign() != -1 {
		t.Fatal("comparison")
	}
	// Operations never mutate their operands.
	x := MustParseDecimal("1.5")
	_ = x.Add(x).Mul(x).Neg().Round(0)
	if x.String() != "1.5" {
		t.Fatal("operand mutated", x)
	}
}

func TestDecimalDatabaseAndJSON(t *testing.T) {
	var d Decimal
	for _, src := range []any{"12.50", []byte("12.50")} {
		if err := d.Scan(src); err != nil || d.String() != "12.50" {
			t.Fatal(src, d, err)
		}
	}
	if err := d.Scan(int64(-3)); err != nil || d.String() != "-3" {
		t.Fatal(d, err)
	}
	for _, src := range []any{nil, 1.5, "NaN", true} {
		if err := d.Scan(src); err == nil {
			t.Errorf("scanned %v", src)
		}
	}
	if v, _ := MustParseDecimal("9.90").Value(); v != "9.90" {
		t.Fatal(v)
	}
	type payload struct {
		Price Decimal  `json:"price"`
		Tax   *Decimal `json:"tax"`
	}
	b, _ := json.Marshal(payload{Price: MustParseDecimal("19.99")})
	if string(b) != `{"price":"19.99","tax":null}` {
		t.Fatal(string(b))
	}
	var p payload
	if err := json.Unmarshal([]byte(`{"price":19.990,"tax":"0.5"}`), &p); err != nil || p.Price.String() != "19.990" || p.Tax.String() != "0.5" {
		t.Fatal(p, err)
	}
	for _, bad := range []string{`{"price":1e3}`, `{"price":"x"}`, `{"price":true}`} {
		if err := json.Unmarshal([]byte(bad), &p); err == nil {
			t.Error("accepted", bad)
		}
	}
	if (Decimal{}).GormDataType() != "numeric" {
		t.Fatal("data type")
	}
}

func TestUUID(t *testing.T) {
	const canonical = "0190f2a4-1b2c-7d3e-8f40-123456789abc"
	u, err := ParseUUID(canonical)
	if err != nil || u.String() != canonical {
		t.Fatal(u, err)
	}
	for _, in := range []string{"0190F2A4-1B2C-7D3E-8F40-123456789ABC", "0190f2a41b2c7d3e8f40123456789abc"} {
		if v, err := ParseUUID(in); err != nil || v != u {
			t.Error(in, v, err)
		}
	}
	for _, in := range []string{"", "0190f2a4-1b2c-7d3e-8f40-123456789ab", "0190f2a4_1b2c-7d3e-8f40-123456789abc", "zz90f2a4-1b2c-7d3e-8f40-123456789abc", "{0190f2a4-1b2c-7d3e-8f40-123456789abc}"} {
		if _, err := ParseUUID(in); err == nil {
			t.Error("accepted", in)
		}
	}
	var s UUID
	for _, src := range []any{canonical, []byte(canonical), u[:]} {
		if err := s.Scan(src); err != nil || s != u {
			t.Fatal(src, s, err)
		}
	}
	for _, src := range []any{nil, 7, "nope"} {
		if err := s.Scan(src); err == nil {
			t.Error("scanned", src)
		}
	}
	if v, _ := u.Value(); v != canonical {
		t.Fatal(v)
	}
	b, _ := json.Marshal(map[string]UUID{"id": u})
	var back map[string]UUID
	if err := json.Unmarshal(b, &back); err != nil || back["id"] != u || string(b) != `{"id":"`+canonical+`"}` {
		t.Fatal(string(b), err)
	}
	r, v7 := NewUUID(), NewUUIDv7()
	if r == v7 || r.IsZero() || !(UUID{}).IsZero() || r[6]>>4 != 4 || v7[6]>>4 != 7 || r[8]>>6 != 2 || v7[8]>>6 != 2 {
		t.Fatal(r, v7)
	}
	if later := NewUUIDv7(); later.String()[:8] < v7.String()[:8] {
		t.Fatal("v7 timestamps went backwards")
	}
	if (UUID{}).GormDataType() != "uuid" {
		t.Fatal("data type")
	}
}

type prefs struct {
	Theme string   `json:"theme"`
	Tags  []string `json:"tags,omitempty"`
}

func TestJSON(t *testing.T) {
	j := NewJSON(prefs{Theme: "dark", Tags: []string{"a"}})
	v, err := j.Value()
	if err != nil || v != `{"theme":"dark","tags":["a"]}` {
		t.Fatal(v, err)
	}
	var got JSON[prefs]
	for _, src := range []any{v, []byte(v.(string))} {
		got = JSON[prefs]{Data: prefs{Theme: "stale", Tags: []string{"old"}}}
		if err := got.Scan(src); err != nil || !reflect.DeepEqual(got.Data, j.Data) {
			t.Fatal(got, err)
		}
	}
	// Scanning replaces the whole value instead of merging into stale fields.
	got = JSON[prefs]{Data: prefs{Theme: "stale", Tags: []string{"old"}}}
	if err := got.Scan(`{"theme":"light"}`); err != nil || got.Data.Tags != nil {
		t.Fatal(got)
	}
	if err := got.Scan(nil); err != nil || got.Data.Theme != "" {
		t.Fatal(got, err)
	}
	if err := got.Scan(`{"theme":`); err == nil {
		t.Fatal("scanned invalid JSON")
	}
	if err := got.Scan(3); err == nil {
		t.Fatal("scanned int")
	}
	if _, err := NewJSON(make(chan int)).Value(); err == nil {
		t.Fatal("encoded a channel")
	}
	out, _ := json.Marshal(struct{ P JSON[prefs] }{j})
	if string(out) != `{"P":{"theme":"dark","tags":["a"]}}` {
		t.Fatal(string(out))
	}
	var in struct{ P JSON[map[string]int] }
	if err := json.Unmarshal([]byte(`{"P":{"n":1}}`), &in); err != nil || in.P.Data["n"] != 1 {
		t.Fatal(in, err)
	}
	if (JSON[prefs]{}).GormDataType() != "jsonb" {
		t.Fatal("data type")
	}
}

func TestInt64Array(t *testing.T) {
	if v, _ := (Int64Array{1, -2, 9223372036854775807}).Value(); v != "{1,-2,9223372036854775807}" {
		t.Fatal(v)
	}
	if v, _ := Int64Array(nil).Value(); v != "{}" {
		t.Fatal(v)
	}
	var a Int64Array
	for src, want := range map[string]Int64Array{"{}": {}, "{1,2,3}": {1, 2, 3}, `{ 4 , "5" }`: {4, 5}, "{-9223372036854775808}": {-9223372036854775808}} {
		if err := a.Scan([]byte(src)); err != nil || !reflect.DeepEqual(a, want) {
			t.Errorf("Scan(%s) = %v, %v", src, a, err)
		}
	}
	if err := a.Scan(nil); err != nil || a != nil {
		t.Fatal(a, err)
	}
	for _, src := range []string{"", "1,2", "{1,NULL}", "{1,,2}", "{{1,2},{3,4}}", "[0:1]={1,2}", "{1.5}", "{9223372036854775808}", "{1,2", "{1,}", "{,1}"} {
		if err := a.Scan(src); err == nil {
			t.Errorf("Scan(%q) accepted as %v", src, a)
		}
	}
	if (Int64Array{}).GormDataType() != "bigint[]" {
		t.Fatal("data type")
	}
}

func TestTextArray(t *testing.T) {
	values := TextArray{"plain", "with space", `quote"d`, `back\slash`, "", "NULL", "a,b", "{x}"}
	v, err := values.Value()
	if err != nil || v != `{"plain","with space","quote\"d","back\\slash","","NULL","a,b","{x}"}` {
		t.Fatal(v, err)
	}
	var a TextArray
	if err := a.Scan(v); err != nil || !reflect.DeepEqual(a, values) {
		t.Fatal(a, err)
	}
	// PostgreSQL's own output leaves simple elements bare.
	if err := a.Scan(`{plain,"with space",unicode✓," lead"}`); err != nil || !reflect.DeepEqual(a, TextArray{"plain", "with space", "unicode✓", " lead"}) {
		t.Fatal(a, err)
	}
	for _, src := range []string{`{NULL}`, `{null}`, `{"unterminated}`, `{"a"b}`, `{"a\}`, `{a"b}`} {
		if err := a.Scan(src); err == nil {
			t.Errorf("Scan(%q) accepted as %q", src, a)
		}
	}
	if _, err := (TextArray{"nul\x00"}).Value(); err == nil {
		t.Fatal("encoded NUL")
	}
	if (TextArray{}).GormDataType() != "text[]" {
		t.Fatal("data type")
	}
}

func FuzzParseArray(f *testing.F) {
	for _, seed := range []string{"{}", "{1,2}", `{"a\"b",c}`, `{"x",NULL}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		elements, err := parseArray(s)
		if err != nil {
			return
		}
		// Whatever parses must survive an encode/parse round trip.
		if strings.ContainsRune(strings.Join(elements, ""), 0) {
			return
		}
		v, err := TextArray(elements).Value()
		if err != nil {
			t.Fatal(err)
		}
		again, err := parseArray(v.(string))
		if err != nil || !reflect.DeepEqual(again, elements) {
			t.Fatalf("round trip %q -> %q -> %q, %v", s, v, again, err)
		}
	})
}

func BenchmarkFieldsCodecs(b *testing.B) {
	b.Run("Int64ArrayScan20", func(b *testing.B) {
		raw := "{101,102,103,104,105,106,107,108,109,110,111,112,113,114,115,116,117,118,119,120}"
		var a Int64Array
		for range b.N {
			_ = a.Scan(raw)
		}
	})
	b.Run("Int64ArrayValue20", func(b *testing.B) {
		a := Int64Array{101, 102, 103, 104, 105, 106, 107, 108, 109, 110, 111, 112, 113, 114, 115, 116, 117, 118, 119, 120}
		for range b.N {
			_, _ = a.Value()
		}
	})
	b.Run("TextArrayScan10", func(b *testing.B) {
		raw := "{alpha,beta,gamma,delta,epsilon,zeta,eta,theta,iota,kappa}"
		var a TextArray
		for range b.N {
			_ = a.Scan(raw)
		}
	})
	b.Run("DecimalScan", func(b *testing.B) {
		var d Decimal
		for range b.N {
			_ = d.Scan("12345.67")
		}
	})
	b.Run("DecimalUnmarshalJSON", func(b *testing.B) {
		raw := []byte(`"12345.67"`)
		var d Decimal
		for range b.N {
			_ = d.UnmarshalJSON(raw)
		}
	})
	b.Run("DecimalCmpSameScale", func(b *testing.B) {
		a := MustParseDecimal("12345.67")
		c := MustParseDecimal("12345.68")
		for range b.N {
			_ = a.Cmp(c)
		}
	})
	b.Run("DecimalRound", func(b *testing.B) {
		a := MustParseDecimal("12345.6789")
		for range b.N {
			_ = a.Round(2)
		}
	})
	b.Run("UUIDUnmarshalText", func(b *testing.B) {
		raw := []byte("550e8400-e29b-41d4-a716-446655440000")
		var u UUID
		for range b.N {
			_ = u.UnmarshalText(raw)
		}
	})
}
