package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/website/internal/site"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(management.ExitCode(err))
	}
}

func run(ctx context.Context, rawArgs []string) error {
	opts, args := extractSiteFlags(rawArgs)

	// Static build/check commands use an isolated temporary SQLite database
	// unless DATABASE_URL is explicitly configured so builds never collide
	// with a running local dev server or leave stale state behind.
	if len(args) > 0 && (args[0] == "staticsite:build" || args[0] == "staticsite:check") && os.Getenv("DATABASE_URL") == "" {
		opts.UseTempDB = true
	}

	inst, err := site.Build(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = inst.Close() }()

	return inst.Manager.Run(ctx, args)
}

func extractSiteFlags(raw []string) (site.Options, []string) {
	var opts site.Options
	var rest []string
	for i := 0; i < len(raw); i++ {
		arg := raw[i]
		switch {
		case arg == "--repo-root" && i+1 < len(raw):
			i++
			opts.RepoRoot = raw[i]
		case strings.HasPrefix(arg, "--repo-root="):
			opts.RepoRoot = strings.TrimPrefix(arg, "--repo-root=")
		case arg == "--website-dir" && i+1 < len(raw):
			i++
			opts.WebsiteDir = raw[i]
		case strings.HasPrefix(arg, "--website-dir="):
			opts.WebsiteDir = strings.TrimPrefix(arg, "--website-dir=")
		default:
			rest = append(rest, arg)
		}
	}
	return opts, rest
}
