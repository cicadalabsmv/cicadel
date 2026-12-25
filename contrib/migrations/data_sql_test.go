package migrations

import "testing"

func TestDataSQLTransactionBoundary(t *testing.T) {
	for _, s := range []string{"COMMIT;", "UPDATE t SET v=1; COMMIT;", "/* comment */ BEGIN;", "UPDATE t SET v='a'; -- comment\nROLLBACK;", "CREATE TABLE t(id int)", "SELECT 'unterminated"} {
		if err := validateDataSQL(s); err == nil {
			t.Fatal("accepted", s)
		}
	}
	for _, s := range []string{"UPDATE t SET v='COMMIT;';", "SELECT $$ ; COMMIT; $$;", "/* nested /* ; */ comment */ SELECT 1;", "UPDATE t SET v='can''t'; SELECT 1;"} {
		if err := validateDataSQL(s); err != nil {
			t.Fatal(s, err)
		}
	}
}
