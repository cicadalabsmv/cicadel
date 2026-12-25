package devserver

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/cicadalabsmv/cicadel/internal/devbrowser"
	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

func browserCommand(ctx context.Context, args []string, out io.Writer) error {
	kind := args[0]
	usage := func(s string) error { return management.UsageError{Err: errors.New(s)} }
	if kind == "browser" {
		if len(args) != 2 || args[1] != "install" {
			return usage("usage: cicadel dev browser install")
		}
		bin, err := devbrowser.Install(ctx)
		if err == nil {
			fmt.Fprintln(out, bin)
		}
		return err
	}
	var r devbrowser.Request
	f := flag.NewFlagSet("dev "+kind, flag.ContinueOnError)
	f.SetOutput(out)
	dir := f.String("dir", ".", "running project directory")
	chrome := f.String("chrome", "", "standalone Chrome executable")
	origin := f.String("url", "", "standalone loopback origin")
	raw := f.Bool("json", false, "print diagnostic JSON")
	f.StringVar(&r.Viewport, "viewport", "desktop", "desktop, tablet, mobile or WxH (comma-separated for check-page)")
	f.Float64Var(&r.DPR, "dpr", 1, "device pixel ratio (0.5–3)")
	f.StringVar(&r.ColorScheme, "color-scheme", "light", "light or dark")
	f.StringVar(&r.WaitSelector, "wait-selector", "", "wait for this CSS selector")
	f.StringVar(&r.As, "as", "", "local dev-session account email")
	f.StringVar(&r.LoginEmail, "login-email", "", "form login email")
	env := f.String("login-password-env", "", "environment variable containing login password")
	f.StringVar(&r.LoginPath, "login-path", "", "form login path (default /accounts/login)")
	f.BoolVar(&r.AllowExternal, "allow-external", false, "allow public external resources")
	var file, steps string
	if kind == "check-page" {
		kind = "check"
	} else {
		f.StringVar(&r.Selector, "selector", "", "scope capture to a CSS selector")
	}
	if kind == "screenshot" || kind == "interact" {
		f.BoolVar(&r.FullPage, "full-page", false, "capture entire page")
		f.StringVar(&file, "out", "", "PNG output (default screenshot.png for screenshot)")
	}
	if kind == "interact" {
		f.StringVar(&steps, "steps", "", "JSON array of 1–20 actions")
	}
	// Support paths before flags (documented spelling) and conventional flags first.
	var paths []string
	args = args[1:]
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		paths = append(paths, args[0])
		args = args[1:]
	}
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return usage(err.Error())
	}
	paths = append(paths, f.Args()...)
	if len(paths) == 0 || len(paths) > 1 && kind != "check" {
		return usage("supply a local path or loopback URL (multiple paths only for check-page)")
	}
	if *env != "" {
		r.Password = os.Getenv(*env)
		if r.Password == "" {
			return usage("missing login password environment value")
		}
	}
	if kind == "interact" {
		if json.Unmarshal([]byte(steps), &r.Steps) != nil {
			return usage("--steps must be a JSON array")
		}
		r.Screenshot = file != ""
	}
	if kind == "screenshot" && file == "" {
		file = "screenshot.png"
	}
	for i, path := range paths {
		u, err := url.Parse(path)
		if err != nil {
			return usage("invalid target")
		}
		if u.IsAbs() {
			base := u.Scheme + "://" + u.Host
			if u.User != nil || *origin != "" && *origin != base {
				return usage("expected one origin without credentials")
			}
			*origin = base
			paths[i] = u.RequestURI()
			if u.Fragment != "" {
				paths[i] += "#" + u.EscapedFragment()
			}
		}
	}
	if kind == "check" {
		r.Paths = paths
	} else {
		r.Path = paths[0]
	}
	if err := r.Validate(kind); err != nil {
		return usage(err.Error())
	}
	var res devbrowser.Result
	var err error
	if *origin == "" {
		d, e := devcontrol.Discover(*dir)
		if e != nil {
			return errors.New("no cicadel dev server found, start it or supply a loopback URL")
		}
		if *chrome == "" {
			res, err = d.Browser(ctx, kind, r)
		} else {
			*origin = d.URL
		}
	}
	if *origin != "" {
		b := devbrowser.Pool{Chrome: *chrome}
		defer b.Close()
		res, err = b.Run(ctx, strings.TrimSuffix(*origin, "/"), kind, r, nil)
		scrubReports(&res, *dir, r.Password)
	}
	if err != nil {
		return err
	}
	if file != "" {
		if len(res.PNG) == 0 {
			return errors.New("empty screenshot")
		}
		if err = os.WriteFile(file, res.PNG, 0600); err != nil {
			return err
		}
		if !*raw {
			fmt.Fprintln(out, file)
		}
	}
	failed := false
	for _, report := range res.Reports {
		if len(report.Issues) > 0 && kind == "check" || len(report.Steps) > 0 && !report.Steps[len(report.Steps)-1].OK {
			failed = true
		}
		if !*raw {
			fmt.Fprintf(out, "%d %s %dx%d request=%s issues=%s\n", report.Status, report.Path, report.Viewport.Width, report.Viewport.Height, report.RequestID, strings.Join(report.Issues, ","))
			fmt.Fprint(out, report.Snapshot)
		}
	}
	if *raw {
		if err = json.NewEncoder(out).Encode(res.Diagnostics(kind)); err != nil {
			return err
		}
	}
	if failed {
		return errors.New("browser checks failed")
	}
	return nil
}
