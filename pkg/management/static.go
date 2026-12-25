package management

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/cicadalabsmv/cicadel/pkg/static"
)

func (m Manager) collectStatic(ctx context.Context, args []string, output io.Writer) error {
	flags := flag.NewFlagSet("collectstatic", flag.ContinueOnError)
	flags.SetOutput(output)
	compress := flags.Bool("compress", false, "write precompressed .gz sidecar files alongside compressible assets")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	if flags.NArg() != 1 || flags.Arg(0) == "" {
		return usage("usage: collectstatic [--compress] DIRECTORY")
	}
	dir := flags.Arg(0)
	count, err := m.App.Static().CollectWithOptions(ctx, dir, static.CollectOptions{Compress: *compress})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "collected %d static files into %s\n", count, dir)
	return err
}

type findStaticEntry struct {
	App      string `json:"app"`
	Name     string `json:"name"`
	Hashed   string `json:"hashed"`
	URL      string `json:"url"`
	Size     int64  `json:"size"`
	GzipSize int64  `json:"gzip_size,omitempty"`
	Digest   string `json:"digest"`
}

func (m Manager) findStatic(ctx context.Context, args []string, output io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	flags := flag.NewFlagSet("findstatic", flag.ContinueOnError)
	flags.SetOutput(output)
	asJSON := flags.Bool("json", false, "emit matching static files as JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	manifest := m.App.Static()
	queries := flags.Args()
	var matched []static.File
	seen := map[string]bool{}
	if len(queries) == 0 {
		matched = manifest.Find("")
	} else {
		for _, q := range queries {
			found := manifest.Find(q)
			if len(found) == 0 {
				return fmt.Errorf("findstatic: no static file matching %q", q)
			}
			for _, f := range found {
				key := f.App + "/" + f.Name
				if !seen[key] {
					seen[key] = true
					matched = append(matched, f)
				}
			}
		}
	}
	entries := make([]findStaticEntry, 0, len(matched))
	for _, f := range matched {
		u, err := manifest.URL(f.App, f.Name)
		if err != nil {
			return err
		}
		entries = append(entries, findStaticEntry{
			App:      f.App,
			Name:     f.Name,
			Hashed:   f.Hashed,
			URL:      u,
			Size:     f.Size,
			GzipSize: f.GzipSize,
			Digest:   f.Digest,
		})
	}
	if *asJSON {
		enc := json.NewEncoder(output)
		enc.SetIndent("", "  ")
		return enc.Encode(entries)
	}
	for _, e := range entries {
		if e.GzipSize > 0 {
			if _, err := fmt.Fprintf(output, "%s/%s -> %s (%d bytes, %d bytes gz)\n", e.App, e.Name, e.URL, e.Size, e.GzipSize); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(output, "%s/%s -> %s (%d bytes)\n", e.App, e.Name, e.URL, e.Size); err != nil {
				return err
			}
		}
	}
	return nil
}
