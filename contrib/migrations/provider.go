package migrations

import (
	"fmt"
	"strings"
)

// Capabilities versions the supported schema-rendering contract.
// Adding a GORM driver does not extend this contract or framework support.
type Capabilities struct {
	ContractVersion            int
	Provider                   string
	TransactionalDDL           bool
	Operations                 []string
	NonTransactionalOperations []string
}
type RenderOptions struct {
	Changes         []Change
	ConcurrentIndex string
	// Version pins the SQL grammar stored with a migration. Zero selects latest.
	Version int
}
type SchemaSQL struct {
	Up, Down                       string
	Irreversible, NonTransactional bool
}
type SchemaRenderer interface {
	Capabilities() Capabilities
	Render(before, after State, options RenderOptions) (SchemaSQL, error)
}

const CurrentRendererVersion = 2

// PostgreSQLRenderer renders the current contract. Recorded artifacts select
// their own version through RenderOptions.Version.
type PostgreSQLRenderer struct{}

func (PostgreSQLRenderer) Capabilities() Capabilities {
	return Capabilities{ContractVersion: CurrentRendererVersion, Provider: "postgres", TransactionalDDL: true, Operations: []string{"create_table", "create_join_table", "add_column", "add_backfilled_column", "backfill_column", "create_index", "add_unique", "add_foreign_key", "add_check", "add_exclusion", "change_primary_key", "add_identity", "drop_identity", "rename_table", "rename_column", "rename_table_declared", "rename_column_declared", "drop_table", "drop_column", "alter_column", "drop_index", "drop_unique", "drop_foreign_key", "drop_check", "drop_exclusion", "comment_table", "comment_column"}, NonTransactionalOperations: []string{"create_index_concurrently", "drop_index_concurrently"}}
}

// Renderer rejects unsupported providers before any SQL is rendered or executed.
func Renderer(provider string) (SchemaRenderer, error) {
	if provider == "" || provider == "postgres" {
		return PostgreSQLRenderer{}, nil
	}
	if provider == "sqlite" {
		return SQLiteRenderer{}, nil
	}
	return nil, fmt.Errorf("unsupported provider %q", provider)
}
func (PostgreSQLRenderer) Render(before, after State, options RenderOptions) (SchemaSQL, error) {
	version := options.Version
	if version == 0 {
		version = CurrentRendererVersion
	}
	if version < 1 || version > CurrentRendererVersion {
		return SchemaSQL{}, fmt.Errorf("unsupported PostgreSQL renderer version %d", version)
	}
	adjusted, prefix, suffix, lossy, err := declaredVersion(version, before, options.Changes)
	if err != nil {
		return SchemaSQL{}, err
	}
	ops, err := Diff(adjusted, after)
	if err != nil {
		return SchemaSQL{}, err
	}
	up, down, err := renderOperations(version, ops)
	if err != nil {
		return SchemaSQL{}, err
	}
	result := SchemaSQL{Up: strings.TrimSpace(strings.TrimSpace(prefix) + "\n\n" + up), Down: strings.TrimSpace(down + "\n\n" + strings.TrimSpace(suffix)), Irreversible: lossy}
	if lossy {
		result.Down = irreversibleSQL
	}
	if options.ConcurrentIndex != "" {
		if len(options.Changes) > 0 || len(ops) != 1 || ops[0].Kind != "create_index" || ops[0].Index.Constraint || ops[0].Index.Name != options.ConcurrentIndex {
			return SchemaSQL{}, fmt.Errorf("concurrent migration requires exactly one explicitly named added index")
		}
		result.Up = strings.Replace(result.Up, "INDEX ", "INDEX CONCURRENTLY ", 1)
		result.Down = strings.Replace(result.Down, "INDEX ", "INDEX CONCURRENTLY ", 1)
		result.NonTransactional = true
	}
	return result, nil
}

// RenderOperations renders explicit PostgreSQL schema operations. Version zero
// selects the current grammar. Use a recorded version when re-rendering history.
// Operations are applied in order; Down reverses that order. A destructive
// operation without a recoverable inverse receives an executable error marker.
func (PostgreSQLRenderer) RenderOperations(version int, operations []Operation) (SchemaSQL, error) {
	if version == 0 {
		version = CurrentRendererVersion
	}
	if len(operations) > 1 {
		for _, op := range operations {
			if op.Kind == "create_index_concurrently" || op.Kind == "drop_index_concurrently" {
				return SchemaSQL{}, fmt.Errorf("concurrent index operation must be the only operation in a migration")
			}
		}
	}
	up, down, err := renderOperations(version, operations)
	if err != nil {
		return SchemaSQL{}, err
	}
	irreversible := strings.Contains(down, irreversibleSQL)
	if irreversible {
		down = irreversibleSQL
	}
	nonTransactional := len(operations) == 1 && (operations[0].Kind == "create_index_concurrently" || operations[0].Kind == "drop_index_concurrently")
	return SchemaSQL{Up: up, Down: down, Irreversible: irreversible, NonTransactional: nonTransactional}, nil
}

// renderOperations keeps the original grammar available for recorded history.
// A new renderer version must have its own implementation before changing SQL.
func renderOperations(version int, ops []Operation) (string, string, error) {
	for _, op := range ops {
		if err := validateOperation(op); err != nil {
			return "", "", err
		}
	}
	switch version {
	case 1, 2:
		return postgresSQL(ops)
	default:
		return "", "", fmt.Errorf("unsupported PostgreSQL renderer version %d", version)
	}
}

// ValidateServerVersion rejects a PostgreSQL server older than the supported
// floor, PostgreSQL 14. There is no upper bound: newer servers run the same
// SQL, and per-operation feature floors cover what a server can do.
func ValidateServerVersion(versionNum int) error {
	if versionNum < 140000 {
		return fmt.Errorf("PostgreSQL server version %d is older than the supported minimum, PostgreSQL 14", versionNum)
	}
	return nil
}
