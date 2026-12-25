package database_test

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
)

func TestParseTargetAndRedaction(t *testing.T) {
	const secret = "sUpErSeCrEt_PaSs_98765"

	info, err := database.ParseTarget("postgres://alice:" + secret + "@db.internal:5433/appdb?sslmode=verify-full&application_name=cicadel")
	if err != nil {
		t.Fatalf("ParseTarget URL: %v", err)
	}
	if info.Host != "db.internal" || info.Port != 5433 || info.User != "alice" || info.Database != "appdb" || info.SSLMode != "verify-full" || !info.HasPassword {
		t.Fatalf("unexpected target: %+v", info)
	}
	if strings.Contains(info.String(), secret) {
		t.Fatalf("TargetInfo.String leaked password: %s", info.String())
	}

	dsnInfo, err := database.ParseTarget("host=pg.local port=5434 user=bob password='" + secret + "' dbname=legacy sslmode=require")
	if err != nil {
		t.Fatalf("ParseTarget keyword DSN: %v", err)
	}
	if dsnInfo.Host != "pg.local" || dsnInfo.Port != 5434 || dsnInfo.User != "bob" || dsnInfo.Database != "legacy" || dsnInfo.SSLMode != "require" || !dsnInfo.HasPassword {
		t.Fatalf("unexpected keyword target: %+v", dsnInfo)
	}
	if strings.Contains(dsnInfo.String(), secret) {
		t.Fatalf("TargetInfo.String leaked keyword password: %s", dsnInfo.String())
	}

	for _, bad := range []struct {
		name string
		dsn  string
		want error
	}{
		{"empty", "", database.ErrInvalidDatabaseURL},
		{"mysql", "mysql://root:" + secret + "@localhost/db", database.ErrUnsupportedProvider},
		{"sqlite", "sqlite:///tmp/test.db", database.ErrUnsupportedProvider},
		{"file", "file:test.db?mode=memory", database.ErrUnsupportedProvider},
		{"malformed", "postgres://alice:" + secret + "@[::1:badport/db", database.ErrInvalidDatabaseURL},
		{"nul", "postgres://alice:" + secret + "@localhost/db\x00", database.ErrInvalidDatabaseURL},
	} {
		t.Run(bad.name, func(t *testing.T) {
			_, err := database.ParseTarget(bad.dsn)
			if !errors.Is(err, bad.want) {
				t.Fatalf("got %v, want %v", err, bad.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret: %v", err)
			}
		})
	}
}

func TestBuildShellSecretIsolationAndAvailability(t *testing.T) {
	const secret = "NoLeakPassword!42"
	dsn := "postgres://cicadel:" + secret + "@127.0.0.1:5432/demo?sslmode=disable&connect_timeout=5"

	spec, err := database.BuildShell(dsn, database.ShellOptions{
		Command:  "SELECT 1",
		ReadOnly: true,
		Env:      []string{"PATH=/usr/bin", "PGHOST=evil.example", "PGPASSWORD=stale", "KEEP_ME=1"},
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
	})
	if err != nil {
		t.Fatalf("BuildShell: %v", err)
	}
	if spec.Binary != "/usr/bin/psql" {
		t.Fatalf("unexpected binary %q", spec.Binary)
	}
	for _, arg := range spec.Args {
		if strings.Contains(arg, secret) || strings.Contains(arg, "postgres://") {
			t.Fatalf("psql arg leaked credentials: %q", arg)
		}
	}
	summary := spec.Summary()
	if strings.Contains(summary, secret) || strings.Contains(summary, "postgres://") {
		t.Fatalf("summary leaked credentials: %s", summary)
	}
	if !strings.Contains(summary, "host=127.0.0.1") || !strings.Contains(summary, "database=demo") {
		t.Fatalf("summary missing redacted target: %s", summary)
	}
	keys := spec.EnvKeys()
	for _, want := range []string{"PGCONNECT_TIMEOUT", "PGDATABASE", "PGHOST", "PGOPTIONS", "PGPASSWORD", "PGPORT", "PGSSLMODE", "PGUSER"} {
		found := false
		for _, k := range keys {
			if k == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing %s in EnvKeys %v", want, keys)
		}
	}

	// Missing psql reports ErrShellUnavailable cleanly without leaking secrets.
	_, err = database.BuildShell(dsn, database.ShellOptions{
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
	})
	if !errors.Is(err, database.ErrShellUnavailable) {
		t.Fatalf("expected ErrShellUnavailable, got %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("missing binary error leaked secret: %v", err)
	}

	// Command with NUL byte rejected.
	if _, err := database.BuildShell(dsn, database.ShellOptions{
		Command:  "SELECT \x00 1",
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
	}); err == nil {
		t.Fatal("accepted NUL byte in shell command")
	}
}

func TestBuildShellTLSForwardingAndDefaults(t *testing.T) {
	const secret = "ShellTLSSecret_9911"
	lookPath := func(file string) (string, error) { return "/usr/bin/" + file, nil }

	hasKey := func(keys []string, want string) bool {
		for _, k := range keys {
			if k == want {
				return true
			}
		}
		return false
	}

	// TLS enabled without explicit sslminprotocolversion defaults PGSSLMINPROTOCOLVERSION.
	spec, err := database.BuildShell("postgres://cicadel:"+secret+"@db.internal:5432/demo?sslmode=verify-full", database.ShellOptions{
		Env:      []string{"PATH=/usr/bin"},
		LookPath: lookPath,
	})
	if err != nil {
		t.Fatalf("BuildShell verify-full: %v", err)
	}
	if !hasKey(spec.EnvKeys(), "PGSSLMINPROTOCOLVERSION") {
		t.Fatalf("expected PGSSLMINPROTOCOLVERSION in EnvKeys %v", spec.EnvKeys())
	}

	// sslmode=disable does not set PGSSLMINPROTOCOLVERSION when unset in DSN.
	disableSpec, err := database.BuildShell("postgres://cicadel:"+secret+"@127.0.0.1:5432/demo?sslmode=disable", database.ShellOptions{
		Env:      []string{"PATH=/usr/bin"},
		LookPath: lookPath,
	})
	if err != nil {
		t.Fatalf("BuildShell disable: %v", err)
	}
	if hasKey(disableSpec.EnvKeys(), "PGSSLMINPROTOCOLVERSION") {
		t.Fatalf("did not expect PGSSLMINPROTOCOLVERSION for sslmode=disable in EnvKeys %v", disableSpec.EnvKeys())
	}

	// Forwarding sslminprotocolversion, sslmaxprotocolversion, sslnegotiation, and channel_binding.
	fullDSN := "postgres://cicadel:" + secret + "@db.internal:5432/demo?sslmode=verify-full&sslminprotocolversion=TLSv1.3&sslmaxprotocolversion=TLSv1.3&sslnegotiation=direct&channel_binding=require"
	fullSpec, err := database.BuildShell(fullDSN, database.ShellOptions{
		Env:      []string{"PATH=/usr/bin"},
		LookPath: lookPath,
	})
	if err != nil {
		t.Fatalf("BuildShell full TLS options: %v", err)
	}
	for _, want := range []string{"PGSSLMINPROTOCOLVERSION", "PGSSLMAXPROTOCOLVERSION", "PGSSLNEGOTIATION", "PGCHANNELBINDING"} {
		if !hasKey(fullSpec.EnvKeys(), want) {
			t.Fatalf("missing %s in EnvKeys %v", want, fullSpec.EnvKeys())
		}
	}

	// Invalid sslminprotocolversion is rejected without leaking credentials.
	_, err = database.BuildShell("postgres://cicadel:"+secret+"@db.internal:5432/demo?sslmode=verify-full&sslminprotocolversion=TLSv1.1", database.ShellOptions{
		Env:      []string{"PATH=/usr/bin"},
		LookPath: lookPath,
	})
	if !errors.Is(err, database.ErrInvalidDatabaseURL) {
		t.Fatalf("expected ErrInvalidDatabaseURL for TLSv1.1, got %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestRunShellPostgres(t *testing.T) {
	fixture := postgres.New(t)
	if _, err := exec.LookPath("psql"); err != nil {
		t.Skip("psql binary not installed on PATH")
	}

	// Non-interactive command execution against the real isolated PostgreSQL DB.
	var stdout, stderr bytes.Buffer
	err := database.RunShell(t.Context(), fixture.URL, database.ShellOptions{
		Command: "SELECT current_database(), 21 + 21 AS answer;",
	}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("RunShell command failed: %v\nstderr=%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), fixture.Name) || !strings.Contains(stdout.String(), "42") {
		t.Fatalf("unexpected psql output: %q", stdout.String())
	}

	// Interactive stdin piping works cleanly.
	stdout.Reset()
	stderr.Reset()
	err = database.RunShell(t.Context(), fixture.URL, database.ShellOptions{}, strings.NewReader("SELECT 'hello_dbshell';\n"), &stdout, &stderr)
	if err != nil {
		t.Fatalf("RunShell stdin failed: %v\nstderr=%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "hello_dbshell") {
		t.Fatalf("unexpected interactive output: %q", stdout.String())
	}

	// ReadOnly mode prevents DDL/writes.
	stdout.Reset()
	stderr.Reset()
	err = database.RunShell(t.Context(), fixture.URL, database.ShellOptions{
		Command:  "CREATE TABLE should_not_exist (id int);",
		ReadOnly: true,
	}, strings.NewReader(""), &stdout, &stderr)
	if err == nil {
		t.Fatal("expected read-only shell to reject CREATE TABLE")
	}
	if !strings.Contains(strings.ToLower(stderr.String()), "read-only") {
		t.Fatalf("expected read-only error on stderr, got: %s", stderr.String())
	}

	// Context cancellation stops execution cleanly.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := database.RunShell(ctx, fixture.URL, database.ShellOptions{Command: "SELECT 1;"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func FuzzParseTarget(f *testing.F) {
	f.Add("localhost", "user", "app", "sslmode=disable")
	f.Add("db.local", "alice", "legacy", "sslmode=require&connect_timeout=5")
	f.Add("[::1:bad", "u", "d", "")
	f.Add("bad\x00host", "u", "d", "")

	const secret = "CicadelFuzzSecretPass_98765"
	f.Fuzz(func(t *testing.T, host, user, dbname, query string) {
		if strings.Contains(host, secret) || strings.Contains(user, secret) || strings.Contains(dbname, secret) || strings.Contains(query, secret) {
			return
		}
		for _, r := range host + user + dbname {
			if r <= 0x20 || r == 0x7f || r == '\'' || r == '\\' || r == '@' || r == ':' || r == '/' || r == '?' || r == '#' {
				return
			}
		}
		candidates := []string{
			"postgres://" + user + ":" + secret + "@" + host + ":5432/" + dbname + "?" + query,
		}
		if host != "" && user != "" && dbname != "" {
			candidates = append(candidates, "host="+host+" user="+user+" password='"+secret+"' dbname="+dbname)
		}
		for _, raw := range candidates {
			info, err := database.ParseTarget(raw)
			if err != nil {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked secret: %v", err)
				}
				continue
			}
			if strings.Contains(info.String(), secret) {
				t.Fatalf("summary leaked secret: %s", info.String())
			}
		}
	})
}
