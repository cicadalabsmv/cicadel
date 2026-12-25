package main

import (
	"crypto/tls"
	"slices"
	"strings"
	"testing"
)

func TestParseDatabaseConfigTLSHardening(t *testing.T) {
	for _, k := range []string{
		"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD",
		"PGSSLMODE", "PGSSLROOTCERT", "PGSSLCERT", "PGSSLKEY",
		"PGSSLMINPROTOCOLVERSION", "PGSSLMAXPROTOCOLVERSION",
	} {
		t.Setenv(k, "")
	}

	wantTLS12Suites := []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
		tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
	}

	for _, mode := range []string{"verify-full", "require", "prefer", ""} {
		name := mode
		if name == "" {
			name = "default_prefer"
		}
		t.Run("default_tls13_"+name, func(t *testing.T) {
			dsn := "postgres://migrator:secret@db1.internal:5432,db2.internal:5432/appdb"
			if mode != "" {
				dsn += "?sslmode=" + mode
			}
			cfg, err := parseDatabaseConfig(dsn)
			if err != nil {
				t.Fatalf("parseDatabaseConfig(%s): %v", name, err)
			}
			if cfg.TLSConfig == nil || cfg.TLSConfig.MinVersion != tls.VersionTLS13 {
				t.Fatalf("primary TLSConfig not hardened to TLS 1.3: %+v", cfg.TLSConfig)
			}
			for i, fb := range cfg.Fallbacks {
				if fb.TLSConfig != nil && fb.TLSConfig.MinVersion != tls.VersionTLS13 {
					t.Fatalf("Fallback[%d].TLSConfig.MinVersion = %#x, want TLS 1.3", i, fb.TLSConfig.MinVersion)
				}
			}
		})
	}

	t.Run("sslmode_allow_hardens_fallback", func(t *testing.T) {
		cfg, err := parseDatabaseConfig("postgres://migrator:secret@db.internal:5432/appdb?sslmode=allow")
		if err != nil {
			t.Fatalf("parseDatabaseConfig: %v", err)
		}
		if cfg.TLSConfig != nil {
			t.Fatalf("expected nil primary TLSConfig for sslmode=allow")
		}
		if len(cfg.Fallbacks) == 0 || cfg.Fallbacks[0].TLSConfig == nil || cfg.Fallbacks[0].TLSConfig.MinVersion != tls.VersionTLS13 {
			t.Fatalf("expected TLS 1.3 on fallback for sslmode=allow")
		}
	})

	t.Run("sslmode_disable_leaves_tls_nil", func(t *testing.T) {
		cfg, err := parseDatabaseConfig("postgres://migrator:secret@127.0.0.1:5432/appdb?sslmode=disable")
		if err != nil {
			t.Fatalf("parseDatabaseConfig: %v", err)
		}
		if cfg.TLSConfig != nil {
			t.Fatalf("expected nil TLSConfig for sslmode=disable")
		}
		db, err := openDatabase("postgres://migrator:secret@127.0.0.1:5432/appdb?sslmode=disable")
		if err != nil {
			t.Fatalf("openDatabase(disable): %v", err)
		}
		_ = db.Close()
	})

	t.Run("escape_hatch_tls12_and_runtime_params_stripped", func(t *testing.T) {
		cfg, err := parseDatabaseConfig("postgres://migrator:secret@db1.internal:5432,db2.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.2&sslmaxprotocolversion=TLSv1.3")
		if err != nil {
			t.Fatalf("parseDatabaseConfig: %v", err)
		}
		if cfg.TLSConfig == nil || cfg.TLSConfig.MinVersion != tls.VersionTLS12 || cfg.TLSConfig.MaxVersion != tls.VersionTLS13 {
			t.Fatalf("unexpected primary TLSConfig: %+v", cfg.TLSConfig)
		}
		if !slices.Equal(cfg.TLSConfig.CipherSuites, wantTLS12Suites) {
			t.Fatalf("unexpected primary CipherSuites: %v", cfg.TLSConfig.CipherSuites)
		}
		if len(cfg.Fallbacks) != 1 || cfg.Fallbacks[0].TLSConfig == nil || cfg.Fallbacks[0].TLSConfig.MinVersion != tls.VersionTLS12 {
			t.Fatalf("unexpected fallback TLSConfig: %+v", cfg.Fallbacks)
		}
		if !slices.Equal(cfg.Fallbacks[0].TLSConfig.CipherSuites, wantTLS12Suites) {
			t.Fatalf("unexpected fallback CipherSuites: %v", cfg.Fallbacks[0].TLSConfig.CipherSuites)
		}
		for k := range cfg.RuntimeParams {
			if strings.EqualFold(k, "sslminprotocolversion") || strings.EqualFold(k, "sslmaxprotocolversion") {
				t.Fatalf("TLS protocol param %q leaked into RuntimeParams", k)
			}
		}
	})

	t.Run("invalid_values_and_credential_redaction", func(t *testing.T) {
		const secret = "MigrateSecretPass_31415"
		cases := []string{
			"postgres://migrator:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.1",
			"postgres://migrator:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1",
			"postgres://migrator:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=garbage",
			"postgres://migrator:" + secret + "@db.internal:5432/appdb?sslmode=verify-full&sslmaxprotocolversion=TLSv1.2",
			"postgres://migrator:" + secret + "@[::1:badport/appdb",
			"mysql://migrator:" + secret + "@db.internal/appdb",
			"file:",
			"",
		}
		for _, dsn := range cases {
			_, err := openDatabase(dsn)
			if err == nil {
				t.Fatalf("expected error for DSN %q", dsn)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret: %v", err)
			}
		}
	})
}
