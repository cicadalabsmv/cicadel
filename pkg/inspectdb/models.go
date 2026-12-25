package inspectdb

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// ModelReport summarizes one registered Cicadel model and, optionally, its live
// PostgreSQL table status.
type ModelReport struct {
	App         string        `json:"app"`
	Name        string        `json:"name"`
	Table       string        `json:"table"`
	GoType      string        `json:"go_type"`
	PrimaryKeys []string      `json:"primary_keys"`
	Columns     []ModelColumn `json:"columns"`
	Indexes     []string      `json:"indexes,omitempty"`
	Live        *LiveStatus   `json:"live,omitempty"`
}

// ModelColumn describes one GORM-mapped column on a registered model.
type ModelColumn struct {
	Field    string `json:"field"`
	Column   string `json:"column"`
	GoType   string `json:"go_type"`
	DataType string `json:"data_type"`
	Primary  bool   `json:"primary,omitempty"`
	NotNull  bool   `json:"not_null,omitempty"`
}

// LiveStatus compares a registered model's declared columns against a live
// PostgreSQL schema without mutating the database.
type LiveStatus struct {
	Schema         string   `json:"schema"`
	TableExists    bool     `json:"table_exists"`
	MissingColumns []string `json:"missing_columns,omitempty"`
	ExtraColumns   []string `json:"extra_columns,omitempty"`
}

// InspectModels inspects registered Go models using GORM schema parsing. When
// liveDB is non-nil, it also checks each model's table and columns against the
// named PostgreSQL schema (defaulting to "public") in read-only mode.
func InspectModels(ctx context.Context, models []cicadel.RegisteredModel, liveDB *gorm.DB, schemaName string) ([]ModelReport, error) {
	if liveDB != nil {
		if liveDB.Dialector.Name() != "postgres" {
			return nil, fmt.Errorf("inspectdb: unsupported database provider %q; Cicadel supports PostgreSQL only", liveDB.Dialector.Name())
		}
		if strings.TrimSpace(schemaName) == "" {
			schemaName = "public"
		}
		if !schemaNamePattern.MatchString(schemaName) {
			return nil, fmt.Errorf("inspectdb: invalid PostgreSQL schema name %q", schemaName)
		}
	}

	var liveTables map[string]map[string]bool
	if liveDB != nil {
		s, err := Inspect(ctx, liveDB, Config{Schema: schemaName, IncludeInternal: true})
		if err != nil {
			return nil, err
		}
		liveTables = make(map[string]map[string]bool, len(s.Tables))
		for _, t := range s.Tables {
			cols := make(map[string]bool, len(t.Columns))
			for _, c := range t.Columns {
				cols[c.Name] = true
			}
			liveTables[t.Name] = cols
		}
	}

	cache := &sync.Map{}
	namer := schema.NamingStrategy{}
	reports := make([]ModelReport, 0, len(models))

	for _, m := range models {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		value := reflect.New(m.Type).Interface()
		sc, err := schema.Parse(value, cache, namer)
		if err != nil {
			return nil, fmt.Errorf("inspectdb: parse model %s.%s: %w", m.App, m.Name, err)
		}
		if sc.Table != m.Table {
			return nil, fmt.Errorf("inspectdb: model %s.%s declares table %q but GORM maps %q", m.App, m.Name, m.Table, sc.Table)
		}

		rep := ModelReport{
			App:    m.App,
			Name:   m.Name,
			Table:  m.Table,
			GoType: m.Type.PkgPath() + "." + m.Type.Name(),
		}
		for _, pk := range sc.PrimaryFields {
			rep.PrimaryKeys = append(rep.PrimaryKeys, pk.DBName)
		}

		declaredCols := map[string]bool{}
		for _, f := range sc.Fields {
			if f.DBName == "" || f.IgnoreMigration {
				continue
			}
			declaredCols[f.DBName] = true
			dt := string(f.DataType)
			if custom := f.TagSettings["TYPE"]; custom != "" {
				dt = custom
			}
			rep.Columns = append(rep.Columns, ModelColumn{
				Field:    f.Name,
				Column:   f.DBName,
				GoType:   f.FieldType.String(),
				DataType: dt,
				Primary:  f.PrimaryKey,
				NotNull:  f.NotNull || f.PrimaryKey,
			})
		}

		for _, idx := range sc.ParseIndexes() {
			rep.Indexes = append(rep.Indexes, idx.Name)
		}
		slices.Sort(rep.Indexes)

		if liveTables != nil {
			live := &LiveStatus{Schema: schemaName}
			if actualCols, ok := liveTables[m.Table]; ok {
				live.TableExists = true
				for col := range declaredCols {
					if !actualCols[col] {
						live.MissingColumns = append(live.MissingColumns, col)
					}
				}
				for col := range actualCols {
					if !declaredCols[col] {
						live.ExtraColumns = append(live.ExtraColumns, col)
					}
				}
				slices.Sort(live.MissingColumns)
				slices.Sort(live.ExtraColumns)
			}
			rep.Live = live
		}

		reports = append(reports, rep)
	}
	return reports, nil
}
