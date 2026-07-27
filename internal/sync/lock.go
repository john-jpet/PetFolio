// Package sync coordinates repository synchronization: locking, webhook
// intake, debouncing and reconciliation (spec §8.3, §9).
package sync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrLockHeld is returned when another worker holds the repository lock.
var ErrLockHeld = errors.New("repository lock is held by another worker")

// ErrFenced is returned when a worker's fencing token has been superseded.
// A worker that sees this must abandon its work without writing.
var ErrFenced = errors.New("fencing token superseded by a newer worker")

// Lock is an acquired repository lock (spec §9.2).
type Lock struct {
	RepositoryID string
	OwnerID      string
	// FencingToken is strictly increasing across acquisitions. It is what makes
	// an expired worker harmless: its token is lower than the current holder's,
	// so its writes can be rejected rather than silently clobbering newer state
	// (spec §9.2, §36.5).
	FencingToken int64
	AcquiredAt   time.Time
	ExpiresAt    time.Time

	pool *pgxpool.Pool
}

// Locker manages repository locks.
type Locker struct {
	pool *pgxpool.Pool
	ttl  time.Duration
}

// NewLocker constructs a Locker. The TTL bounds how long a crashed worker can
// block progress.
func NewLocker(pool *pgxpool.Pool, ttl time.Duration) *Locker {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	return &Locker{pool: pool, ttl: ttl}
}

// Acquire takes the lock for a repository.
//
// An expired lock is stolen rather than waited on: the previous holder is
// presumed dead, and its now-stale fencing token prevents it from doing damage
// if it wakes up.
func (l *Locker) Acquire(ctx context.Context, repositoryID, ownerID string) (*Lock, error) {
	var lock Lock

	err := l.pool.QueryRow(ctx, `
		INSERT INTO repository_locks (repository_id, owner_id, fencing_token, acquired_at, heartbeat_at, expires_at)
		VALUES ($1::uuid, $2, nextval('repository_fencing_token_seq'), NOW(), NOW(), NOW() + $3::interval)
		ON CONFLICT (repository_id) DO UPDATE SET
			owner_id      = EXCLUDED.owner_id,
			fencing_token = nextval('repository_fencing_token_seq'),
			acquired_at   = NOW(),
			heartbeat_at  = NOW(),
			expires_at    = NOW() + $3::interval
		WHERE repository_locks.expires_at < NOW()
		RETURNING repository_id::text, owner_id, fencing_token, acquired_at, expires_at`,
		repositoryID, ownerID, fmt.Sprintf("%d seconds", int(l.ttl.Seconds())),
	).Scan(&lock.RepositoryID, &lock.OwnerID, &lock.FencingToken, &lock.AcquiredAt, &lock.ExpiresAt)

	if errors.Is(err, pgx.ErrNoRows) {
		// The WHERE clause on DO UPDATE filtered the row out, meaning a live
		// lock exists.
		return nil, ErrLockHeld
	}
	if err != nil {
		return nil, fmt.Errorf("acquiring lock for %s: %w", repositoryID, err)
	}

	lock.pool = l.pool
	return &lock, nil
}

// Heartbeat extends the lock's expiry, proving the worker is alive (spec §9.2).
//
// Returns ErrFenced if the lock has been taken over, which is the signal to
// stop working immediately.
func (lk *Lock) Heartbeat(ctx context.Context, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	tag, err := lk.pool.Exec(ctx, `
		UPDATE repository_locks
		SET heartbeat_at = NOW(), expires_at = NOW() + $3::interval
		WHERE repository_id = $1::uuid AND fencing_token = $2`,
		lk.RepositoryID, lk.FencingToken, fmt.Sprintf("%d seconds", int(ttl.Seconds())))
	if err != nil {
		return fmt.Errorf("heartbeating lock: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrFenced
	}
	lk.ExpiresAt = time.Now().Add(ttl)
	return nil
}

// Valid reports whether this lock is still the current holder.
//
// Call before applying mutations: this is the check that turns the fencing
// token from a number into an actual guarantee.
func (lk *Lock) Valid(ctx context.Context) error {
	var current int64
	err := lk.pool.QueryRow(ctx,
		`SELECT fencing_token FROM repository_locks WHERE repository_id = $1::uuid`,
		lk.RepositoryID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFenced
	}
	if err != nil {
		return fmt.Errorf("checking lock validity: %w", err)
	}
	if current != lk.FencingToken {
		return fmt.Errorf("%w: holder token is %d, ours is %d", ErrFenced, current, lk.FencingToken)
	}
	return nil
}

// Release drops the lock. Scoped to the fencing token so a superseded worker
// cannot release the lock a newer worker now holds.
func (lk *Lock) Release(ctx context.Context) error {
	_, err := lk.pool.Exec(ctx,
		`DELETE FROM repository_locks WHERE repository_id = $1::uuid AND fencing_token = $2`,
		lk.RepositoryID, lk.FencingToken)
	if err != nil {
		return fmt.Errorf("releasing lock: %w", err)
	}
	return nil
}

// KeepAlive heartbeats on an interval until the context is cancelled, and
// reports fencing loss on the returned channel.
func (lk *Lock) KeepAlive(ctx context.Context, interval, ttl time.Duration) <-chan error {
	fenced := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := lk.Heartbeat(ctx, ttl); err != nil {
					select {
					case fenced <- err:
					default:
					}
					return
				}
			}
		}
	}()
	return fenced
}
