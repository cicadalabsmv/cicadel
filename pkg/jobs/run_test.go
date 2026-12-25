package jobs

import (
	"context"
	"crypto/tls"
	"slices"
	"strings"
	"testing"

	"github.com/riverqueue/river"
)

func TestParsePoolConfigTLSHardening(t *testing.T) {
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

	for _, mode := range []string{"verify-full", "require", "prefer"} {
		t.Run("default_tls13_"+mode, func(t *testing.T) {
			cfg, err := parsePoolConfig("postgres://worker:secret@db1.internal:5432,db2.internal:5432/appdb?sslmode=" + mode + "&pool_max_conns=4")
			if err != nil {
				t.Fatalf("parsePoolConfig(%s): %v", mode, err)
			}
			if cfg.MaxConns != 4 {
				t.Fatalf("MaxConns = %d, want 4", cfg.MaxConns)
			}
			if cfg.ConnConfig.TLSConfig == nil {
				t.Fatalf("expected non-nil TLSConfig for sslmode=%s", mode)
			}
			if cfg.ConnConfig.TLSConfig.MinVersion != tls.VersionTLS13 {
				t.Fatalf("MinVersion = %#x, want TLS 1.3", cfg.ConnConfig.TLSConfig.MinVersion)
			}
			for i, fb := range cfg.ConnConfig.Fallbacks {
				if fb.TLSConfig != nil && fb.TLSConfig.MinVersion != tls.VersionTLS13 {
					t.Fatalf("Fallback[%d].TLSConfig.MinVersion = %#x, want TLS 1.3", i, fb.TLSConfig.MinVersion)
				}
			}
		})
	}

	t.Run("sslmode_disable_leaves_tls_nil", func(t *testing.T) {
		cfg, err := parsePoolConfig("postgres://worker:secret@127.0.0.1:5432/appdb?sslmode=disable")
		if err != nil {
			t.Fatalf("parsePoolConfig: %v", err)
		}
		if cfg.ConnConfig.TLSConfig != nil {
			t.Fatalf("expected nil TLSConfig for sslmode=disable")
		}
	})

	t.Run("escape_hatch_tls12_and_runtime_param_stripped", func(t *testing.T) {
		cfg, err := parsePoolConfig("postgres://worker:secret@db1.internal:5432,db2.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.2")
		if err != nil {
			t.Fatalf("parsePoolConfig: %v", err)
		}
		if cfg.ConnConfig.TLSConfig == nil || cfg.ConnConfig.TLSConfig.MinVersion != tls.VersionTLS12 {
			t.Fatalf("expected TLS 1.2 MinVersion, got %+v", cfg.ConnConfig.TLSConfig)
		}
		if !slices.Equal(cfg.ConnConfig.TLSConfig.CipherSuites, wantTLS12Suites) {
			t.Fatalf("unexpected CipherSuites: %v", cfg.ConnConfig.TLSConfig.CipherSuites)
		}
		if len(cfg.ConnConfig.Fallbacks) != 1 || cfg.ConnConfig.Fallbacks[0].TLSConfig == nil || cfg.ConnConfig.Fallbacks[0].TLSConfig.MinVersion != tls.VersionTLS12 {
			t.Fatalf("expected TLS 1.2 on fallback")
		}
		if !slices.Equal(cfg.ConnConfig.Fallbacks[0].TLSConfig.CipherSuites, wantTLS12Suites) {
			t.Fatalf("unexpected fallback CipherSuites: %v", cfg.ConnConfig.Fallbacks[0].TLSConfig.CipherSuites)
		}
		if _, leaked := cfg.ConnConfig.RuntimeParams["sslminprotocolversion"]; leaked {
			t.Fatalf("sslminprotocolversion leaked into RuntimeParams")
		}
	})

	t.Run("run_rejects_invalid_sslminprotocolversion_without_leaking_secret", func(t *testing.T) {
		const secret = "JobWorkerSecretPass_8842"
		err := Run(context.Background(), "postgres://worker:"+secret+"@db.internal:5432/appdb?sslmode=verify-full&sslminprotocolversion=TLSv1.1", &river.Config{})
		if err == nil {
			t.Fatal("expected error for invalid sslminprotocolversion")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("Run error leaked secret: %v", err)
		}
		if !strings.Contains(err.Error(), "sslminprotocolversion") {
			t.Fatalf("expected clear sslminprotocolversion error, got: %v", err)
		}
	})
}
