package settings

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type greeterSettings struct {
	Greeting string        `setting:"GREETING"`
	Timeout  time.Duration `setting:"TIMEOUT"`
	Retries  int           `setting:"RETRIES"`
	Port     uint16        `setting:"PORT"`
	Ratio    float64       `setting:"RATIO,env=GREETER_RATIO"`
	Enabled  bool          `setting:"ENABLED"`
	Hosts    []string      `setting:"HOSTS"`
	APIKey   string        `setting:"API_KEY,secret,env=GREETER_API_KEY"`
	Handle   *strings.Builder
	Callback func()
}

func (s greeterSettings) Validate() error {
	if strings.TrimSpace(s.Greeting) == "" {
		return errors.New("Greeting must not be blank")
	}
	if s.Retries < 0 {
		return errors.New("Retries must not be negative")
	}
	return nil
}

func env(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) { v, ok := values[key]; return v, ok }
}

func greeterDefaults() greeterSettings {
	return greeterSettings{Greeting: "Hello", Timeout: time.Second, Retries: 1, Hosts: []string{"a"}, APIKey: "default-secret", Handle: &strings.Builder{}}
}

func TestLoadPackageDefaultsAndOverrides(t *testing.T) {
	defaults := greeterDefaults()
	got, err := LoadPackage("greeter", defaults, nil)
	if err != nil || got.Greeting != "Hello" || got.Handle != defaults.Handle {
		t.Fatalf("defaults: %+v %v", got, err)
	}
	got, err = LoadPackage("greeter", defaults, env(map[string]string{
		"CICADEL_GREETER_GREETING": "Hi", "CICADEL_GREETER_TIMEOUT": "3s", "CICADEL_GREETER_RETRIES": "4",
		"CICADEL_GREETER_PORT": "8080", "CICADEL_GREETER_RATIO": "0.5", "CICADEL_GREETER_ENABLED": "true",
		"CICADEL_GREETER_HOSTS": " x, ,y ", "CICADEL_GREETER_API_KEY": "s3cret", "GREETING": "ignored",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := greeterSettings{Greeting: "Hi", Timeout: 3 * time.Second, Retries: 4, Port: 8080, Ratio: 0.5, Enabled: true, Hosts: []string{"x", "y"}, APIKey: "s3cret", Handle: defaults.Handle}
	if got.Greeting != want.Greeting || got.Timeout != want.Timeout || got.Retries != want.Retries || got.Port != want.Port || got.Ratio != want.Ratio || !got.Enabled || strings.Join(got.Hosts, "|") != "x|y" || got.APIKey != want.APIKey || got.Handle != want.Handle {
		t.Fatalf("overrides: %+v", got)
	}
	if defaults.Hosts[0] != "a" || len(defaults.Hosts) != 1 {
		t.Fatal("overrides mutated project defaults")
	}
}

func TestLoadPackageListDoesNotAliasDefaults(t *testing.T) {
	defaults := greeterDefaults()
	got, err := LoadPackage("greeter", defaults, nil)
	if err != nil {
		t.Fatal(err)
	}
	got.Hosts[0] = "changed"
	if defaults.Hosts[0] != "a" {
		t.Fatal("resolved list aliases project defaults")
	}
}

func TestLoadPackageErrorsNameKeyNotValue(t *testing.T) {
	const secret = "not-a-duration-SECRET"
	_, err := LoadPackage("greeter", greeterDefaults(), env(map[string]string{
		"CICADEL_GREETER_TIMEOUT": secret, "CICADEL_GREETER_RETRIES": "99999999999999999999", "CICADEL_GREETER_PORT": "-1",
		"CICADEL_GREETER_RATIO": "half", "CICADEL_GREETER_ENABLED": "yes please",
	}))
	if err == nil {
		t.Fatal("invalid values accepted")
	}
	for _, want := range []string{"CICADEL_GREETER_TIMEOUT must be a duration", "CICADEL_GREETER_RETRIES must be an integer", "CICADEL_GREETER_PORT must be a non-negative", "CICADEL_GREETER_RATIO must be a number", "CICADEL_GREETER_ENABLED must be a boolean"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	for _, leaked := range []string{secret, "99999", "half", "yes please"} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("error leaked value %q: %v", leaked, err)
		}
	}
	_, err = LoadPackage("greeter", greeterDefaults(), env(map[string]string{"CICADEL_GREETER_GREETING": "  "}))
	if err == nil || err.Error() != "app greeter settings: Greeting must not be blank" {
		t.Fatalf("validation: %v", err)
	}
}

type pointerValidated struct {
	Name string `setting:"NAME"`
}

func (p *pointerValidated) Validate() error {
	if p.Name == "" {
		return errors.New("Name is required")
	}
	return nil
}

func TestLoadPackagePointerValidate(t *testing.T) {
	if _, err := LoadPackage("demo", pointerValidated{}, nil); err == nil {
		t.Fatal("pointer-receiver Validate not called")
	}
}

func TestPackageDeclarationErrors(t *testing.T) {
	type unsupported struct {
		Bad map[string]string `setting:"BAD"`
	}
	type badTag struct {
		Bad string `setting:"bad-name"`
	}
	type badOption struct {
		Bad string `setting:"BAD,public"`
	}
	type dup struct {
		A string `setting:"SAME"`
		B string `setting:"SAME"`
	}
	type unexported struct {
		hidden string `setting:"HIDDEN"`
	}
	cases := map[string]func() error{
		"unsupported": func() error { _, e := LoadPackage("demo", unsupported{}, nil); return e },
		"tag":         func() error { _, e := LoadPackage("demo", badTag{}, nil); return e },
		"option":      func() error { _, e := LoadPackage("demo", badOption{}, nil); return e },
		"duplicate":   func() error { _, e := LoadPackage("demo", dup{}, nil); return e },
		"unexported":  func() error { _, e := LoadPackage("demo", unexported{hidden: "x"}, nil); return e },
		"non-struct":  func() error { _, e := LoadPackage("demo", "text", nil); return e },
		"app name":    func() error { _, e := LoadPackage("Demo", greeterDefaults(), nil); return e },
		"env name": func() error {
			_, e := LoadPackage("demo", struct {
				A string `setting:"A,env=api_key"`
			}{}, nil)
			return e
		},
		"env empty": func() error {
			_, e := LoadPackage("demo", struct {
				A string `setting:"A,env="`
			}{}, nil)
			return e
		},
		"env twice": func() error {
			_, e := LoadPackage("demo", struct {
				A string `setting:"A,env=X,env=Y"`
			}{}, nil)
			return e
		},
		"secret twice": func() error {
			_, e := LoadPackage("demo", struct {
				A string `setting:"A,secret,secret"`
			}{}, nil)
			return e
		},
		"empty option": func() error {
			_, e := LoadPackage("demo", struct {
				A string `setting:"A,"`
			}{}, nil)
			return e
		},
		"env cicadel": func() error {
			_, e := LoadPackage("demo", struct {
				A string `setting:"A,env=CICADEL_DEMO_B"`
			}{}, nil)
			return e
		},
		"env core": func() error {
			_, e := LoadPackage("demo", struct {
				A string `setting:"A,env=DATABASE_URL"`
			}{}, nil)
			return e
		},
		"env duplicate": func() error {
			_, e := LoadPackage("demo", struct {
				A string `setting:"A,env=SHARED"`
				B string `setting:"B,env=SHARED"`
			}{}, nil)
			return e
		},
	}
	for name, run := range cases {
		if run() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPackageResolvesOnceAndRedacts(t *testing.T) {
	p := NewPackage(greeterDefaults())
	if p.Value().Greeting != "Hello" {
		t.Fatal("Value before resolution must return defaults")
	}
	fields, err := p.PackageFields("greeter")
	if err != nil || len(fields) != 8 {
		t.Fatalf("fields: %v %v", fields, err)
	}
	lookup := env(map[string]string{"CICADEL_GREETER_GREETING": "Hi", "CICADEL_GREETER_API_KEY": "s3cret"})
	if _, err := p.Resolve("greeter", lookup); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Resolve("greeter", env(map[string]string{"CICADEL_GREETER_GREETING": "Again"})); err != nil || p.Value().Greeting != "Hi" {
		t.Fatalf("second resolution changed the value: %v %q", err, p.Value().Greeting)
	}
	if _, err := p.Resolve("other", lookup); err == nil {
		t.Fatal("resolving under another app name succeeded")
	}
	fields, _ = p.PackageFields("greeter")
	byKey := map[string]Field{}
	for _, f := range fields {
		byKey[f.Key] = f
		if strings.Contains(f.Value, "s3cret") || strings.Contains(f.Value, "default-secret") {
			t.Fatalf("secret leaked in %+v", f)
		}
	}
	if f := byKey["CICADEL_GREETER_API_KEY"]; !f.Secret || f.Value != Redacted || f.Source != "environment" {
		t.Fatalf("secret field: %+v", f)
	}
	if f := byKey["CICADEL_GREETER_GREETING"]; f.Value != "Hi" || f.Source != "environment" || f.Name != "Greeting" || f.Type != "string" {
		t.Fatalf("greeting field: %+v", f)
	}
	if f := byKey["CICADEL_GREETER_TIMEOUT"]; f.Value != "1s" || f.Source != "default" || f.Type != "duration" {
		t.Fatalf("timeout field: %+v", f)
	}
	if f := byKey["CICADEL_GREETER_HOSTS"]; f.Value != "a" || f.Type != "list" {
		t.Fatalf("hosts field: %+v", f)
	}
}

func TestPackageConventionalEnvironment(t *testing.T) {
	// Options combine in any order.
	type keyed struct {
		Key  string  `setting:"API_KEY,env=OPENROUTER_API_KEY,secret"`
		Rate float64 `setting:"RATE,env=OPENROUTER_RATE"`
	}
	fields, err := NewPackage(keyed{}).PackageFields("router")
	if err != nil || len(fields) != 2 || !fields[0].Secret || fields[0].Env != "OPENROUTER_API_KEY" || fields[0].Source != "default" {
		t.Fatalf("declared fields: %+v %v", fields, err)
	}

	// The CICADEL_ key wins over the conventional name, which wins over the default.
	cases := []struct {
		env          map[string]string
		value        string
		apiKeySource string
		greeting     string
	}{
		{map[string]string{"CICADEL_GREETER_API_KEY": "namespaced", "GREETER_API_KEY": "conventional"}, "namespaced", "environment", "Hello"},
		{map[string]string{"GREETER_API_KEY": "conventional", "GREETING": "ignored"}, "conventional", "conventional", "Hello"},
		{map[string]string{"CICADEL_GREETER_API_KEY": "", "GREETER_API_KEY": "conventional"}, "", "environment", "Hello"},
		{nil, "default-secret", "default", "Hello"},
	}
	for _, c := range cases {
		p := NewPackage(greeterDefaults())
		got, err := p.Resolve("greeter", env(c.env))
		if err != nil || got.APIKey != c.value || got.Greeting != c.greeting {
			t.Fatalf("%v: resolved %q %v", c.env, got.APIKey, err)
		}
		fields, _ := p.PackageFields("greeter")
		for _, f := range fields {
			if f.Key == "CICADEL_GREETER_API_KEY" && (f.Source != c.apiKeySource || f.Value != Redacted || f.Env != "GREETER_API_KEY") {
				t.Fatalf("%v: api key field %+v", c.env, f)
			}
			if f.Key == "CICADEL_GREETER_GREETING" && (f.Source != "default" || f.Env != "") {
				t.Fatalf("%v: greeting field %+v", c.env, f)
			}
		}
	}

	// A bad conventional value names the variable actually read, never the value.
	_, err = LoadPackage("greeter", greeterDefaults(), env(map[string]string{"GREETER_RATIO": "half-SECRET"}))
	if err == nil || err.Error() != "GREETER_RATIO must be a number" {
		t.Fatalf("conventional parse error: %v", err)
	}
}

func TestPackageInvalidKeepsError(t *testing.T) {
	p := NewPackage(greeterDefaults())
	err := p.ResolvePackage("greeter", env(map[string]string{"CICADEL_GREETER_RETRIES": "-2"}))
	if err == nil || p.PackageErr() != err || !strings.Contains(err.Error(), "Retries must not be negative") {
		t.Fatalf("validation error: %v / %v", err, p.PackageErr())
	}
	if v, again := p.Resolve("greeter", nil); again != err || v.Retries != -2 || p.Value().Retries != -2 {
		t.Fatal("failed resolution did not retain its value and error")
	}
}

func TestPackageConcurrentReads(t *testing.T) {
	p := NewPackage(greeterDefaults())
	lookup := env(map[string]string{
		"CICADEL_GREETER_GREETING": "Hi",
		"CICADEL_GREETER_RETRIES":  "4",
		"CICADEL_GREETER_HOSTS":    "b,c",
	})
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			<-start
			for range 1000 {
				v := p.Value()
				if v.Greeting == "Hello" && v.Retries == 1 && len(v.Hosts) == 1 && v.Hosts[0] == "a" {
					continue
				}
				if v.Greeting != "Hi" || v.Retries != 4 || len(v.Hosts) != 2 || v.Hosts[1] != "c" {
					t.Error("partial settings published")
					return
				}
			}
			if _, err := p.PackageFields("greeter"); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			<-start
			if err := p.ResolvePackage("greeter", lookup); err != nil || p.Value().Greeting != "Hi" {
				t.Errorf("missing resolved settings: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestSettingsEnvRecordsLookup(t *testing.T) {
	if _, ok := Defaults().Env()("ANY"); ok {
		t.Fatal("unloaded settings must report keys as unset")
	}
	s, err := LoadWith(func() Settings { d := Defaults(); d.Debug = true; return d }(), env(map[string]string{"CICADEL_DEMO_NAME": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Env()("CICADEL_DEMO_NAME"); !ok || v != "x" {
		t.Fatal("loaded settings must expose their lookup")
	}
}

func TestPackagePrefixAndCoreKeys(t *testing.T) {
	if PackagePrefix("my_app") != "CICADEL_MY_APP_" {
		t.Fatal(PackagePrefix("my_app"))
	}
	keys := CoreKeys()
	for _, k := range []string{"CICADEL_SECRET_KEY", "DATABASE_URL", "CICADEL_DEBUG", "CICADEL_CONN_MAX_IDLE_TIME", "CICADEL_SKIP_DEFAULT_TRANSACTION"} {
		found := false
		for _, have := range keys {
			found = found || have == k
		}
		if !found {
			t.Errorf("core keys missing %s", k)
		}
	}
}

// FuzzPackageSettings checks that arbitrary environment values never panic,
// never leak into errors and resolve deterministically.
func FuzzPackageSettings(f *testing.F) {
	for _, seed := range []string{"", "1s", "-5", "18446744073709551616", "true", "a,b,,c", "NaN", "\x00\n", "0x10"} {
		f.Add(seed, seed)
	}
	f.Fuzz(func(t *testing.T, value, secret string) {
		lookup := env(map[string]string{
			"CICADEL_GREETER_GREETING": value, "CICADEL_GREETER_TIMEOUT": value, "CICADEL_GREETER_RETRIES": value,
			"CICADEL_GREETER_PORT": value, "CICADEL_GREETER_RATIO": value, "CICADEL_GREETER_ENABLED": value,
			"CICADEL_GREETER_HOSTS": value, "CICADEL_GREETER_API_KEY": secret,
		})
		// Conventional names alone must behave the same way.
		conventional := env(map[string]string{"GREETER_RATIO": value, "GREETER_API_KEY": secret})
		if _, err := LoadPackage("greeter", greeterDefaults(), conventional); err != nil && err.Error() != "GREETER_RATIO must be a number" {
			t.Fatalf("unexpected conventional error %q", err)
		}
		cp := NewPackage(greeterDefaults())
		_ = cp.ResolvePackage("greeter", conventional)
		cfields, _ := cp.PackageFields("greeter")
		for _, field := range cfields {
			if field.Secret && (field.Value != Redacted || (cp.PackageErr() == nil && field.Source != "conventional")) {
				t.Fatal("conventional secret not redacted or misreported")
			}
		}
		first, err := LoadPackage("greeter", greeterDefaults(), lookup)
		second, err2 := LoadPackage("greeter", greeterDefaults(), lookup)
		if (err == nil) != (err2 == nil) || (err != nil && err.Error() != err2.Error()) {
			t.Fatal("nondeterministic errors")
		}
		if err == nil && (first.Greeting != second.Greeting || first.Timeout != second.Timeout || strings.Join(first.Hosts, ",") != strings.Join(second.Hosts, ",")) {
			t.Fatal("nondeterministic values")
		}
		// Errors are built only from keys and fixed reasons, so every line must
		// be one of those sentences and no input can appear in them.
		if err != nil {
			for _, line := range strings.Split(err.Error(), "\n") {
				if !allowedErrorLine(line) {
					t.Fatalf("unexpected error line %q", line)
				}
			}
		}
		p := NewPackage(greeterDefaults())
		_ = p.ResolvePackage("greeter", lookup)
		fields, ferr := p.PackageFields("greeter")
		if ferr != nil {
			t.Fatal(ferr)
		}
		for _, field := range fields {
			if field.Secret && field.Value != Redacted {
				t.Fatal("secret not redacted")
			}
		}
	})
}

func allowedErrorLine(line string) bool {
	switch line {
	case "app greeter settings: Greeting must not be blank", "app greeter settings: Retries must not be negative":
		return true
	}
	key, reason, ok := strings.Cut(line, " must be ")
	if !ok || !strings.HasPrefix(key, "CICADEL_GREETER_") {
		return false
	}
	switch reason {
	case "a duration", "a boolean", "an integer in range", "a non-negative integer in range", "a number":
		return true
	}
	return false
}

func BenchmarkPackageValueParallel(b *testing.B) {
	p := NewPackage(greeterDefaults())
	if err := p.ResolvePackage("greeter", env(map[string]string{"CICADEL_GREETER_RETRIES": "4"})); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if p.Value().Retries != 4 {
				b.Error("missing override")
				return
			}
		}
	})
}
