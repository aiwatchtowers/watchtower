package db

import "testing"

// TestLoadMigrations_NoDuplicateVersions guards a merge of two branches that
// each added migrations from the same free number: every embedded migration
// (SQL and Go) must carry its own goose version within its run — main's, or
// the always-on hub's own (aoh_migrations/, its own version table).
func TestLoadMigrations_NoDuplicateVersions(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	type key struct {
		aoh     bool
		version int64
	}
	seen := map[key]string{}
	for _, m := range migrations {
		k := key{m.aoh, m.version}
		if prev, dup := seen[k]; dup {
			t.Errorf("version %d is used by both %s and %s", m.version, prev, m.file)
		}
		seen[k] = m.file
	}
}
