package store

import (
	"strings"
	"testing"
)

// The embedded migrations must parse and be well-ordered. This runs without a
// database, so a malformed filename fails fast in CI rather than at boot.
func TestLoadMigrations(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if len(migrations) == 0 {
		t.Fatal("no migrations found — the embed directive is likely broken")
	}

	seen := make(map[int]bool)
	prev := -1
	for _, m := range migrations {
		if seen[m.version] {
			t.Errorf("duplicate migration version %d", m.version)
		}
		seen[m.version] = true

		if m.version <= prev {
			t.Errorf("migrations out of order: %d came after %d", m.version, prev)
		}
		prev = m.version

		if strings.TrimSpace(m.sql) == "" {
			t.Errorf("migration %03d_%s is empty", m.version, m.name)
		}
		if m.name == "" {
			t.Errorf("migration %03d has an empty name", m.version)
		}
	}
}

// Migration 001 is the schema the rest of the system is written against.
// If a table is dropped from it, that should break here and not at first query.
func TestInitMigrationDefinesExpectedTables(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}

	var initSQL string
	for _, m := range migrations {
		if m.version == 1 {
			initSQL = m.sql
			break
		}
	}
	if initSQL == "" {
		t.Fatal("migration 001 not found")
	}

	for _, table := range []string{
		"repositories",       // §26.1
		"sync_jobs",          // §26.2
		"webhook_deliveries", // §26.3
		"repository_locks",   // §9.2
		"search_documents",   // §19.2
	} {
		if !strings.Contains(initSQL, "CREATE TABLE "+table) {
			t.Errorf("migration 001 is missing CREATE TABLE %s", table)
		}
	}

	// The unique partial index is what actually enforces "one active worker per
	// repository" (spec §9.2, acceptance criterion 9) — not application logic.
	if !strings.Contains(initSQL, "sync_jobs_one_active_per_repo_idx") {
		t.Error("migration 001 must enforce one active sync job per repository")
	}
	// delivery_id as PK is what makes duplicate webhooks a no-op (§28.1).
	if !strings.Contains(initSQL, "delivery_id   TEXT PRIMARY KEY") {
		t.Error("webhook_deliveries must key on delivery_id to dedupe replays")
	}
}

func TestChecksumIgnoresLineEndings(t *testing.T) {
	// A CRLF checkout must not look like a modified migration, or every
	// Windows clone would fail the immutability guard on startup.
	lf := "CREATE TABLE t (id INT);\nSELECT 1;\n"
	crlf := "CREATE TABLE t (id INT);\r\nSELECT 1;\r\n"
	if checksum(lf) != checksum(crlf) {
		t.Error("checksum must normalize CRLF to LF")
	}
}

func TestChecksumDetectsRealChanges(t *testing.T) {
	if checksum("CREATE TABLE a (id INT);") == checksum("CREATE TABLE b (id INT);") {
		t.Error("checksum must differ for different SQL")
	}
}
