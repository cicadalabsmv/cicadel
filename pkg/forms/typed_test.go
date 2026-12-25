package forms

import (
	"net/url"
	"regexp"
	"strconv"
	"testing"
	"time"
)

func TestTypedForms(t *testing.T) {
	def, err := New([]Field{Text(Options{Name: "email", Required: true, Widget: "email"}, Email), Integer(Options{Name: "age", Required: true}, Range[int64](1, 120)), Multiple(Options{Name: "tags", Choices: []Choice{{"a", "A"}, {"b", "B"}}}), Boolean(Options{Name: "consent"}, Accepted), Date(Options{Name: "date"}), Text(Options{Name: "password", Widget: "password"})}, func(b *Bound) Errors {
		age, _ := Value[int64](b, "age")
		if age < 18 {
			return Errors{"": "Adults only."}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if def.Initial().Valid() {
		t.Fatal("unbound form valid")
	}
	values := url.Values{"email": {"user@example.com"}, "age": {"24"}, "tags": {"a", "b"}, "consent": {"on"}, "date": {"2026-11-01"}, "password": {"secret"}}
	b := def.Bind(values)
	if !b.Valid() {
		t.Fatal(b.Errors())
	}
	age, ok := Value[int64](b, "age")
	if !ok || age != 24 {
		t.Fatal(age, ok)
	}
	date, ok := Value[time.Time](b, "date")
	if !ok || date.Day() != 1 {
		t.Fatal(date)
	}
	tags, _ := Value[[]string](b, "tags")
	tags[0] = "bad"
	fresh, _ := Value[[]string](b, "tags")
	if fresh[0] != "a" {
		t.Fatal("mutable clean data")
	}
	values.Set("email", "attacker")
	b.Values().Set("email", "mutated")
	if b.Values().Get("email") != "user@example.com" {
		t.Fatal("mutable raw")
	}
	for _, f := range b.Fields() {
		if f.Name == "password" && len(f.Values) > 0 {
			t.Fatal("password redisplay")
		}
		if f.Name == "tags" && !f.Multiple {
			t.Fatal("lost multiplicity")
		}
	}
	bad := def.Bind(url.Values{"email": {"invalid"}, "age": {"9223372036854775808"}, "tags": {"forged"}, "date": {"2026-02-30"}})
	if len(bad.Errors()) != 5 {
		t.Fatal(bad.Errors())
	}
	for _, v := range []url.Values{{"email": {"a", "b"}}, {"email": {"\xff"}}, {"tags": {"a", "a"}}} {
		if def.Bind(v).Valid() {
			t.Fatal("invalid accepted")
		}
	}
	values = url.Values{"email": {"user@example.com"}, "age": {"17"}, "consent": {"true"}}
	if def.Bind(values).Errors()[""] != "Adults only." {
		t.Fatal("cross field skipped")
	}
}
func TestValidators(t *testing.T) {
	if Email("Name <a@b.com>") == "" || WebURL("javascript:alert(1)") == "" || WebURL("https://example.com") != "" || Length(2, 3)("ހށނ") != "" || Pattern(regexp.MustCompile(`^[a-z]+$`), "letters")("3") != "letters" {
		t.Fatal("validator contract")
	}
	for _, field := range []Field{Number(Options{Name: "x"}), Timestamp(Options{Name: "x"}), Select(Options{Name: "x", Choices: []Choice{{"a", "A"}}})} {
		d, _ := New([]Field{field})
		if d.Bind(url.Values{"x": {"NaN"}}).Valid() {
			t.Fatal("bad typed input")
		}
	}
	if _, err := New([]Field{Text(Options{Name: "x"}), Text(Options{Name: "x"})}); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestNumberAndIntegerStepDefaults(t *testing.T) {
	def, err := New([]Field{
		Number(Options{Name: "price"}),
		Number(Options{Name: "custom_price", Step: "0.01"}),
		Number(Options{Name: "text_price", Widget: "text"}),
		Integer(Options{Name: "qty"}),
		Integer(Options{Name: "pack", Step: "5"}),
		Typed(Options{Name: "ratio", Widget: "number"}, func(s string) (float32, error) {
			if s == "" {
				return 0, nil
			}
			v, err := strconv.ParseFloat(s, 32)
			return float32(v), err
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	fields := def.Initial().Fields()
	want := []struct {
		name, widget, step string
	}{
		{"price", "number", "any"},
		{"custom_price", "number", "0.01"},
		{"text_price", "text", ""},
		{"qty", "number", ""},
		{"pack", "number", "5"},
		{"ratio", "number", "any"},
	}
	for i, w := range want {
		got := fields[i]
		if got.Name != w.name || got.Widget != w.widget || got.Step != w.step {
			t.Errorf("field %d (%s): got widget=%q step=%q, want widget=%q step=%q", i, got.Name, got.Widget, got.Step, w.widget, w.step)
		}
	}
	b := def.Bind(url.Values{"price": {"19.99"}, "custom_price": {"0.25"}, "text_price": {"1.5"}, "qty": {"3"}, "pack": {"10"}, "ratio": {"0.5"}})
	if !b.Valid() {
		t.Fatalf("expected valid decimal submission, got errors: %v", b.Errors())
	}
}
func FuzzTypedBinding(f *testing.F) {
	d, _ := New([]Field{Integer(Options{Name: "n"}), Text(Options{Name: "s"}, Length(0, 20))})
	f.Add("12", "text")
	f.Fuzz(func(t *testing.T, n, s string) {
		b := d.Bind(url.Values{"n": {n}, "s": {s}})
		b.Errors()
		b.Fields()
		b.Values()
	})
}
