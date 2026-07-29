package store

import (
	"context"
	"os"
	"testing"
	"time"
)

// The limiter's real behaviour lives in one conditional UPSERT, so it can only
// be verified against a real Postgres. Set PETFOLIO_TEST_POSTGRES_DSN to run
// these; without it they skip, keeping the default `go test ./...` hermetic.
func testPool(t *testing.T) *Postgres {
	t.Helper()
	dsn := os.Getenv("PETFOLIO_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set PETFOLIO_TEST_POSTGRES_DSN to run rate limiter integration tests")
	}
	pg, err := OpenPostgres(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connecting to test postgres: %v", err)
	}
	t.Cleanup(func() { pg.Close() })
	if err := pg.Migrate(context.Background()); err != nil {
		t.Fatalf("migrating test postgres: %v", err)
	}
	return pg
}

// freshKey isolates each test from the others' rows without truncating a table
// a developer may be sharing with a running instance.
func freshKey(t *testing.T) string {
	t.Helper()
	return "test-" + t.Name() + "-" + time.Now().Format("150405.000000000")
}

func TestAllowChatRequestEnforcesDailyQuota(t *testing.T) {
	pg := testPool(t)
	ctx := context.Background()
	key := freshKey(t)
	policy := RateLimitPolicy{PerDay: 3} // no cooldown: quota only

	for i := 1; i <= 3; i++ {
		d, err := pg.AllowChatRequest(ctx, key, policy)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if !d.Allowed {
			t.Fatalf("request %d was refused, want allowed", i)
		}
		if want := 3 - i; d.Remaining != want {
			t.Errorf("request %d: remaining = %d, want %d", i, d.Remaining, want)
		}
	}

	d, err := pg.AllowChatRequest(ctx, key, policy)
	if err != nil {
		t.Fatalf("fourth request: %v", err)
	}
	if d.Allowed {
		t.Fatal("fourth request was allowed, want refused")
	}
	if d.Reason != RateLimitReasonQuota {
		t.Errorf("reason = %q, want %q", d.Reason, RateLimitReasonQuota)
	}
	if d.Remaining != 0 {
		t.Errorf("remaining = %d, want 0", d.Remaining)
	}
	if d.RetryAfter <= 0 || d.RetryAfter > 24*time.Hour {
		t.Errorf("retry after = %v, want a wait until the next UTC day", d.RetryAfter)
	}
}

// A refused request must not count against the quota, or a client hammering
// the endpoint could never recover.
func TestRefusedRequestsDoNotConsumeQuota(t *testing.T) {
	pg := testPool(t)
	ctx := context.Background()
	key := freshKey(t)
	policy := RateLimitPolicy{PerDay: 1, Cooldown: time.Hour}

	if d, err := pg.AllowChatRequest(ctx, key, policy); err != nil || !d.Allowed {
		t.Fatalf("first request: allowed=%v err=%v", d.Allowed, err)
	}
	for i := 0; i < 5; i++ {
		if d, _ := pg.AllowChatRequest(ctx, key, policy); d.Allowed {
			t.Fatalf("refused request %d was allowed", i)
		}
	}

	var count int
	if err := pg.Pool.QueryRow(ctx,
		`SELECT request_count FROM chat_rate_limits WHERE client_key = $1`, key).Scan(&count); err != nil {
		t.Fatalf("reading stored count: %v", err)
	}
	if count != 1 {
		t.Errorf("stored request_count = %d, want 1 — refusals must not increment", count)
	}
}

func TestAllowChatRequestEnforcesCooldown(t *testing.T) {
	pg := testPool(t)
	ctx := context.Background()
	key := freshKey(t)
	policy := RateLimitPolicy{PerDay: 100, Cooldown: 700 * time.Millisecond}

	if d, err := pg.AllowChatRequest(ctx, key, policy); err != nil || !d.Allowed {
		t.Fatalf("first request: allowed=%v err=%v", d.Allowed, err)
	}

	d, err := pg.AllowChatRequest(ctx, key, policy)
	if err != nil {
		t.Fatalf("immediate second request: %v", err)
	}
	if d.Allowed {
		t.Fatal("second request inside the cooldown was allowed")
	}
	if d.Reason != RateLimitReasonCooldown {
		t.Errorf("reason = %q, want %q", d.Reason, RateLimitReasonCooldown)
	}
	if d.RetryAfter <= 0 || d.RetryAfter > policy.Cooldown {
		t.Errorf("retry after = %v, want within (0, %v]", d.RetryAfter, policy.Cooldown)
	}

	time.Sleep(policy.Cooldown + 100*time.Millisecond)
	if d, err := pg.AllowChatRequest(ctx, key, policy); err != nil || !d.Allowed {
		t.Fatalf("request after the cooldown: allowed=%v err=%v", d.Allowed, err)
	}
}

// Clients must not share an allowance.
func TestRateLimitIsPerClient(t *testing.T) {
	pg := testPool(t)
	ctx := context.Background()
	policy := RateLimitPolicy{PerDay: 1}
	a, b := freshKey(t)+"-a", freshKey(t)+"-b"

	if d, _ := pg.AllowChatRequest(ctx, a, policy); !d.Allowed {
		t.Fatal("client a's first request was refused")
	}
	if d, _ := pg.AllowChatRequest(ctx, a, policy); d.Allowed {
		t.Fatal("client a's second request was allowed")
	}
	if d, _ := pg.AllowChatRequest(ctx, b, policy); !d.Allowed {
		t.Fatal("client b was refused because of client a's usage")
	}
}

// The whole point of doing this in one statement: concurrent requests must not
// both observe a count below the limit and both proceed.
func TestConcurrentRequestsCannotExceedQuota(t *testing.T) {
	pg := testPool(t)
	ctx := context.Background()
	key := freshKey(t)
	const quota = 5
	policy := RateLimitPolicy{PerDay: quota} // no cooldown, so only the quota binds

	const attempts = 40
	results := make(chan bool, attempts)
	start := make(chan struct{})
	for i := 0; i < attempts; i++ {
		go func() {
			<-start // release them together to maximise contention
			d, err := pg.AllowChatRequest(ctx, key, policy)
			results <- err == nil && d.Allowed
		}()
	}
	close(start)

	allowed := 0
	for i := 0; i < attempts; i++ {
		if <-results {
			allowed++
		}
	}
	if allowed != quota {
		t.Errorf("%d of %d concurrent requests were allowed, want exactly %d",
			allowed, attempts, quota)
	}
}

func TestZeroPolicyDisablesLimiting(t *testing.T) {
	pg := testPool(t)
	ctx := context.Background()
	key := freshKey(t)

	for i := 0; i < 3; i++ {
		d, err := pg.AllowChatRequest(ctx, key, RateLimitPolicy{})
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if !d.Allowed {
			t.Fatalf("request %d refused under an empty policy", i)
		}
	}
}
