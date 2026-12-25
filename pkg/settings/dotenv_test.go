package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDotenv(t *testing.T) {
	data := "\xef\xbb\xbf# comment\r\n" +
		"\n" +
		"PLAIN=value\r\n" +
		"  SPACED = padded value   # trailing comment\n" +
		"export EXPORTED=yes\n" +
		"export\tTABBED=tab\n" +
		"EMPTY=\n" +
		"EMPTY_QUOTED=\"\"\n" +
		"HASH=a#b\n" +
		"SINGLE='literal $HOME \\n \"x\" # not comment' # comment\n" +
		"DOUBLE=\"line\\nnext\\ttab \\\"q\\\" \\\\ \\$HOME $(id) 'single'\"\n" +
		"COMMAND=$(rm -rf /) `id` ${HOME}\n" +
		"URL=postgres://u:p@localhost/db?sslmode=disable&x=1\n" +
		"export=keyword\n" +
		"DUP=first\n" +
		"DUP=second\n" +
		"_UNDER9=ok"
	got, err := ParseDotenv([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PLAIN":        "value",
		"SPACED":       "padded value",
		"EXPORTED":     "yes",
		"TABBED":       "tab",
		"EMPTY":        "",
		"EMPTY_QUOTED": "",
		"HASH":         "a#b",
		"SINGLE":       `literal $HOME \n "x" # not comment`,
		"DOUBLE":       "line\nnext\ttab \"q\" \\ $HOME $(id) 'single'",
		"COMMAND":      "$(rm -rf /) `id` ${HOME}",
		"URL":          "postgres://u:p@localhost/db?sslmode=disable&x=1",
		"export":       "keyword",
		"DUP":          "second",
		"_UNDER9":      "ok",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d keys, want %d: %q", len(got), len(want), got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestParseDotenvRejects(t *testing.T) {
	for _, line := range []string{
		"NOVALUE",
		"export ONLY",
		"9START=x",
		"BAD-NAME=x",
		"=x",
		"KEY='open",
		"KEY=\"open",
		"KEY=\"ends with backslash\\\"",
		"KEY=\"bad \\x escape\"",
		"KEY='a' trailing",
		"KEY=\"a\"trailing",
		"KEY=nul\x00byte",
		"KEY=\"multi\nline\"",
	} {
		_, err := ParseDotenv([]byte("OK=1\n" + line + "\n"))
		if err == nil {
			t.Errorf("%q parsed, want an error", line)
			continue
		}
		if !strings.HasPrefix(err.Error(), "line 2: ") {
			t.Errorf("%q error %q does not name line 2", line, err)
		}
	}
}

func TestParseDotenvErrorsHideValues(t *testing.T) {
	_, err := ParseDotenv([]byte("SECRET='hunter2-secret-value"))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("error %v must not echo the value", err)
	}
}

func TestLoadDotenvRealEnvironmentWins(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("CICADEL_DOTENV_SET=from-file\nCICADEL_DOTENV_EMPTY=from-file\nCICADEL_DOTENV_NEW=from-file\nCICADEL_DEBUG=true\nCICADEL_SECURE_COOKIES=false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CICADEL_DOTENV_SET", "from-env")
	t.Setenv("CICADEL_DOTENV_EMPTY", "")
	for _, key := range []string{"CICADEL_DOTENV_NEW", "CICADEL_DEBUG", "CICADEL_SECURE_COOKIES"} {
		t.Setenv(key, "") // restores the original state after the test
		os.Unsetenv(key)
	}
	if err := LoadDotenv(path); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"CICADEL_DOTENV_SET": "from-env", "CICADEL_DOTENV_EMPTY": "", "CICADEL_DOTENV_NEW": "from-file"} {
		if got, ok := os.LookupEnv(key); !ok || got != want {
			t.Errorf("%s = %q (set %v), want %q", key, got, ok, want)
		}
	}
	// The loaded values reach typed settings through the normal Load path.
	s, err := Load(Defaults())
	if err != nil || !s.Debug || s.SecureCookies {
		t.Fatalf("Load after LoadDotenv: debug=%v secure=%v err=%v", s.Debug, s.SecureCookies, err)
	}
}

func TestLoadDotenvMissingAndInvalid(t *testing.T) {
	dir := t.TempDir()
	if err := LoadDotenv(filepath.Join(dir, ".env")); err != nil {
		t.Fatalf("missing file: %v", err)
	}
	path := filepath.Join(dir, "bad.env")
	if err := os.WriteFile(path, []byte("CICADEL_DOTENV_PARTIAL=x\nBROKEN 'secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CICADEL_DOTENV_PARTIAL", "")
	os.Unsetenv("CICADEL_DOTENV_PARTIAL")
	err := LoadDotenv(path)
	if err == nil || !strings.Contains(err.Error(), "line 2") || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("invalid file error = %v", err)
	}
	if _, ok := os.LookupEnv("CICADEL_DOTENV_PARTIAL"); ok {
		t.Fatal("an invalid file must not set any variable")
	}
	big := filepath.Join(dir, "big.env")
	if err := os.WriteFile(big, []byte(strings.Repeat("#", maxDotenvBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadDotenv(big); err == nil {
		t.Fatal("oversized file loaded")
	}
}

func FuzzDotenv(f *testing.F) {
	for _, seed := range []string{"A=1", "export B='x'", "C=\"a\\nb\"", "D=v # c", "E=\"\\", "F='", "\xef\xbb\xbfG=1\r\n", "=", "export", "H=$(id)"} {
		f.Add(seed, "value")
	}
	f.Fuzz(func(t *testing.T, data, value string) {
		got, err := ParseDotenv([]byte(data))
		if err == nil {
			for k, v := range got {
				if k == "" || strings.ContainsAny(k, "=\x00 \t\r\n") || strings.IndexByte(v, 0) >= 0 {
					t.Fatalf("invalid pair %q=%q from %q", k, v, data)
				}
			}
		}
		// Any NUL-free value survives double quoting with escapes.
		if strings.IndexByte(value, 0) >= 0 {
			return
		}
		quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(value)
		round, err := ParseDotenv([]byte("export KEY=\"" + quoted + "\" # comment\n"))
		if err != nil || round["KEY"] != value {
			t.Fatalf("round trip %q: got %q, %v", value, round["KEY"], err)
		}
	})
}
