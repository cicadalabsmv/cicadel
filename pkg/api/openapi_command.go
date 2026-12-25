package api

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// OpenAPICommand returns an offline management command. The registry must be
// the same one used to register the project's HTTP API routes.
func (g *Registry) OpenAPICommand(options OpenAPIOptions) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		_ = ctx
		fs := flag.NewFlagSet("openapi", flag.ContinueOnError)
		fs.SetOutput(os.Stderr)
		check := fs.Bool("check", false, "check that the committed OpenAPI file is up to date")
		stdout := fs.Bool("stdout", false, "write OpenAPI JSON directly to stdout")
		quiet := fs.Bool("quiet", false, "suppress status output when writing to a file")
		fs.BoolVar(quiet, "q", false, "suppress status output when writing to a file")

		var pos []string
		rem := args
		for len(rem) > 0 {
			if rem[0] == "--" {
				pos = append(pos, rem[1:]...)
				break
			}
			if !strings.HasPrefix(rem[0], "-") || rem[0] == "-" {
				pos = append(pos, rem[0])
				rem = rem[1:]
				continue
			}
			if err := fs.Parse(rem); err != nil {
				return fmt.Errorf("usage: openapi [FILE|-] [--check] [--stdout] [--quiet|-q]")
			}
			rem = fs.Args()
		}
		if len(pos) > 1 {
			return fmt.Errorf("usage: openapi [FILE|-] [--check] [--stdout] [--quiet|-q]")
		}
		path := "openapi.json"
		if len(pos) == 1 {
			path = pos[0]
		}
		toStdout := *stdout || path == "-"
		if *check && toStdout {
			return fmt.Errorf("usage: openapi [FILE|-] [--check] [--stdout] [--quiet|-q]")
		}
		data, err := g.OpenAPI(options)
		if err != nil {
			return err
		}
		if *check {
			existing, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("OpenAPI check: %s: %w", path, err)
			}
			if bytes.Equal(existing, data) {
				return nil
			}
			oldLines := bytes.Split(existing, []byte("\n"))
			newLines := bytes.Split(data, []byte("\n"))
			line := 1
			for line <= len(oldLines) && line <= len(newLines) && bytes.Equal(oldLines[line-1], newLines[line-1]) {
				line++
			}
			return fmt.Errorf("OpenAPI check: %s is stale (first difference at line %d; committed %d bytes, generated %d bytes); run manage.go openapi %s", path, line, len(existing), len(data), path)
		}
		if toStdout {
			_, err := os.Stdout.Write(data)
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			return err
		}
		if !*quiet {
			_, err = fmt.Fprintf(os.Stdout, "wrote %s\n", path)
			return err
		}
		return nil
	}
}
