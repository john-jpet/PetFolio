package store

import (
	"context"
	"fmt"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// Neo4j wraps the graph driver. It is the structural source of truth for
// engineering entities and their relationships (spec §25.2).
type Neo4j struct {
	Driver neo4j.DriverWithContext
}

// OpenNeo4j dials Neo4j and verifies connectivity and credentials.
func OpenNeo4j(ctx context.Context, uri, user, password string) (*Neo4j, error) {
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(user, password, ""))
	if err != nil {
		return nil, fmt.Errorf("creating neo4j driver: %w", err)
	}

	verifyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := driver.VerifyConnectivity(verifyCtx); err != nil {
		_ = driver.Close(ctx)
		return nil, fmt.Errorf("connecting to neo4j at %s (is `docker compose up -d` running?): %w", uri, err)
	}
	return &Neo4j{Driver: driver}, nil
}

// Ping reports whether Neo4j is currently reachable.
func (n *Neo4j) Ping(ctx context.Context) error {
	return n.Driver.VerifyConnectivity(ctx)
}

// Session opens a read-write session bound to the default database.
//
// Reserved for the indexing path. Anything serving a user request should use
// ReadSession instead.
func (n *Neo4j) Session(ctx context.Context) neo4j.SessionWithContext {
	return n.Driver.NewSession(ctx, neo4j.SessionConfig{
		AccessMode: neo4j.AccessModeWrite,
	})
}

// ReadSession opens a session that cannot write.
//
// The access mode is enforced by Neo4j, not by convention: a write inside a
// read session is rejected server-side with a Neo.ClientError.Statement error,
// including from an auto-commit query that never goes through ExecuteRead. That
// makes it the guarantee behind the query paths a user's question reaches —
// asking a question must never mutate the graph it is asking about (spec
// §22.3). In a cluster it also routes to a follower rather than the leader.
func (n *Neo4j) ReadSession(ctx context.Context) neo4j.SessionWithContext {
	return n.Driver.NewSession(ctx, neo4j.SessionConfig{
		AccessMode: neo4j.AccessModeRead,
	})
}

// Close shuts down the driver.
func (n *Neo4j) Close(ctx context.Context) error {
	if n.Driver == nil {
		return nil
	}
	return n.Driver.Close(ctx)
}
