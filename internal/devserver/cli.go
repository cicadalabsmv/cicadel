package devserver

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

func queryCommand(ctx context.Context, args []string, out io.Writer) error {
	name := args[0]
	fs := flag.NewFlagSet("dev "+name, flag.ContinueOnError)
	fs.SetOutput(out)
	dir := fs.String("dir", ".", "running project directory")
	raw := fs.Bool("json", false, "print JSON")
	wait := false
	if name == "status" {
		fs.BoolVar(&wait, "wait", false, "wait up to 15 seconds for readiness or failure")
		fs.Uint64("min-gen", 0, "minimum ready generation")
		fs.Uint64("settle-ms", 0, "milliseconds of uninterrupted readiness")
	} else {
		fs.Uint64("since-seq", 0, "exclude this sequence and earlier entries")
		fs.Int("limit", 0, "maximum results (defaults to the server limit)")
		switch name {
		case "logs":
			fs.String("level", "", "log level")
			fs.String("stream", "", "app or build")
		case "errors":
			fs.String("kind", "all", "all, build, startup, runtime or browser")
		case "requests":
			fs.Int("status-min", 0, "minimum HTTP response status")
			fs.String("path-prefix", "", "request path prefix")
		}
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if fs.NArg() != 0 {
		return management.UsageError{Err: fmt.Errorf("dev %s takes no positional arguments", name)}
	}
	q := url.Values{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "dir", "json", "wait":
		default:
			q.Set(strings.ReplaceAll(f.Name, "-", "_"), f.Value.String())
		}
	})
	if wait {
		q.Set("wait", "15s")
	}
	d, err := devcontrol.Discover(*dir)
	if err != nil {
		return fmt.Errorf("no cicadel dev server found for %s", *dir)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := d.Do(ctx, "GET", name, q)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("dev %s: %s", name, res.Status)
	}
	if *raw {
		_, err = io.Copy(out, res.Body)
		return err
	}
	var report struct {
		statusReport
		Logs     []logEntry
		Errors   []finding
		Requests []requestEntry
	}
	if err = json.NewDecoder(res.Body).Decode(&report); err != nil {
		return err
	}
	if name == "status" {
		fmt.Fprintf(out, "%s (ready generation %d)\n", report.State, report.ReadyGeneration)
		if report.Error != nil {
			fmt.Fprintln(out, report.Error.Message)
		}
		if report.TimedOut {
			fmt.Fprintln(out, "Wait timed out.")
		}
	}
	for _, l := range report.Logs {
		fmt.Fprintf(out, "%d %s %s %s\n", l.Seq, l.Stream, l.Level, l.Message)
	}
	for _, r := range report.Requests {
		fmt.Fprintf(out, "%d %s %s %d %.2fms %dB %s\n", r.Seq, r.Method, r.Path, r.Status, r.DurationMS, r.Bytes, r.RequestID)
	}
	for _, e := range report.Errors {
		fmt.Fprintf(out, "%d %s %s %s %s\n", e.Seq, e.Kind, e.Type, e.Path, e.Message)
		for _, frame := range e.Frames.App {
			fmt.Fprintf(out, "  %s:%d %s\n", frame.File, frame.Line, frame.Function)
		}
	}
	return nil
}
