package management

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/fixtures"
)

func (m Manager) fixtureDB() error {
	if m.DB == nil {
		return fmt.Errorf("this command requires a database")
	}
	if err := m.checkDatabase(); err != nil {
		return err
	}
	if m.DB.Dialector.Name() != "postgres" && m.DB.Dialector.Name() != "sqlite" {
		return fmt.Errorf("fixtures require PostgreSQL or SQLite")
	}
	return nil
}

// dumpData implements dumpdata [APP[.MODEL]...] [--output FILE] [--natural] [--exclude APP.MODEL:COL].
func (m Manager) dumpData(ctx context.Context, args []string, out io.Writer) (result error) {
	var labels []string
	output := ""
	opts := fixtures.DumpOptions{ExcludeFields: map[string][]string{}}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--output" || arg == "-o":
			if i+1 >= len(args) || args[i+1] == "" {
				return usage("--output requires a file")
			}
			i++
			output = args[i]
		case strings.HasPrefix(arg, "--output="):
			output = strings.TrimPrefix(arg, "--output=")
			if output == "" {
				return usage("--output requires a file")
			}
		case arg == "--natural":
			opts.NaturalKeys = true
		case arg == "--exclude":
			if i+1 >= len(args) || args[i+1] == "" {
				return usage("--exclude requires APP.MODEL:COLUMN")
			}
			i++
			modelLabel, col, ok := strings.Cut(args[i], ":")
			if !ok || modelLabel == "" || col == "" {
				return usage("--exclude requires APP.MODEL:COLUMN")
			}
			opts.ExcludeFields[modelLabel] = append(opts.ExcludeFields[modelLabel], col)
		case strings.HasPrefix(arg, "--exclude="):
			val := strings.TrimPrefix(arg, "--exclude=")
			modelLabel, col, ok := strings.Cut(val, ":")
			if !ok || modelLabel == "" || col == "" {
				return usage("--exclude requires APP.MODEL:COLUMN")
			}
			opts.ExcludeFields[modelLabel] = append(opts.ExcludeFields[modelLabel], col)
		case strings.HasPrefix(arg, "-"):
			return usage("usage: dumpdata [APP[.MODEL]...] [--output FILE] [--natural] [--exclude APP.MODEL:COLUMN]")
		default:
			labels = append(labels, arg)
		}
	}
	models, err := fixtures.Select(m.App.Models(), labels...)
	if err != nil {
		return UsageError{err}
	}
	if err := m.fixtureDB(); err != nil {
		return err
	}
	if output == "" {
		return fixtures.DumpWithOptions(ctx, m.DB, models, out, opts)
	}
	// Write beside the destination and rename, so a failed dump never
	// replaces an existing fixture with partial data.
	file, err := os.CreateTemp(filepath.Dir(output), ".dumpdata-*.json")
	if err != nil {
		return err
	}
	defer func() {
		if result != nil {
			_ = os.Remove(file.Name())
		}
	}()
	if err := fixtures.DumpWithOptions(ctx, m.DB, models, file, opts); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), output)
}

// loadData implements loaddata [--if-empty] FIXTURE.... A FIXTURE is an existing
// file path or a name in an installed app's Fixtures filesystem (optionally
// APP/NAME). With --if-empty a fixture is skipped when any table it writes
// already has rows, which makes the command safe to repeat for seed data.
func (m Manager) loadData(ctx context.Context, args []string, out io.Writer) error {
	const usageText = "usage: loaddata [--if-empty] FIXTURE..."
	var sources []fixtures.Fixture
	options := fixtures.LoadOptions{}
	for _, arg := range args {
		if arg == "--if-empty" || arg == "-if-empty" {
			options.IfEmpty = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return usage(usageText)
		}
		if info, err := os.Stat(arg); err == nil && info.Mode().IsRegular() {
			data, err := os.ReadFile(arg)
			if err != nil {
				return err
			}
			sources = append(sources, fixtures.Fixture{Name: arg, Data: data})
			continue
		}
		fixture, err := fixtures.Find(m.App.InstalledApps(), arg)
		if err != nil {
			return err
		}
		sources = append(sources, fixture)
	}
	if len(sources) == 0 {
		return usage(usageText)
	}
	if err := m.fixtureDB(); err != nil {
		return err
	}
	result, err := fixtures.LoadFixtures(ctx, m.DB, m.App.Models(), options, sources...)
	if err != nil {
		return err
	}
	for _, skipped := range result.Skipped {
		if _, err := fmt.Fprintf(out, "Skipped %s: %s already has rows\n", skipped.Fixture, skipped.Table); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "Installed %d object(s) from %d fixture(s)\n", result.Objects, len(result.Loaded))
	return err
}
