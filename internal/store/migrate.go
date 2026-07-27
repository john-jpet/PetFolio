package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// migration is one versioned, forward-only schema change.
type migration struct {
	version int
	name    string
	sql     string
}

// Migrate applies any migrations not yet recorded in schema_migrations.
//
// Each migration runs inside its own transaction together with its bookkeeping
// insert, so a failure leaves neither a half-applied schema nor a false record
// of success. Applied migrations are checksummed; editing a file that has
// already run is treated as an error rather than silently ignored.
func (p *Postgres) Migrate(ctx context.Context) error {
	if _, err := p.Pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version     INTEGER PRIMARY KEY,
			name        TEXT        NOT NULL,
			checksum    TEXT        NOT NULL,
			applied_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`); err != nil {
		return fmt.Errorf("creating schema_migrations: %w", err)
	}

	migrations, err := loadMigrations()
	if err != nil {
		return err
	}

	applied, err := p.appliedMigrations(ctx)
	if err != nil {
		return err
	}

	pending := 0
	for _, m := range migrations {
		sum := checksum(m.sql)

		if prior, ok := applied[m.version]; ok {
			if prior != sum {
				return fmt.Errorf(
					"migration %03d_%s was modified after being applied (recorded checksum %s, file checksum %s); "+
						"migrations are immutable — add a new one instead",
					m.version, m.name, prior[:12], sum[:12])
			}
			continue
		}

		if err := p.applyOne(ctx, m, sum); err != nil {
			return err
		}
		slog.Info("applied migration", "version", m.version, "name", m.name)
		pending++
	}

	if pending == 0 {
		slog.Debug("database schema up to date", "migrations", len(migrations))
	}
	return nil
}

func (p *Postgres) applyOne(ctx context.Context, m migration, sum string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin migration %03d: %w", m.version, err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op once committed

	if _, err := tx.Exec(ctx, m.sql); err != nil {
		return fmt.Errorf("applying migration %03d_%s: %w", m.version, m.name, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
		m.version, m.name, sum); err != nil {
		return fmt.Errorf("recording migration %03d_%s: %w", m.version, m.name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing migration %03d_%s: %w", m.version, m.name, err)
	}
	return nil
}

func (p *Postgres) appliedMigrations(ctx context.Context) (map[int]string, error) {
	rows, err := p.Pool.Query(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("reading schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := make(map[int]string)
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, fmt.Errorf("scanning schema_migrations: %w", err)
		}
		applied[v] = sum
	}
	return applied, rows.Err()
}

// loadMigrations reads embedded migrations, expecting NNN_name.sql filenames.
func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("reading embedded migrations: %w", err)
	}

	var out []migration
	seen := make(map[int]string)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), ".sql")
		prefix, name, found := strings.Cut(base, "_")
		if !found {
			return nil, fmt.Errorf("migration %q must be named NNN_name.sql", e.Name())
		}
		version, err := strconv.Atoi(prefix)
		if err != nil {
			return nil, fmt.Errorf("migration %q has a non-numeric version prefix: %w", e.Name(), err)
		}
		if dup, ok := seen[version]; ok {
			return nil, fmt.Errorf("duplicate migration version %d: %q and %q", version, dup, e.Name())
		}
		seen[version] = e.Name()

		body, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, fmt.Errorf("reading migration %q: %w", e.Name(), err)
		}
		out = append(out, migration{version: version, name: name, sql: string(body)})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func checksum(s string) string {
	// Normalize line endings so a CRLF checkout doesn't look like an edit.
	sum := sha256.Sum256([]byte(strings.ReplaceAll(s, "\r\n", "\n")))
	return hex.EncodeToString(sum[:])
}
