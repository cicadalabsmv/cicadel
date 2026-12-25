// Package querygen optionally generates type-safe GORM queries from authored models.
// It never generates model structs, inspects a database or performs migrations.
package querygen

import (
	"context"
	"fmt"
	"github.com/cicadalabsmv/cicadel"
	"go/token"
	"gorm.io/gen"
	"gorm.io/gorm/schema"
	"reflect"
	"sort"
	"sync"
	"unicode"
	"unicode/utf8"
)

type Config struct {
	// Apps supplies app-owned model declarations. It is mutually exclusive with Models.
	Apps            []cicadel.App
	Models          []any
	OutputDirectory string
}

func Generate(c Config) (err error) {
	// Resolve the catalog before creating output; invalid ownership or table drift
	// must never leave seemingly usable generated queries behind.
	if len(c.Apps) > 0 {
		if len(c.Models) > 0 {
			return fmt.Errorf("Apps and Models are mutually exclusive")
		}
		catalog, e := cicadel.ModelRegistry(c.Apps)
		if e != nil {
			return e
		}
		for _, model := range catalog {
			value := reflect.New(model.Type).Interface()
			parsed, e := schema.Parse(value, &sync.Map{}, schema.NamingStrategy{})
			if e != nil {
				return fmt.Errorf("model %s:%s: %w", model.App, model.Name, e)
			}
			if parsed.Table != model.Table {
				return fmt.Errorf("model %s:%s: declared table %q differs from GORM table %q", model.App, model.Name, model.Table, parsed.Table)
			}
			c.Models = append(c.Models, reflect.Zero(model.Type).Interface())
		}
	}
	if c.OutputDirectory == "" || len(c.Models) == 0 {
		return fmt.Errorf("output directory and authored models are required")
	}
	models := append([]any(nil), c.Models...)
	seen := map[string]bool{}
	for _, m := range models {
		if m == nil {
			return fmt.Errorf("nil model")
		}
		typ := reflect.TypeOf(m)
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || typ.PkgPath() == "" || typ.PkgPath() == "main" || typ.Name() == "" {
			return fmt.Errorf("model must be an importable named struct: %T", m)
		}
		first, _ := utf8.DecodeRuneInString(typ.Name())
		if !token.IsIdentifier(typ.Name()) || !unicode.IsUpper(first) {
			return fmt.Errorf("query model must be an exported, non-generic named struct: %T", m)
		}
		if seen[typ.Name()] {
			return fmt.Errorf("duplicate query model name %s", typ.Name())
		}
		seen[typ.Name()] = true
	}
	sort.Slice(models, func(i, j int) bool { return reflect.TypeOf(models[i]).String() < reflect.TypeOf(models[j]).String() })
	// GEN exposes Execute failures as panics. Convert them into command errors.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("GORM GEN: %v", p)
		}
	}()
	g := gen.NewGenerator(gen.Config{OutPath: c.OutputDirectory, Mode: gen.WithQueryInterface})
	g.ApplyBasic(models...)
	g.Execute()
	return nil
}
func New(c Config) cicadel.App {
	c.Models = append([]any(nil), c.Models...)
	c.Apps = append([]cicadel.App(nil), c.Apps...)
	for i := range c.Apps {
		c.Apps[i].Models = append([]cicadel.Model(nil), c.Apps[i].Models...)
	}
	return cicadel.App{Name: "querygen", Manifest: &cicadel.Manifest{Module: modulePath, Version: moduleVersion(), API: cicadel.AppAPIVersion}, BuildCommands: map[string]cicadel.Command{"generate": func(ctx context.Context, args []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(args) != 0 {
			return fmt.Errorf("usage: querygen:generate")
		}
		return Generate(c)
	}}}
}
