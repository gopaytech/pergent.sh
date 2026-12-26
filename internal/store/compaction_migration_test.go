package store

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// 0073 only adds columns, and each NOT NULL one has a default, so the previous
// release still inserts and reads on the migrated database. This runs without
// a database.
func TestCompactionMigrationOnlyAdds(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("migrations/0073_compaction.sql")
	if err != nil {
		t.Fatal(err)
	}
	var sql strings.Builder
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			sql.WriteString(line + "\n")
		}
	}
	add := regexp.MustCompile(`(?i)^ALTER TABLE \w+ ADD COLUMN [^,]+$`)
	var adds int
	for _, stmt := range strings.Split(sql.String(), ";") {
		if stmt = strings.TrimSpace(stmt); stmt == "" {
			continue
		}
		adds++
		if !add.MatchString(stmt) {
			t.Errorf("migration 0073 may only add columns: %s", stmt)
		}
		if strings.Contains(stmt, "NOT NULL") && !strings.Contains(stmt, "DEFAULT") {
			t.Errorf("a NOT NULL column needs a default: %s", stmt)
		}
	}
	if adds != 4 {
		t.Errorf("migration 0073 adds %d columns, want 4", adds)
	}
}
