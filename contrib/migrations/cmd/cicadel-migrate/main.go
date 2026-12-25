// cicadel-migrate inspects and executes immutable migration catalogs.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	migrations "github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type values []string

func (v *values) String() string     { return strings.Join(*v, ",") }
func (v *values) Set(s string) error { *v = append(*v, s); return nil }
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	var apps, targets values
	var offline, allow bool
	var timeout time.Duration
	var reason, name, upFile, downFile, recovery, statesFile string
	var through int64
	flag.StringVar(&statesFile, "states-json", "", "reviewed LegacySnapshot array for handwritten import")
	flag.StringVar(&recovery, "recovery", "", "explicit retry or complete recovery action")
	flag.StringVar(&name, "name", "history", "new artifact name")
	flag.Int64Var(&through, "through", 0, "squash through this app version")
	flag.StringVar(&upFile, "up-file", "", "authored data Up SQL file")
	flag.StringVar(&downFile, "down-file", "", "optional data Down SQL file")
	flag.StringVar(&reason, "reason", "", "deliberate baseline reason")
	flag.Var(&apps, "app", "APP=DIRECTORY (repeat for every managed app)")
	flag.Var(&targets, "target", "APP=VERSION (repeat; zero rolls back app)")
	flag.BoolVar(&offline, "offline", false, "plan a fresh installation without connecting")
	flag.BoolVar(&allow, "allow-data-loss", false, "acknowledge rollback may discard data")
	flag.DurationVar(&timeout, "timeout", time.Minute, "database and lock deadline")
	flag.Parse()
	if len(apps) == 0 || flag.NArg() != 1 {
		return fmt.Errorf("usage: cicadel-migrate -app APP=DIR [-target APP=VERSION] [-offline] plan|sql|show|verify|adopt|baseline|merge|squash|data|import|recover|status|apply")
	}
	action := flag.Arg(0)
	switch action {
	case "migrate":
		action = "apply"
	case "showmigrations":
		action = "status"
	case "sqlmigrate":
		action = "sql"
	}
	if action != "plan" && action != "sql" && action != "show" && action != "apply" && action != "verify" && action != "adopt" && action != "baseline" && action != "merge" && action != "squash" && action != "data" && action != "recover" && action != "import" && action != "status" {
		return fmt.Errorf("unknown command %s", action)
	}
	var defs []migrations.Definition
	for _, app := range apps {
		name, path, ok := strings.Cut(app, "=")
		if !ok {
			return fmt.Errorf("expected APP=DIRECTORY")
		}
		defs = append(defs, migrations.Definition{Name: name, Directory: path})
	}
	target := map[string]int64{}
	for _, s := range targets {
		app, v, ok := strings.Cut(s, "=")
		if !ok {
			return fmt.Errorf("expected APP=VERSION")
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return err
		}
		if _, ok := target[app]; ok {
			return fmt.Errorf("duplicate target %s", app)
		}
		target[app] = n
	}
	if action == "import" {
		if len(defs) != 1 || statesFile == "" {
			return fmt.Errorf("import requires one -app and -states-json")
		}
		data, err := os.ReadFile(statesFile)
		if err != nil {
			return err
		}
		var snapshots []migrations.LegacySnapshot
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&snapshots); err != nil {
			return err
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			return fmt.Errorf("trailing snapshot JSON")
		}
		path, err := migrations.ImportGoose(defs[0], snapshots)
		if err != nil {
			return err
		}
		fmt.Println(path)
		return nil
	}
	if action == "merge" || action == "data" {
		if len(defs) != 1 {
			return fmt.Errorf("merge/data requires exactly one -app")
		}
		var result migrations.Result
		var err error
		if action == "merge" {
			result, err = migrations.Merge(defs[0], migrations.Options{Name: name})
		} else {
			if upFile == "" {
				return fmt.Errorf("data requires -up-file")
			}
			up, e := os.ReadFile(upFile)
			if e != nil {
				return e
			}
			var down []byte
			if downFile != "" {
				down, e = os.ReadFile(downFile)
				if e != nil {
					return e
				}
			}
			result, err = migrations.RecordData(defs[0], string(up), string(down), migrations.Options{Name: name})
		}
		if err != nil {
			return err
		}
		fmt.Println(result.Path)
		return nil
	}
	if action == "squash" {
		if len(targets) != 1 {
			return fmt.Errorf("squash requires one -target APP=VERSION and all dependency -app definitions")
		}
		var app string
		for k, v := range target {
			app = k
			if through == 0 {
				through = v
			}
		}
		path, err := migrations.Squash(defs, app, through, name)
		if err != nil {
			return err
		}
		fmt.Println(path)
		return nil
	}
	catalog, err := migrations.Load(defs...)
	if err != nil {
		return err
	}
	if action == "show" {
		for _, m := range catalog.Ordered() {
			fmt.Printf("%s %s %s dependencies=%v irreversible=%t\n", m.Ref, m.SHA256, m.Path, m.Dependencies, m.Irreversible)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var steps []migrations.Step
	if offline {
		if action == "apply" || action == "verify" || action == "adopt" || action == "baseline" || action == "recover" || action == "status" {
			return fmt.Errorf("apply/verify/adopt cannot run offline")
		}
		steps, err = catalog.Plan(nil, target)
	} else {
		dsn := os.Getenv("DATABASE_URL")
		if strings.TrimSpace(dsn) == "" {
			return fmt.Errorf("DATABASE_URL is required (or use -offline for a fresh-install plan)")
		}
		db, e := openDatabase(dsn)
		if e != nil {
			return e
		}
		defer db.Close()
		runner := migrations.Runner{DB: db, Catalog: catalog}
		if action == "status" {
			status, err := runner.Status(ctx)
			if err != nil {
				return err
			}
			for _, s := range status {
				state := "pending"
				if s.Applied {
					state = "applied"
				}
				fmt.Printf("%s %s %s\n", s.Migration.Ref, state, s.Migration.SHA256)
			}
			return nil
		}
		if action == "recover" {
			if len(target) != 1 {
				return fmt.Errorf("recover requires one -target APP=VERSION")
			}
			for app, v := range target {
				return runner.Recover(ctx, migrations.Ref{App: app, Version: v}, recovery)
			}
		}
		if action == "verify" {
			return runner.Verify(ctx)
		}
		if action == "adopt" {
			return runner.Adopt(ctx)
		}
		if action == "baseline" {
			return runner.Baseline(ctx, reason)
		}
		if action == "apply" {
			return runner.Apply(ctx, migrations.ApplyOptions{Targets: target, AllowDataLoss: allow})
		}
		steps, err = runner.Inspect(ctx, target)
	}
	if err != nil {
		return err
	}
	for _, step := range steps {
		direction := "up"
		statement := step.Migration.Up
		if step.Down {
			direction = "down"
			statement = step.Migration.Down
		}
		fmt.Printf("-- %s %s\n", direction, step.Migration.Ref)
		if step.Replacement != nil {
			fmt.Printf("-- replacement %s (%d original migrations)\n", step.Replacement.Path, len(step.Replacement.Members))
		}
		if action == "sql" {
			fmt.Println(statement)
		}
	}
	return nil
}

// tls12CipherSuites restricts explicit TLS 1.2 escape-hatch connections to
// 256-bit AEAD suites, excluding AES-128.
var tls12CipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}

func openDatabase(dsn string) (*sql.DB, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == ":memory:" || strings.HasPrefix(dsn, "sqlite://") || strings.HasPrefix(dsn, "file:") {
		s := settings.Defaults()
		s.DatabaseURL = dsn
		db, err := database.Open(context.Background(), s)
		if err != nil {
			return nil, err
		}
		return db.DB()
	}
	cfg, err := parseDatabaseConfig(dsn)
	if err != nil {
		return nil, err
	}
	return stdlib.OpenDB(*cfg), nil
}

func parseDatabaseConfig(raw string) (*pgx.ConnConfig, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("invalid PostgreSQL DATABASE_URL: empty")
	}
	if strings.ContainsRune(trimmed, 0) {
		return nil, fmt.Errorf("invalid PostgreSQL DATABASE_URL: contains NUL byte")
	}
	if idx := strings.Index(trimmed, "://"); idx > 0 && isURLScheme(trimmed[:idx]) {
		scheme := strings.ToLower(trimmed[:idx])
		if scheme != "postgres" && scheme != "postgresql" {
			return nil, fmt.Errorf("unsupported database provider: scheme %q is not supported for pgx", scheme)
		}
	} else if strings.HasPrefix(strings.ToLower(trimmed), "file:") {
		return nil, fmt.Errorf("unsupported database provider: file DSNs are not supported for pgx")
	}
	cfg, err := pgx.ParseConfig(trimmed)
	if err != nil {
		// Never wrap pgx's parse error verbatim, as malformed DSNs may echo
		// substrings near userinfo or password fields.
		return nil, fmt.Errorf("invalid PostgreSQL DATABASE_URL: check connection string syntax")
	}
	if err := hardenConnConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func isURLScheme(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isAlpha {
				return false
			}
			continue
		}
		if !isAlpha && !isDigit && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func hardenConnConfig(cfg *pgx.ConnConfig) error {
	if cfg == nil {
		return nil
	}
	rawMin, _ := popRuntimeParam(cfg.RuntimeParams, "sslminprotocolversion")
	rawMax, _ := popRuntimeParam(cfg.RuntimeParams, "sslmaxprotocolversion")

	minVer, err := parseTLSProtocolVersion(rawMin, "sslminprotocolversion")
	if err != nil {
		return err
	}
	maxVer, err := parseTLSProtocolVersion(rawMax, "sslmaxprotocolversion")
	if err != nil {
		return err
	}
	if minVer == 0 {
		minVer = tls.VersionTLS13
	}
	if maxVer != 0 && minVer > maxVer {
		return fmt.Errorf("invalid PostgreSQL DATABASE_URL: sslminprotocolversion cannot exceed sslmaxprotocolversion")
	}

	hardenTLSConfig(cfg.TLSConfig, minVer, maxVer)
	for _, fb := range cfg.Fallbacks {
		if fb != nil {
			hardenTLSConfig(fb.TLSConfig, minVer, maxVer)
		}
	}
	return nil
}

func hardenTLSConfig(tlsCfg *tls.Config, minVer, maxVer uint16) {
	if tlsCfg == nil {
		return
	}
	tlsCfg.MinVersion = minVer
	if maxVer != 0 {
		tlsCfg.MaxVersion = maxVer
	}
	if minVer == tls.VersionTLS12 {
		tlsCfg.CipherSuites = append([]uint16(nil), tls12CipherSuites...)
	}
}

func popRuntimeParam(params map[string]string, name string) (string, bool) {
	if len(params) == 0 {
		return "", false
	}
	if v, ok := params[name]; ok {
		delete(params, name)
		for k := range params {
			if strings.EqualFold(k, name) {
				delete(params, k)
			}
		}
		return v, true
	}
	var matches []string
	for k := range params {
		if strings.EqualFold(k, name) {
			matches = append(matches, k)
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	sort.Strings(matches)
	val := params[matches[0]]
	for _, k := range matches {
		delete(params, k)
	}
	return val, true
}

func parseTLSProtocolVersion(raw, param string) (uint16, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return 0, nil
	}
	switch {
	case strings.EqualFold(v, "TLSv1.3"):
		return tls.VersionTLS13, nil
	case strings.EqualFold(v, "TLSv1.2"):
		return tls.VersionTLS12, nil
	default:
		return 0, fmt.Errorf("invalid PostgreSQL DATABASE_URL: invalid %s; supported values are TLSv1.3 and TLSv1.2", param)
	}
}
