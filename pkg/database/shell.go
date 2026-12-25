package database

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrInvalidDatabaseURL indicates a missing or malformed connection string.
	ErrInvalidDatabaseURL = errors.New("database: invalid DATABASE_URL")
	// ErrUnsupportedProvider indicates a non-PostgreSQL database URL or dialector.
	ErrUnsupportedProvider = errors.New("database: unsupported provider for PostgreSQL operation")
	// ErrShellUnavailable indicates the PostgreSQL client executable (psql) could not be found.
	ErrShellUnavailable = errors.New("database: psql executable not found")
)

// TargetInfo describes a parsed PostgreSQL connection target with all secrets removed.
type TargetInfo struct {
	Host        string `json:"host"`
	Port        uint16 `json:"port"`
	Database    string `json:"database"`
	User        string `json:"user"`
	SSLMode     string `json:"ssl_mode,omitempty"`
	HasPassword bool   `json:"has_password"`
}

// String formats TargetInfo as a redacted key=value summary. It never includes passwords.
func (t TargetInfo) String() string {
	var parts []string
	if t.Host != "" {
		parts = append(parts, "host="+t.Host)
	}
	if t.Port != 0 {
		parts = append(parts, "port="+strconv.FormatUint(uint64(t.Port), 10))
	}
	if t.User != "" {
		parts = append(parts, "user="+t.User)
	}
	if t.Database != "" {
		parts = append(parts, "database="+t.Database)
	}
	if t.SSLMode != "" {
		parts = append(parts, "sslmode="+t.SSLMode)
	}
	return strings.Join(parts, " ")
}

// ShellOptions configures a PostgreSQL psql shell invocation.
type ShellOptions struct {
	// Binary overrides the psql executable name or path. Defaults to "psql".
	Binary string
	// Command runs a single SQL command via psql -c instead of an interactive session.
	Command string
	// ReadOnly sets PGOPTIONS so every transaction defaults to read-only.
	ReadOnly bool
	// Env provides the base environment. Defaults to os.Environ().
	Env []string
	// LookPath overrides exec.LookPath for testing binary lookup behavior.
	LookPath func(file string) (string, error)
}

// ShellSpec is a prepared psql command. Secret values live only in unexported
// environment variables so process arguments, logs, and diagnostics never leak
// credentials.
type ShellSpec struct {
	Binary string
	Args   []string
	Target TargetInfo

	pgKeys []string
	env    []string
}

// Summary returns a redacted human-readable description of the shell invocation.
// It never includes passwords or raw connection URLs.
func (s ShellSpec) Summary() string {
	var b strings.Builder
	b.WriteString(s.Binary)
	if len(s.Args) > 0 {
		for _, arg := range s.Args {
			b.WriteByte(' ')
			b.WriteString(strconv.Quote(arg))
		}
	}
	if target := s.Target.String(); target != "" {
		b.WriteString(" (")
		b.WriteString(target)
		b.WriteByte(')')
	}
	return b.String()
}

// EnvKeys returns the sorted names of PostgreSQL environment variables configured
// for the child process, without their values.
func (s ShellSpec) EnvKeys() []string {
	return slices.Clone(s.pgKeys)
}

// Run executes the prepared psql process until completion or ctx cancellation.
// Returned errors never include credentials or the raw DATABASE_URL.
func (s ShellSpec) Run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) error {
	if s.Binary == "" {
		return fmt.Errorf("%w: empty binary", ErrShellUnavailable)
	}
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	cmd := exec.CommandContext(ctx, s.Binary, s.Args...)
	cmd.Env = slices.Clone(s.env)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return fmt.Errorf("database shell exited with status %d", exitErr.ExitCode())
		}
		return fmt.Errorf("database shell failed to start: %w", err)
	}
	return nil
}

// ParseTarget validates databaseURL as a PostgreSQL connection string and returns
// its redacted TargetInfo without exposing passwords in errors.
func ParseTarget(databaseURL string) (TargetInfo, error) {
	cfg, extras, err := parsePostgresDSN(databaseURL)
	if err != nil {
		return TargetInfo{}, err
	}
	return targetFromConfig(cfg, extras), nil
}

// BuildShell validates databaseURL, checks psql availability, and constructs a
// secret-safe ShellSpec passing connection parameters solely through PG*
// environment variables.
func BuildShell(databaseURL string, opts ShellOptions) (ShellSpec, error) {
	cfg, extras, err := parsePostgresDSN(databaseURL)
	if err != nil {
		return ShellSpec{}, err
	}
	if strings.ContainsRune(opts.Command, 0) {
		return ShellSpec{}, errors.New("database shell command must not contain NUL bytes")
	}
	binName := strings.TrimSpace(opts.Binary)
	if binName == "" {
		binName = "psql"
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	resolved, err := lookPath(binName)
	if err != nil {
		return ShellSpec{}, fmt.Errorf("%w: %q not found on PATH; install PostgreSQL client tools to use dbshell", ErrShellUnavailable, binName)
	}

	target := targetFromConfig(cfg, extras)
	pgEnv := map[string]string{}
	setPG := func(key, value string) error {
		if value == "" {
			return nil
		}
		if strings.ContainsAny(value, "\x00\r\n") {
			return fmt.Errorf("%w: connection parameter %s contains invalid control characters", ErrInvalidDatabaseURL, key)
		}
		pgEnv[key] = value
		return nil
	}
	if err := setPG("PGHOST", cfg.Host); err != nil {
		return ShellSpec{}, err
	}
	if cfg.Port != 0 {
		if err := setPG("PGPORT", strconv.FormatUint(uint64(cfg.Port), 10)); err != nil {
			return ShellSpec{}, err
		}
	}
	if err := setPG("PGUSER", cfg.User); err != nil {
		return ShellSpec{}, err
	}
	if err := setPG("PGDATABASE", cfg.Database); err != nil {
		return ShellSpec{}, err
	}
	if err := setPG("PGPASSWORD", cfg.Password); err != nil {
		return ShellSpec{}, err
	}
	sslMinProto := canonicalTLSProtocolVersion(extras["sslminprotocolversion"])
	if sslMinProto == "" && !strings.EqualFold(extras["sslmode"], "disable") {
		sslMinProto = "TLSv1.3"
	}
	sslMaxProto := canonicalTLSProtocolVersion(extras["sslmaxprotocolversion"])
	for _, pair := range [][2]string{
		{"PGSSLMODE", extras["sslmode"]},
		{"PGSSLROOTCERT", extras["sslrootcert"]},
		{"PGSSLCERT", extras["sslcert"]},
		{"PGSSLKEY", extras["sslkey"]},
		{"PGSSLMINPROTOCOLVERSION", sslMinProto},
		{"PGSSLMAXPROTOCOLVERSION", sslMaxProto},
		{"PGSSLNEGOTIATION", extras["sslnegotiation"]},
		{"PGCHANNELBINDING", extras["channel_binding"]},
		{"PGCONNECT_TIMEOUT", extras["connect_timeout"]},
		{"PGAPPNAME", extras["application_name"]},
	} {
		if err := setPG(pair[0], pair[1]); err != nil {
			return ShellSpec{}, err
		}
	}
	pgOptions := strings.TrimSpace(extras["options"])
	if opts.ReadOnly {
		if pgOptions != "" {
			pgOptions += " "
		}
		pgOptions += "-c default_transaction_read_only=on"
	}
	if err := setPG("PGOPTIONS", pgOptions); err != nil {
		return ShellSpec{}, err
	}

	baseEnv := opts.Env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	env := make([]string, 0, len(baseEnv)+len(pgEnv))
	for _, entry := range baseEnv {
		key, _, _ := strings.Cut(entry, "=")
		if strippedPGEnv[key] {
			continue
		}
		env = append(env, entry)
	}
	pgKeys := make([]string, 0, len(pgEnv))
	for k := range pgEnv {
		pgKeys = append(pgKeys, k)
	}
	slices.Sort(pgKeys)
	for _, k := range pgKeys {
		env = append(env, k+"="+pgEnv[k])
	}

	var args []string
	if opts.Command != "" {
		args = append(args, "-v", "ON_ERROR_STOP=1", "-c", opts.Command)
	}
	return ShellSpec{
		Binary: resolved,
		Args:   args,
		Target: target,
		pgKeys: pgKeys,
		env:    env,
	}, nil
}

// RunShell builds and executes a PostgreSQL psql shell for databaseURL.
func RunShell(ctx context.Context, databaseURL string, opts ShellOptions, stdin io.Reader, stdout, stderr io.Writer) error {
	spec, err := BuildShell(databaseURL, opts)
	if err != nil {
		return err
	}
	return spec.Run(ctx, stdin, stdout, stderr)
}

var strippedPGEnv = map[string]bool{
	"PGHOST":                  true,
	"PGHOSTADDR":              true,
	"PGPORT":                  true,
	"PGDATABASE":              true,
	"PGUSER":                  true,
	"PGPASSWORD":              true,
	"PGPASSFILE":              true,
	"PGSERVICE":               true,
	"PGSERVICEFILE":           true,
	"PGSSLMODE":               true,
	"PGSSLROOTCERT":           true,
	"PGSSLCERT":               true,
	"PGSSLKEY":                true,
	"PGSSLMINPROTOCOLVERSION": true,
	"PGSSLMAXPROTOCOLVERSION": true,
	"PGSSLNEGOTIATION":        true,
	"PGCHANNELBINDING":        true,
	"PGCONNECT_TIMEOUT":       true,
	"PGAPPNAME":               true,
	"PGOPTIONS":               true,
}

func targetFromConfig(cfg *pgx.ConnConfig, extras map[string]string) TargetInfo {
	return TargetInfo{
		Host:        cfg.Host,
		Port:        cfg.Port,
		Database:    cfg.Database,
		User:        cfg.User,
		SSLMode:     extras["sslmode"],
		HasPassword: cfg.Password != "",
	}
}

func parsePostgresDSN(raw string) (*pgx.ConnConfig, map[string]string, error) {
	cfg, err := ParseConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	trimmed := strings.TrimSpace(raw)
	extras := extractLibpqOptions(trimmed)
	if extras["application_name"] == "" && cfg.RuntimeParams["application_name"] != "" {
		extras["application_name"] = cfg.RuntimeParams["application_name"]
	}
	return cfg, extras, nil
}

// extractLibpqOptions reads selected non-secret libpq parameters from either a
// postgres:// URL or a keyword=value DSN.
func extractLibpqOptions(raw string) map[string]string {
	out := map[string]string{}
	allowed := map[string]bool{
		"sslmode":               true,
		"sslrootcert":           true,
		"sslcert":               true,
		"sslkey":                true,
		"sslminprotocolversion": true,
		"sslmaxprotocolversion": true,
		"sslnegotiation":        true,
		"channel_binding":       true,
		"connect_timeout":       true,
		"application_name":      true,
		"options":               true,
	}
	if strings.HasPrefix(strings.ToLower(raw), "postgres://") || strings.HasPrefix(strings.ToLower(raw), "postgresql://") {
		if u, err := url.Parse(raw); err == nil {
			for k, vals := range u.Query() {
				lk := strings.ToLower(k)
				if allowed[lk] && len(vals) > 0 && vals[0] != "" {
					out[lk] = vals[0]
				}
			}
		}
		return out
	}
	for k, v := range parseKeywordDSN(raw) {
		lk := strings.ToLower(k)
		if allowed[lk] && v != "" {
			out[lk] = v
		}
	}
	return out
}

func parseKeywordDSN(s string) map[string]string {
	out := map[string]string{}
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
		if i >= len(s) {
			break
		}
		start := i
		for i < len(s) && s[i] != '=' && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		key := s[start:i]
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) || s[i] != '=' {
			break
		}
		i++ // skip '='
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			out[key] = ""
			break
		}
		var val strings.Builder
		if s[i] == '\'' {
			i++
			for i < len(s) {
				if s[i] == '\\' && i+1 < len(s) {
					i++
					val.WriteByte(s[i])
					i++
					continue
				}
				if s[i] == '\'' {
					if i+1 < len(s) && s[i+1] == '\'' {
						val.WriteByte('\'')
						i += 2
						continue
					}
					i++
					break
				}
				val.WriteByte(s[i])
				i++
			}
		} else {
			for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '\n' && s[i] != '\r' {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				val.WriteByte(s[i])
				i++
			}
		}
		out[key] = val.String()
	}
	return out
}
