package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

// DevSessionCommand returns a project management command. Its JSON output
// is a bearer credential for the local CLI. Never mount it as a handler.
func (b *Browser) DevSessionCommand(s settings.Settings, out io.Writer) cicadel.Command {
	return func(ctx context.Context, args []string) error {
		host, _, err := net.SplitHostPort(s.Address)
		if !s.Debug || os.Getenv("CICADEL_DEV_AUTH") != "1" || s.SecureRedirect || err != nil || !net.ParseIP(host).IsLoopback() {
			return errors.New("dev-session requires Debug, CICADEL_DEV_AUTH=1, SecureRedirect off and a loopback IP")
		}
		if os.Getenv("CICADEL_BROWSER_SESSION_STORE") == "memory" {
			return errors.New("dev-session requires a session store shared with the server")
		}
		flags := flag.NewFlagSet("dev-session", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		user := flags.String("user", "", "account email")
		ttl := flags.Duration("ttl", 15*time.Minute, "session lifetime")
		if flags.Parse(args) != nil || flags.NArg() != 0 || strings.TrimSpace(*user) == "" || *ttl <= 0 || *ttl > time.Hour {
			return errors.New("usage: dev-session --user EMAIL [--ttl 15m] (maximum 1h)")
		}
		ctx, err = b.sessions.Load(ctx, "")
		if err != nil {
			return err
		}
		deadline := time.Now().Add(min(*ttl, b.service.options.SessionLifetime, b.sessions.Lifetime))
		raw := token()
		var id int64
		db := b.service.options.DB.WithContext(ctx)
		result := db.Raw("SELECT id FROM accounts_users WHERE email=? AND active", strings.ToLower(strings.TrimSpace(*user))).Scan(&id)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 || id <= 0 {
			return ErrCredentials
		}
		if err = db.Exec("INSERT INTO accounts_sessions(token,user_id,expires,backend) VALUES(?,?,?,?)", digest(raw), id, deadline, "dev-session").Error; err != nil {
			return err
		}
		if err = b.establishUser(ctx, raw, id); err != nil {
			return err
		}
		b.sessions.SetDeadline(ctx, deadline)
		value, expires, err := b.sessions.Commit(ctx)
		if err != nil {
			_ = b.service.discard(ctx, raw)
			return err
		}
		c := b.sessions.Cookie
		return json.NewEncoder(out).Encode(http.Cookie{Name: c.Name, Value: value, Path: c.Path, Secure: c.Secure, HttpOnly: true, SameSite: c.SameSite, Expires: expires})
	}
}
