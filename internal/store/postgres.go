// Package store holds the datastore connections.
//
// PetFolio is deliberately split across two stores (spec §25):
// Postgres owns operational state — the repository registry, sync jobs,
// webhook deliveries, search documents and embeddings — while Neo4j owns
// the engineering knowledge graph.
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Postgres wraps the connection pool for operational state.
type Postgres struct {
	Pool *pgxpool.Pool
}

// OpenPostgres dials Postgres and verifies the connection is usable.
func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parsing POSTGRES_DSN: %w", err)
	}
	cfg.MaxConns = 10
	cfg.MaxConnLifetime = time.Hour
	cfg.HealthCheckPeriod = time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("creating postgres pool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging postgres (is `docker compose up -d` running?): %w", err)
	}
	return &Postgres{Pool: pool}, nil
}

// Ping reports whether Postgres is currently reachable.
func (p *Postgres) Ping(ctx context.Context) error {
	return p.Pool.Ping(ctx)
}

// Close releases the pool.
func (p *Postgres) Close() {
	if p.Pool != nil {
		p.Pool.Close()
	}
}
