package database

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5"
)

func clearPGEnv(t *testing.T) {
	t.Helper()
	for k := range strippedPGEnv {
		t.Setenv(k, "")
	}
}

func assertTLS12Suites(t *testing.T, suites []uint16) {
	t.Helper()
	want := []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
		tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
	}
	if !slices.Equal(suites, want) {
		t.Fatalf("unexpected TLS 1.2 CipherSuites: got %v, want %v", suites, want)
	}
	for _, id := range suites {
		name := tls.CipherSuiteName(id)
		if strings.Contains(name, "AES_128") {
			t.Fatalf("AES-128 suite must not be allowed: %s", name)
		}
	}
}

func TestParseConfigTLSHardening(t *testing.T) {
	clearPGEnv(t)

	for _, mode := range []string{"verify-full", "verify-ca", "require", "prefer", ""} {
		name := mode
		if name == "" {
			name = "default_prefer"
		}
		t.Run("default_tls13_"+name, func(t *testing.T) {
			dsn := "postgres://alice:secret@db.internal:5432/appdb"
			if mode != "" {
				dsn += "?sslmode=" + mode
			}
			cfg, err := ParseConfig(dsn)
			if err != nil {
				t.Fatalf("ParseConfig(%q): %v", mode, err)
			}
			if cfg.TLSConfig == nil {
				t.Fatalf("expected non-nil TLSConfig for sslmode=%q", mode)
			}
			if cfg.TLSConfig.MinVersion != tls.VersionTLS13 {
				t.Fatalf("MinVersion = %#x, want TLS 1.3 (%#x)", cfg.TLSConfig.MinVersion, tls.VersionTLS13)
			}
			if len(cfg.TLSConfig.CipherSuites) != 0 {
				t.Fatalf("unexpected CipherSuites on TLS 1.3 config: %v", cfg.TLSConfig.CipherSuites)
			}
			for i, fb := range cfg.Fallbacks {
				if fb.TLSConfig != nil && fb.TLSConfig.MinVersion != tls.VersionTLS13 {
					t.Fatalf("Fallback[%d].TLSConfig.MinVersion = %#x, want TLS 1.3", i, fb.TLSConfig.MinVersion)
				}
			}
		})
	}

	t.Run("sslmode_allow_hardens_fallback", func(t *testing.T) {
		cfg, err := ParseConfig("postgres://alice:secret@db.internal:5432/appdb?sslmode=allow")
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.TLSConfig != nil {
			t.Fatalf("expected nil primary TLSConfig for sslmode=allow")
		}
		if len(cfg.Fallbacks) == 0 || cfg.Fallbacks[0].TLSConfig == nil {
			t.Fatalf("expected TLSConfig on fallback for sslmode=allow")
		}
		if cfg.Fallbacks[0].TLSConfig.MinVersion != tls.VersionTLS13 {
			t.Fatalf("Fallback[0].TLSConfig.MinVersion = %#x, want TLS 1.3", cfg.Fallbacks[0].TLSConfig.MinVersion)
		}
	})

	t.Run("multi_host_hardens_primary_and_fallbacks", func(t *testing.T) {
		cfg, err := ParseConfig("postgres://alice:secret@db1.internal:5432,db2.internal:5433/appdb?sslmode=verify-full")
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.TLSConfig == nil || cfg.TLSConfig.MinVersion != tls.VersionTLS13 {
			t.Fatalf("primary TLSConfig not hardened to TLS 1.3: %+v", cfg.TLSConfig)
		}
		if len(cfg.Fallbacks) != 1 || cfg.Fallbacks[0].TLSConfig == nil {
			t.Fatalf("expected 1 TLS fallback, got %+v", cfg.Fallbacks)
		}
		if cfg.Fallbacks[0].TLSConfig.MinVersion != tls.VersionTLS13 {
			t.Fatalf("fallback TLSConfig.MinVersion = %#x, want TLS 1.3", cfg.Fallbacks[0].TLSConfig.MinVersion)
		}
	})

	t.Run("sslmode_disable_leaves_tls_nil", func(t *testing.T) {
		cfg, err := ParseConfig("postgres://alice:secret@127.0.0.1:5432/appdb?sslmode=disable")
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.TLSConfig != nil {
			t.Fatalf("expected nil TLSConfig for sslmode=disable, got %+v", cfg.TLSConfig)
		}
		for i, fb := range cfg.Fallbacks {
			if fb.TLSConfig != nil {
				t.Fatalf("expected nil Fallback[%d].TLSConfig for sslmode=disable", i)
			}
		}
	})

	t.Run("escape_hatch_tls12_url_and_keyword", func(t *testing.T) {
		dsns := []string{
			"postgres://alice:secret@db1.internal:5432,db2.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.2&application_name=cicadel",
			"host=db1.internal,db2.internal port=5432 user=alice password='secret' dbname=appdb sslmode=verify-full sslminprotocolversion=TLSv1.2 application_name=cicadel",
		}
		for _, dsn := range dsns {
			cfg, err := ParseConfig(dsn)
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}
			if cfg.TLSConfig == nil || cfg.TLSConfig.MinVersion != tls.VersionTLS12 {
				t.Fatalf("primary MinVersion = %v, want TLS 1.2", cfg.TLSConfig)
			}
			assertTLS12Suites(t, cfg.TLSConfig.CipherSuites)
			if len(cfg.Fallbacks) != 1 || cfg.Fallbacks[0].TLSConfig == nil {
				t.Fatalf("expected 1 fallback TLSConfig")
			}
			if cfg.Fallbacks[0].TLSConfig.MinVersion != tls.VersionTLS12 {
				t.Fatalf("fallback MinVersion = %#x, want TLS 1.2", cfg.Fallbacks[0].TLSConfig.MinVersion)
			}
			assertTLS12Suites(t, cfg.Fallbacks[0].TLSConfig.CipherSuites)
			for k := range cfg.RuntimeParams {
				if strings.EqualFold(k, "sslminprotocolversion") || strings.EqualFold(k, "sslmaxprotocolversion") {
					t.Fatalf("TLS protocol param %q leaked into RuntimeParams: %v", k, cfg.RuntimeParams)
				}
			}
			if cfg.RuntimeParams["application_name"] != "cicadel" {
				t.Fatalf("expected application_name preserved in RuntimeParams, got %v", cfg.RuntimeParams)
			}
		}
	})

	t.Run("explicit_tls13_and_max_stripped_from_runtime_params", func(t *testing.T) {
		cfg, err := ParseConfig("postgres://alice:secret@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.3&sslmaxprotocolversion=TLSv1.3")
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.TLSConfig == nil || cfg.TLSConfig.MinVersion != tls.VersionTLS13 || cfg.TLSConfig.MaxVersion != tls.VersionTLS13 {
			t.Fatalf("unexpected TLS bounds: min=%#x max=%#x", cfg.TLSConfig.MinVersion, cfg.TLSConfig.MaxVersion)
		}
		if _, ok := cfg.RuntimeParams["sslminprotocolversion"]; ok {
			t.Fatalf("sslminprotocolversion leaked into RuntimeParams")
		}
		if _, ok := cfg.RuntimeParams["sslmaxprotocolversion"]; ok {
			t.Fatalf("sslmaxprotocolversion leaked into RuntimeParams")
		}
	})

	t.Run("tls12_with_max_tls12", func(t *testing.T) {
		cfg, err := ParseConfig("postgres://alice:secret@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.2&sslmaxprotocolversion=TLSv1.2")
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		if cfg.TLSConfig.MinVersion != tls.VersionTLS12 || cfg.TLSConfig.MaxVersion != tls.VersionTLS12 {
			t.Fatalf("unexpected TLS bounds: min=%#x max=%#x", cfg.TLSConfig.MinVersion, cfg.TLSConfig.MaxVersion)
		}
		assertTLS12Suites(t, cfg.TLSConfig.CipherSuites)
	})

	t.Run("keyword_password_with_scheme_separator", func(t *testing.T) {
		const secret = "p@ss://word!99"
		cfg, err := ParseConfig("host=db.internal port=5432 user=alice password='" + secret + "' dbname=appdb sslmode=verify-full")
		if err != nil {
			t.Fatalf("ParseConfig rejected keyword DSN with :// in password: %v", err)
		}
		if cfg.Password != secret {
			t.Fatalf("password mismatch")
		}
		if cfg.TLSConfig == nil || cfg.TLSConfig.MinVersion != tls.VersionTLS13 {
			t.Fatalf("expected TLS 1.3 on keyword DSN")
		}
	})

	t.Run("invalid_protocol_versions_and_credential_redaction", func(t *testing.T) {
		const secret = "UltraSecretDBPass_54321"
		cases := []struct {
			name    string
			dsn     string
			wantErr error
		}{
			{"tls11_min", "postgres://alice:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.1", ErrInvalidDatabaseURL},
			{"tls1_min", "postgres://alice:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1", ErrInvalidDatabaseURL},
			{"garbage_min", "postgres://alice:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=bogus", ErrInvalidDatabaseURL},
			{"tls11_max", "postgres://alice:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslmaxprotocolversion=TLSv1.1", ErrInvalidDatabaseURL},
			{"max_below_default_min", "postgres://alice:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslmaxprotocolversion=TLSv1.2", ErrInvalidDatabaseURL},
			{"min_above_max", "postgres://alice:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.3&sslmaxprotocolversion=TLSv1.2", ErrInvalidDatabaseURL},
			{"malformed_url", "postgres://alice:" + secret + "@[::1:badport/appdb", ErrInvalidDatabaseURL},
			{"mysql_scheme", "mysql://alice:" + secret + "@db.internal/appdb", ErrUnsupportedProvider},
			{"empty", "   ", ErrInvalidDatabaseURL},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := ParseConfig(tc.dsn)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseConfig(%s): got %v, want %v", tc.name, err, tc.wantErr)
				}
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("ParseConfig(%s) leaked secret: %v", tc.name, err)
				}
				_, err = ParsePoolConfig(tc.dsn)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParsePoolConfig(%s): got %v, want %v", tc.name, err, tc.wantErr)
				}
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("ParsePoolConfig(%s) leaked secret: %v", tc.name, err)
				}
			})
		}
	})
}

func TestParsePoolConfigPreservesPoolSettings(t *testing.T) {
	clearPGEnv(t)

	cfg, err := ParsePoolConfig("postgres://alice:secret@db.internal:5432/appdb?sslmode=verify-full&pool_max_conns=7&sslminprotocolversion=TLSv1.2")
	if err != nil {
		t.Fatalf("ParsePoolConfig: %v", err)
	}
	if cfg.MaxConns != 7 {
		t.Fatalf("MaxConns = %d, want 7", cfg.MaxConns)
	}
	if cfg.ConnConfig.TLSConfig == nil || cfg.ConnConfig.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("unexpected TLSConfig: %+v", cfg.ConnConfig.TLSConfig)
	}
	assertTLS12Suites(t, cfg.ConnConfig.TLSConfig.CipherSuites)
	if _, ok := cfg.ConnConfig.RuntimeParams["sslminprotocolversion"]; ok {
		t.Fatalf("sslminprotocolversion leaked into pool RuntimeParams")
	}
}

func TestOpenAndAliasesRejectInvalidTLSConfigWithoutLeakingSecrets(t *testing.T) {
	clearPGEnv(t)

	const secret = "TopSecretOpenPass_777"
	ctx := context.Background()

	// Empty URL preserves existing error contract.
	s := settings.Defaults()
	s.DatabaseURL = ""
	if _, err := Open(ctx, s); err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") {
		t.Fatalf("empty URL error = %v", err)
	}

	// Non-postgres scheme rejected without leaking secret.
	s.DatabaseURL = "mysql://user:" + secret + "@127.0.0.1/app"
	if _, err := Open(ctx, s); !errors.Is(err, ErrUnsupportedProvider) || strings.Contains(err.Error(), secret) {
		t.Fatalf("non-postgres Open error = %v", err)
	}

	// Invalid sslminprotocolversion rejected in Open without leaking secret.
	s.DatabaseURL = "postgres://user:" + secret + "@127.0.0.1:5432/app?sslmode=verify-full&sslminprotocolversion=TLSv1.1"
	if _, err := Open(ctx, s); !errors.Is(err, ErrInvalidDatabaseURL) || strings.Contains(err.Error(), secret) {
		t.Fatalf("invalid sslminprotocolversion Open error = %v", err)
	}

	// Invalid sslminprotocolversion rejected in OpenAliases without leaking secret.
	s.Debug = true
	s.DatabaseURL = "postgres://user:" + secret + "@127.0.0.1:5432/app?sslmode=verify-full&sslminprotocolversion=TLSv1.1"
	if _, err := OpenAliases(ctx, s); !errors.Is(err, ErrInvalidDatabaseURL) || strings.Contains(err.Error(), secret) {
		t.Fatalf("invalid sslminprotocolversion OpenAliases error = %v", err)
	}
}

func TestParseConfigEnforcesTLSVersionOverWire(t *testing.T) {
	clearPGEnv(t)

	cert, caPath := generateSelfSignedLocalhostCert(t)

	startFakePGSSLServer := func(t *testing.T, srvTLS *tls.Config) (string, <-chan tls.ConnectionState, <-chan error) {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })

		stateCh := make(chan tls.ConnectionState, 1)
		errCh := make(chan error, 1)
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				errCh <- err
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			var sslReq [8]byte
			if _, err := io.ReadFull(conn, sslReq[:]); err != nil {
				errCh <- err
				return
			}
			if _, err := conn.Write([]byte{'S'}); err != nil {
				errCh <- err
				return
			}
			tconn := tls.Server(conn, srvTLS)
			if err := tconn.Handshake(); err != nil {
				errCh <- err
				return
			}
			stateCh <- tconn.ConnectionState()
			// Close immediately after TLS handshake; pgx will report EOF after TLS succeeds.
		}()
		return ln.Addr().String(), stateCh, errCh
	}

	t.Run("default_rejects_tls12_only_server", func(t *testing.T) {
		addr, stateCh, errCh := startFakePGSSLServer(t, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
			MaxVersion:   tls.VersionTLS12,
		})
		dsn := "postgres://alice:secret@" + addr + "/appdb?sslmode=verify-full&sslrootcert=" + caPath
		cfg, err := ParseConfig(dsn)
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err == nil {
			_ = conn.Close(ctx)
			t.Fatal("expected TLS 1.2-only server to be rejected by default")
		}
		select {
		case st := <-stateCh:
			t.Fatalf("TLS 1.2 handshake unexpectedly succeeded: version=%#x", st.Version)
		case srvErr := <-errCh:
			if srvErr == nil {
				t.Fatal("expected server-side TLS handshake failure")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for server handshake error")
		}
	})

	t.Run("escape_hatch_accepts_tls12_with_256bit_aead", func(t *testing.T) {
		addr, stateCh, errCh := startFakePGSSLServer(t, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
			MaxVersion:   tls.VersionTLS12,
		})
		dsn := "postgres://alice:secret@" + addr + "/appdb?sslmode=verify-full&sslrootcert=" + caPath + "&sslminprotocolversion=TLSv1.2"
		cfg, err := ParseConfig(dsn)
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = pgx.ConnectConfig(ctx, cfg) // Expected EOF after TLS handshake succeeds.
		select {
		case st := <-stateCh:
			if st.Version != tls.VersionTLS12 {
				t.Fatalf("negotiated version = %#x, want TLS 1.2", st.Version)
			}
			if !slices.Contains(tls12CipherSuites, st.CipherSuite) {
				t.Fatalf("negotiated suite %s not in 256-bit AEAD allowlist", tls.CipherSuiteName(st.CipherSuite))
			}
		case srvErr := <-errCh:
			t.Fatalf("TLS 1.2 escape-hatch handshake failed: %v", srvErr)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for TLS 1.2 handshake")
		}
	})

	t.Run("default_negotiates_tls13", func(t *testing.T) {
		addr, stateCh, errCh := startFakePGSSLServer(t, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS13,
		})
		dsn := "postgres://alice:secret@" + addr + "/appdb?sslmode=verify-full&sslrootcert=" + caPath
		cfg, err := ParseConfig(dsn)
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = pgx.ConnectConfig(ctx, cfg) // Expected EOF after TLS handshake succeeds.
		select {
		case st := <-stateCh:
			if st.Version != tls.VersionTLS13 {
				t.Fatalf("negotiated version = %#x, want TLS 1.3", st.Version)
			}
		case srvErr := <-errCh:
			t.Fatalf("TLS 1.3 handshake failed: %v", srvErr)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for TLS 1.3 handshake")
		}
	})
}

func generateSelfSignedLocalhostCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return tlsCert, caPath
}

func TestBuildShellTLSOptionsEnvValues(t *testing.T) {
	clearPGEnv(t)

	envMap := func(spec ShellSpec) map[string]string {
		out := make(map[string]string, len(spec.env))
		for _, entry := range spec.env {
			k, v, ok := strings.Cut(entry, "=")
			if ok {
				out[k] = v
			}
		}
		return out
	}

	lookPath := func(file string) (string, error) { return "/usr/bin/" + file, nil }

	t.Run("defaults_pgsslminprotocolversion_when_tls_enabled", func(t *testing.T) {
		for _, dsn := range []string{
			"postgres://alice:secret@db.internal:5432/appdb?sslmode=verify-full",
			"postgres://alice:secret@db.internal:5432/appdb?sslmode=require",
			"postgres://alice:secret@db.internal:5432/appdb",
		} {
			spec, err := BuildShell(dsn, ShellOptions{
				Env: []string{
					"PATH=/usr/bin",
					"PGSSLMINPROTOCOLVERSION=TLSv1.2",
					"PGSSLMAXPROTOCOLVERSION=TLSv1.2",
					"PGSSLNEGOTIATION=postgres",
					"PGCHANNELBINDING=disable",
				},
				LookPath: lookPath,
			})
			if err != nil {
				t.Fatalf("BuildShell(%q): %v", dsn, err)
			}
			env := envMap(spec)
			if env["PGSSLMINPROTOCOLVERSION"] != "TLSv1.3" {
				t.Fatalf("PGSSLMINPROTOCOLVERSION = %q, want TLSv1.3", env["PGSSLMINPROTOCOLVERSION"])
			}
			for _, stripped := range []string{"PGSSLMAXPROTOCOLVERSION", "PGSSLNEGOTIATION", "PGCHANNELBINDING"} {
				if _, exists := env[stripped]; exists {
					t.Fatalf("stale %s was not stripped from child env", stripped)
				}
			}
		}
	})

	t.Run("forwards_all_tls_and_channel_binding_options", func(t *testing.T) {
		dsns := []string{
			"postgres://alice:secret@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.2&sslmaxprotocolversion=TLSv1.3&sslnegotiation=direct&channel_binding=require",
			"host=db.internal port=5432 user=alice password='secret' dbname=appdb sslmode=verify-full sslminprotocolversion=TLSv1.2 sslmaxprotocolversion=TLSv1.3 sslnegotiation=direct channel_binding=require",
		}
		for _, dsn := range dsns {
			spec, err := BuildShell(dsn, ShellOptions{
				Env:      []string{"PATH=/usr/bin"},
				LookPath: lookPath,
			})
			if err != nil {
				t.Fatalf("BuildShell: %v", err)
			}
			env := envMap(spec)
			if env["PGSSLMODE"] != "verify-full" {
				t.Fatalf("PGSSLMODE = %q", env["PGSSLMODE"])
			}
			if env["PGSSLMINPROTOCOLVERSION"] != "TLSv1.2" {
				t.Fatalf("PGSSLMINPROTOCOLVERSION = %q, want TLSv1.2", env["PGSSLMINPROTOCOLVERSION"])
			}
			if env["PGSSLMAXPROTOCOLVERSION"] != "TLSv1.3" {
				t.Fatalf("PGSSLMAXPROTOCOLVERSION = %q, want TLSv1.3", env["PGSSLMAXPROTOCOLVERSION"])
			}
			if env["PGSSLNEGOTIATION"] != "direct" {
				t.Fatalf("PGSSLNEGOTIATION = %q, want direct", env["PGSSLNEGOTIATION"])
			}
			if env["PGCHANNELBINDING"] != "require" {
				t.Fatalf("PGCHANNELBINDING = %q, want require", env["PGCHANNELBINDING"])
			}
		}
	})

	t.Run("sslmode_disable_omits_default_min_protocol_and_strips_stale", func(t *testing.T) {
		spec, err := BuildShell("postgres://alice:secret@127.0.0.1:5432/appdb?sslmode=disable", ShellOptions{
			Env:      []string{"PATH=/usr/bin", "PGSSLMINPROTOCOLVERSION=TLSv1.2", "PGCHANNELBINDING=require"},
			LookPath: lookPath,
		})
		if err != nil {
			t.Fatalf("BuildShell: %v", err)
		}
		env := envMap(spec)
		if _, exists := env["PGSSLMINPROTOCOLVERSION"]; exists {
			t.Fatalf("PGSSLMINPROTOCOLVERSION should not be set for sslmode=disable, got %q", env["PGSSLMINPROTOCOLVERSION"])
		}
		if _, exists := env["PGCHANNELBINDING"]; exists {
			t.Fatalf("stale PGCHANNELBINDING should be stripped")
		}
	})
}
