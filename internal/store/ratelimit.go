package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RateLimitPolicy is the allowance applied to one client.
type RateLimitPolicy struct {
	// PerDay is the number of requests allowed in a UTC day. Zero disables the
	// daily quota.
	PerDay int
	// Cooldown is the minimum gap between two accepted requests. Zero disables
	// the cooldown.
	Cooldown time.Duration
}

// RateLimitDecision is the outcome of one attempt to spend a request.
type RateLimitDecision struct {
	Allowed bool
	// Remaining requests in the current day, after this one.
	Remaining int
	// RetryAfter is how long to wait before the next attempt can succeed. Only
	// meaningful when Allowed is false.
	RetryAfter time.Duration
	// Reason distinguishes the two ways a request is refused, so the caller can
	// say which one happened rather than a generic "too many requests".
	Reason string
}

const (
	// RateLimitReasonQuota means the daily allowance is spent.
	RateLimitReasonQuota = "daily_quota_exhausted"
	// RateLimitReasonCooldown means the request came too soon after the last.
	RateLimitReasonCooldown = "cooldown"
)

// AllowChatRequest atomically decides whether one client may ask a question
// now, and records the request if so.
//
// The decision and the increment are a single statement on purpose. Checking
// first and writing second lets two concurrent requests both read a count
// below the limit and both proceed, which is precisely the case a rate limiter
// exists to stop. Here the conditional UPDATE either applies and returns a
// row — the request is spent — or matches nothing and returns none.
func (p *Postgres) AllowChatRequest(ctx context.Context, clientKey string, policy RateLimitPolicy) (RateLimitDecision, error) {
	if clientKey == "" {
		return RateLimitDecision{}, errors.New("rate limiting requires a client key")
	}
	// An unset policy is an open door; make that an explicit no-op rather than
	// a limit of zero that locks everyone out.
	if policy.PerDay <= 0 && policy.Cooldown <= 0 {
		return RateLimitDecision{Allowed: true, Remaining: -1}, nil
	}

	var count int
	err := p.Pool.QueryRow(ctx, `
		INSERT INTO chat_rate_limits AS rl (client_key, window_day, request_count, last_request_at)
		VALUES ($1, (NOW() AT TIME ZONE 'utc')::date, 1, NOW())
		ON CONFLICT (client_key) DO UPDATE
		SET request_count = CASE
				WHEN rl.window_day <> (NOW() AT TIME ZONE 'utc')::date THEN 1
				ELSE rl.request_count + 1
			END,
			window_day      = (NOW() AT TIME ZONE 'utc')::date,
			last_request_at = NOW()
		WHERE
			-- A new UTC day resets both the quota and the cooldown.
			rl.window_day <> (NOW() AT TIME ZONE 'utc')::date
			OR (
				($2 <= 0 OR rl.request_count < $2)
				AND ($3::interval IS NULL OR rl.last_request_at <= NOW() - $3::interval)
			)
		RETURNING request_count`,
		clientKey, policy.PerDay, cooldownInterval(policy.Cooldown),
	).Scan(&count)

	if err == nil {
		remaining := -1
		if policy.PerDay > 0 {
			remaining = policy.PerDay - count
			if remaining < 0 {
				remaining = 0
			}
		}
		return RateLimitDecision{Allowed: true, Remaining: remaining}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return RateLimitDecision{}, fmt.Errorf("checking chat rate limit: %w", err)
	}

	// Refused. Read the row back to report which limit bit and for how long.
	return p.describeRefusal(ctx, clientKey, policy)
}

func (p *Postgres) describeRefusal(ctx context.Context, clientKey string, policy RateLimitPolicy) (RateLimitDecision, error) {
	var used int
	var last time.Time
	var sameDay bool
	err := p.Pool.QueryRow(ctx, `
		SELECT request_count, last_request_at,
		       window_day = (NOW() AT TIME ZONE 'utc')::date
		FROM chat_rate_limits WHERE client_key = $1`, clientKey).Scan(&used, &last, &sameDay)
	if err != nil {
		// The row vanished between the two statements, or the day rolled over.
		// Refusing without detail beats reporting a limit we cannot substantiate.
		return RateLimitDecision{Allowed: false, Reason: RateLimitReasonCooldown,
			RetryAfter: policy.Cooldown}, nil
	}

	if sameDay && policy.PerDay > 0 && used >= policy.PerDay {
		return RateLimitDecision{
			Allowed:    false,
			Remaining:  0,
			Reason:     RateLimitReasonQuota,
			RetryAfter: untilNextUTCDay(time.Now()),
		}, nil
	}

	remaining := -1
	if policy.PerDay > 0 {
		remaining = policy.PerDay - used
		if remaining < 0 {
			remaining = 0
		}
	}
	wait := policy.Cooldown - time.Since(last)
	if wait < 0 {
		wait = 0
	}
	return RateLimitDecision{
		Allowed: false, Remaining: remaining,
		Reason: RateLimitReasonCooldown, RetryAfter: wait,
	}, nil
}

// cooldownInterval renders a duration for Postgres, or NULL to disable the
// cooldown clause entirely.
func cooldownInterval(d time.Duration) any {
	if d <= 0 {
		return nil
	}
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

// untilNextUTCDay is how long until the daily quota resets.
func untilNextUTCDay(now time.Time) time.Duration {
	utc := now.UTC()
	next := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
	return next.Sub(utc)
}
