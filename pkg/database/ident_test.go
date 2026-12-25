package database

import (
	"strings"
	"testing"
)

func TestIdentValidationAndQuoting(t *testing.T) {
	for _, ok := range []string{"articles", "user_id", "_private", "Col1", "t$1", strings.Repeat("a", MaxIdentBytes)} {
		if !ValidIdent(ok) {
			t.Fatalf("ValidIdent(%q) = false, want true", ok)
		}
		q, err := QuoteIdent(ok)
		if err != nil || q != `"`+ok+`"` {
			t.Fatalf("QuoteIdent(%q) = (%q, %v)", ok, q, err)
		}
	}

	for _, bad := range []string{
		"",
		"1col",
		"a-b",
		"a b",
		`a"b`,
		"a; DROP TABLE users;--",
		"public.articles",
		"col\x00name",
		"café",
		strings.Repeat("a", MaxIdentBytes+1),
	} {
		if ValidIdent(bad) {
			t.Fatalf("ValidIdent(%q) = true, want false", bad)
		}
		if _, err := QuoteIdent(bad); err == nil {
			t.Fatalf("QuoteIdent(%q) unexpectedly succeeded", bad)
		}
	}

	got, err := QuoteQualified("public", "articles", "title")
	if err != nil || got != `"public"."articles"."title"` {
		t.Fatalf("QuoteQualified = (%q, %v)", got, err)
	}
	if _, err := QuoteQualified(); err == nil {
		t.Fatal("empty QuoteQualified accepted")
	}
	if _, err := QuoteQualified("a", "b", "c", "d"); err == nil {
		t.Fatal("4-part QuoteQualified accepted")
	}
	if _, err := QuoteQualified("public", "bad;ident"); err == nil {
		t.Fatal("unsafe QuoteQualified accepted")
	}
}

func FuzzQuoteIdent(f *testing.F) {
	f.Add("articles")
	f.Add(`a"; DROP TABLE x; --`)
	f.Add("_col_1")
	f.Add("")
	f.Fuzz(func(t *testing.T, name string) {
		q, err := QuoteIdent(name)
		if err != nil {
			return
		}
		if !strings.HasPrefix(q, `"`) || !strings.HasSuffix(q, `"`) {
			t.Fatalf("unquoted output %q", q)
		}
		inner := q[1 : len(q)-1]
		if len(inner) == 0 || len(inner) > MaxIdentBytes || strings.ContainsAny(inner, "\";' \t\r\n\x00.-") {
			t.Fatalf("unsafe identifier accepted: %q", inner)
		}
	})
}
