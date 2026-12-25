package apptest

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestDecodeJSON(t *testing.T) {
	for _, doc := range []string{`{} {}`, `true false`, `{"x":`, `null trailing`, ``} {
		if _, err := decodeJSON([]byte(doc)); err == nil {
			t.Errorf("accepted %q", doc)
		}
	}
	a, _ := decodeJSON([]byte(`9007199254740992`))
	b, _ := decodeJSON([]byte(`9007199254740993`))
	if a == b {
		t.Fatal("large integer precision lost")
	}
}

// Embed testing.TB to retain its private marker, overriding only calls used by
// assertions so negative cases can verify failures without failing this suite.
type assertionSpy struct {
	testing.TB
	errors []string
}

func (s *assertionSpy) Helper() {}
func (s *assertionSpy) Errorf(format string, args ...any) {
	s.errors = append(s.errors, fmt.Sprintf(format, args...))
}
func (s *assertionSpy) Fatalf(format string, args ...any) {
	s.Errorf(format, args...)
	panic("assertion fatal")
}

func TestAssertionsRejectWrongResults(t *testing.T) {
	request, _ := http.NewRequest("GET", "https://testserver/private", nil)
	response := &Response{HTTP: &http.Response{StatusCode: 403, Header: http.Header{}, Request: request}, Body: []byte(`{"id":9007199254740993}`)}
	cases := []struct {
		name   string
		assert func(*assertionSpy)
	}{
		{"status", func(s *assertionSpy) { response.Status(s, 200) }},
		{"header", func(s *assertionSpy) { response.Header(s, "Location", "/") }},
		{"contains", func(s *assertionSpy) { response.Contains(s, "missing") }},
		{"json", func(s *assertionSpy) { response.JSON(s, `{"id":9007199254740992}`) }},
		{"invalid expected", func(s *assertionSpy) { response.JSON(s, `{`) }},
		{"invalid redirect", func(s *assertionSpy) { response.Redirect(s, 200, "/") }},
		{"decode type", func(s *assertionSpy) { var out int; response.DecodeJSON(s, &out) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spy := &assertionSpy{}
			func() { defer func() { recover() }(); tc.assert(spy) }()
			if len(spy.errors) == 0 {
				t.Fatal("incorrect response passed assertion")
			}
		})
	}
}

func (s *assertionSpy) Skipf(format string, args ...any) {
	s.errors = append(s.errors, "skip: "+fmt.Sprintf(format, args...))
	panic("assertion skip")
}

func TestIntegrationPrerequisites(t *testing.T) {
	t.Setenv("CICADEL_TEST_PREREQUISITE", "")
	for _, required := range []string{"", "1"} {
		t.Setenv("CICADEL_TEST_REQUIRE_INTEGRATION", required)
		spy := &assertionSpy{}
		func() { defer func() { recover() }(); RequireEnv(spy, "CICADEL_TEST_PREREQUISITE") }()
		if len(spy.errors) != 1 {
			t.Fatalf("missing prerequisite was accepted: %v", spy.errors)
		}
		skipped := strings.HasPrefix(spy.errors[0], "skip:")
		if skipped != (required == "") {
			t.Fatalf("wrong prerequisite outcome: %v", spy.errors)
		}
	}
	t.Setenv("CICADEL_TEST_PREREQUISITE", "configured")
	if value := RequireEnv(t, "CICADEL_TEST_PREREQUISITE"); value != "configured" {
		t.Fatal(value)
	}
}
