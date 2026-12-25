package migrations

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// Change records deliberate intent that cannot safely be inferred from structs.
// SQL expressions are trusted authored SQL, never request input. Changes execute
// in declaration order before inferred additive operations.
type Change struct {
	After        *State   `json:"after,omitempty"`
	Kind         string   `json:"kind"`
	Table        string   `json:"table,omitempty"`
	Name         string   `json:"name,omitempty"`
	To           string   `json:"to,omitempty"`
	Column       *Column  `json:"column,omitempty"`
	Using        string   `json:"using,omitempty"`
	ReverseUsing string   `json:"reverse_using,omitempty"`
	Backfill     string   `json:"backfill,omitempty"`
	PrimaryKey   []string `json:"primary_key,omitempty"`
	Up           string   `json:"up,omitempty"`
	Down         string   `json:"down,omitempty"`
	// Reason is mandatory for removals and conversions: reviewable acknowledgement
	// that lost data cannot be reconstructed by schema reversal.
	Reason string `json:"reason,omitempty"`
}

const irreversibleSQL = "DO $$ BEGIN RAISE EXCEPTION 'Irreversible migration: restore a backup or write a forward repair; schema reversal cannot recover lost data'; END $$;"

func declared(before State, changes []Change) (State, string, string, bool, error) {
	return declaredVersion(1, before, changes)
}

func declaredVersion(version int, before State, changes []Change) (State, string, string, bool, error) {
	data, _ := json.Marshal(before)
	var state State
	_ = json.Unmarshal(data, &state)
	var up, down []string
	lossy := false
	fail := func(err error) (State, string, string, bool, error) { return State{}, "", "", false, err }
	for _, c := range changes {
		for _, expr := range []string{c.Using, c.ReverseUsing, c.Backfill} {
			if strings.ContainsAny(expr, ";\x00") {
				return fail(fmt.Errorf("conversion/backfill must be a single SQL expression without semicolons"))
			}
		}
		var u, d string
		if c.Kind == "data" || c.Kind == "schema" {
			if strings.TrimSpace(c.Up) == "" {
				return fail(fmt.Errorf("data migration requires Up SQL"))
			}
			if strings.Contains(c.Up, "-- +goose") || strings.Contains(c.Down, "-- +goose") {
				return fail(fmt.Errorf("embedded Goose directives are forbidden"))
			}
			if c.Kind == "schema" {
				if c.After == nil || c.Reason == "" {
					return fail(fmt.Errorf("schema SQL requires After state and reason"))
				}
				if err := c.After.validate(); err != nil {
					return fail(err)
				}
				data, err := json.Marshal(c.After)
				if err != nil {
					return fail(err)
				}
				if err = json.Unmarshal(data, &state); err != nil {
					return fail(err)
				}
			}
			if err := validateAuthoredSQL(c.Up, c.Kind == "schema"); err != nil {
				return fail(err)
			}
			if err := validateAuthoredSQL(c.Down, c.Kind == "schema"); err != nil {
				return fail(err)
			}
			u = c.Up
			d = c.Down
			if d == "" {
				lossy = true
			}
		} else {
			ti := -1
			for i := range state.Tables {
				if state.Tables[i].Name == c.Table {
					ti = i
					break
				}
			}
			if ti < 0 {
				return fail(fmt.Errorf("%s: unknown table %s", c.Kind, c.Table))
			}
			table := &state.Tables[ti]
			switch c.Kind {
			case "change_primary_key":
				var e error
				u, d, e = renderOperations(version, []Operation{{Kind: c.Kind, Table: c.Table, PrimaryKey: c.PrimaryKey, Backfill: c.Backfill, Column: c.Column, SourceState: &state}})
				if e != nil {
					return fail(e)
				}
			case "drop_exclusion":
				found := false
				for i, e := range table.Exclusions {
					if e.Name == c.Name {
						var renderErr error
						u, d, renderErr = renderOperations(version, []Operation{{Kind: "drop_exclusion", Table: c.Table, Exclusion: &e}})
						if renderErr != nil {
							return fail(renderErr)
						}
						table.Exclusions = append(table.Exclusions[:i], table.Exclusions[i+1:]...)
						found = true
						break
					}
				}
				if !found {
					return fail(fmt.Errorf("unknown exclusion %s", c.Name))
				}
			case "add_column":
				if c.Column == nil || c.Column.Name != c.Name {
					return fail(fmt.Errorf("add_column requires a matching full target Column"))
				}
				if c.Backfill == "" {
					return fail(fmt.Errorf("add_column declaration requires a Backfill expression; ordinary additions are inferred"))
				}
				for _, col := range table.Columns {
					if col.Name == c.Name {
						return fail(fmt.Errorf("column already exists: %s.%s", c.Table, c.Name))
					}
				}
				next := *c.Column
				if next.Primary || next.Identity || next.Serial {
					return fail(fmt.Errorf("add_column cannot introduce a primary or identity column; use an explicit schema migration"))
				}
				if _, err := columnSQL(next); err != nil {
					return fail(err)
				}
				var renderErr error
				u, d, renderErr = renderOperations(version, []Operation{{Kind: "add_backfilled_column", Table: c.Table, Column: &next, Backfill: c.Backfill}})
				if renderErr != nil {
					return fail(renderErr)
				}
				table.Columns = append(table.Columns, next)
				lossy = true
			case "rename_table":
				if err := validIdentifier(c.To); err != nil {
					return fail(err)
				}
				for _, t := range state.Tables {
					if t.Name == c.To {
						return fail(fmt.Errorf("rename target exists: %s", c.To))
					}
				}
				var sequences []string
				for _, col := range table.Columns {
					if col.Identity || col.Serial {
						sequences = append(sequences, col.Name)
					}
				}
				var renderErr error
				u, d, renderErr = renderOperations(version, []Operation{{Kind: "rename_table_declared", Table: c.Table, To: c.To, RenameSequences: sequences}})
				if renderErr != nil {
					return fail(renderErr)
				}
				table.Name = c.To
				for i := range state.Tables {
					for j := range state.Tables[i].ForeignKeys {
						fk := &state.Tables[i].ForeignKeys[j]
						if fk.Table == c.Table {
							fk.Table = c.To
						}
					}
				}
			case "drop_table":
				if c.Reason == "" {
					return fail(fmt.Errorf("drop_table requires a data-loss reason"))
				}
				var renderErr error
				u, d, renderErr = renderOperations(version, []Operation{{Kind: "drop_table", Table: c.Table, Reason: c.Reason}})
				if renderErr != nil {
					return fail(renderErr)
				}
				lossy = true
				state.Tables = append(state.Tables[:ti], state.Tables[ti+1:]...)
			case "drop_check":
				found := false
				for i, check := range table.Checks {
					if check.Name == c.Name {
						var renderErr error
						u, d, renderErr = renderOperations(version, []Operation{{Kind: "drop_check", Table: c.Table, Check: &check}})
						if renderErr != nil {
							return fail(renderErr)
						}
						table.Checks = append(table.Checks[:i], table.Checks[i+1:]...)
						found = true
						break
					}
				}
				if !found {
					return fail(fmt.Errorf("unknown check %s", c.Name))
				}
			case "drop_index":
				found := false
				for i, idx := range table.Indexes {
					if idx.Name == c.Name {
						var renderErr error
						u, d, renderErr = renderOperations(version, []Operation{{Kind: "drop_index", Table: c.Table, Index: &idx}})
						if renderErr != nil {
							return fail(renderErr)
						}
						table.Indexes = append(table.Indexes[:i], table.Indexes[i+1:]...)
						found = true
						break
					}
				}
				if !found {
					return fail(fmt.Errorf("unknown index %s", c.Name))
				}
			case "drop_foreign_key":
				found := false
				for i, fk := range table.ForeignKeys {
					if fk.Name == c.Name {
						var renderErr error
						u, d, renderErr = renderOperations(version, []Operation{{Kind: "drop_foreign_key", Table: c.Table, ForeignKey: &fk}})
						if renderErr != nil {
							return fail(renderErr)
						}
						table.ForeignKeys = append(table.ForeignKeys[:i], table.ForeignKeys[i+1:]...)
						found = true
						break
					}
				}
				if !found {
					return fail(fmt.Errorf("unknown foreign key %s", c.Name))
				}
			case "rename_column", "drop_column", "alter_column":
				ci := -1
				for i, col := range table.Columns {
					if col.Name == c.Name {
						ci = i
						break
					}
				}
				if ci < 0 {
					return fail(fmt.Errorf("unknown column %s.%s", c.Table, c.Name))
				}
				old := table.Columns[ci]
				switch c.Kind {
				case "rename_column":
					if err := validIdentifier(c.To); err != nil {
						return fail(err)
					}
					for _, col := range table.Columns {
						if col.Name == c.To {
							return fail(fmt.Errorf("rename target exists: %s", c.To))
						}
					}
					// PostgreSQL rewrites stored predicates, but recorded authored text cannot follow.
					for _, idx := range table.Indexes {
						if indexMentions(idx, c.Name) {
							return fail(fmt.Errorf("drop partial index %s explicitly before renaming its predicate column", idx.Name))
						}
					}
					for _, e := range table.Exclusions {
						if exclusionMentions(e, c.Name) {
							return fail(fmt.Errorf("drop exclusion %s explicitly before renaming its column", e.Name))
						}
					}
					var sequences []string
					if old.Identity || old.Serial {
						sequences = append(sequences, c.Name)
					}
					var renderErr error
					u, d, renderErr = renderOperations(version, []Operation{{Kind: "rename_column_declared", Table: c.Table, Name: c.Name, To: c.To, RenameSequences: sequences}})
					if renderErr != nil {
						return fail(renderErr)
					}
					table.Columns[ci].Name = c.To
					for i := range table.Indexes {
						for j := range table.Indexes[i].Columns {
							if table.Indexes[i].Columns[j] == c.Name {
								table.Indexes[i].Columns[j] = c.To
							}
						}
					}
					for i := range state.Tables {
						for j := range state.Tables[i].ForeignKeys {
							fk := &state.Tables[i].ForeignKeys[j]
							if state.Tables[i].Name == c.Table && fk.Column == c.Name {
								fk.Column = c.To
							}
							for k := range fk.Columns {
								if state.Tables[i].Name == c.Table && fk.Columns[k] == c.Name {
									fk.Columns[k] = c.To
								}
							}
							for k := range fk.References {
								if fk.Table == c.Table && fk.References[k] == c.Name {
									fk.References[k] = c.To
								}
							}
							if fk.Table == c.Table && fk.Reference == c.Name {
								fk.Reference = c.To
							}
						}
					}
				case "drop_column":
					if c.Reason == "" {
						return fail(fmt.Errorf("drop_column requires a data-loss reason"))
					}
					if old.Primary {
						return fail(fmt.Errorf("dropping a primary key requires an explicit schema migration"))
					}
					// PostgreSQL implicitly drops dependent local indexes; reject that hidden change.
					for _, idx := range table.Indexes {
						for _, name := range idx.Columns {
							if name == c.Name {
								return fail(fmt.Errorf("drop index %s explicitly before its column", idx.Name))
							}
						}
						if indexMentions(idx, c.Name) {
							return fail(fmt.Errorf("drop partial index %s explicitly before its predicate column", idx.Name))
						}
					}
					for _, e := range table.Exclusions {
						if exclusionMentions(e, c.Name) {
							return fail(fmt.Errorf("drop exclusion %s explicitly before its column", e.Name))
						}
					}
					var renderErr error
					u, d, renderErr = renderOperations(version, []Operation{{Kind: "drop_column", Table: c.Table, Column: &old, Reason: c.Reason}})
					if renderErr != nil {
						return fail(renderErr)
					}
					lossy = true
					table.Columns = append(table.Columns[:ci], table.Columns[ci+1:]...)
				case "alter_column":
					if c.Column == nil || c.Column.Name != c.Name {
						return fail(fmt.Errorf("alter_column requires matching full target Column"))
					}
					next := *c.Column
					if reflect.DeepEqual(old, next) {
						return fail(fmt.Errorf("empty column alteration"))
					}
					if old.Primary != next.Primary || old.Identity != next.Identity || old.Serial != next.Serial {
						return fail(fmt.Errorf("primary/identity alterations require an explicit schema migration"))
					}
					if _, err := columnSQL(next); err != nil {
						return fail(err)
					}
					conversion := old.Type != next.Type || old.Size != next.Size || !reflect.DeepEqual(old.Custom, next.Custom)
					if old.Serial && conversion {
						return fail(fmt.Errorf("serial type changes require an explicit schema migration"))
					}
					if conversion && (c.Using == "" || c.Reason == "") {
						return fail(fmt.Errorf("type conversion requires Using expression and reason"))
					}
					if !old.NotNull && next.NotNull && c.Backfill == "" {
						return fail(fmt.Errorf("NOT NULL transition requires explicit Backfill expression"))
					}
					if c.Backfill != "" {
						var renderErr error
						u, _, renderErr = renderOperations(version, []Operation{{Kind: "backfill_column", Table: c.Table, Name: c.Name, Backfill: c.Backfill}})
						if renderErr != nil {
							return fail(renderErr)
						}
						u += "\n"
						lossy = true
					}
					alterUp, alterDown, renderErr := renderOperations(version, []Operation{{Kind: "alter_column", Table: c.Table, Before: &old, Column: &next, Using: c.Using, ReverseUsing: c.ReverseUsing}})
					if renderErr != nil {
						return fail(renderErr)
					}
					u += alterUp
					d = alterDown
					if conversion && c.ReverseUsing == "" {
						lossy = true
					}
					table.Columns[ci] = next
				}
			default:
				return fail(fmt.Errorf("unsupported declaration %q", c.Kind))
			}
		}
		if strings.Contains(u, "-- +goose") || strings.Contains(d, "-- +goose") {
			return fail(fmt.Errorf("embedded Goose directives are forbidden"))
		}
		up = append(up, u)
		down = append([]string{d}, down...)
	}
	if err := state.validate(); err != nil {
		return fail(err)
	}
	if lossy {
		return state, strings.Join(up, "\n\n"), irreversibleSQL, true, nil
	}
	return state, strings.Join(up, "\n\n"), strings.Join(down, "\n\n"), false, nil
}
