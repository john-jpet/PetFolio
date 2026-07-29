package store

import (
	"testing"
	"time"
)

func TestCooldownIntervalDisablesOnNonPositive(t *testing.T) {
	// nil is what makes the cooldown clause in the SQL fall away entirely.
	// Returning "0 milliseconds" instead would still compare last_request_at
	// against NOW(), which behaves differently under clock skew.
	if got := cooldownInterval(0); got != nil {
		t.Errorf("cooldownInterval(0) = %v, want nil", got)
	}
	if got := cooldownInterval(-5 * time.Second); got != nil {
		t.Errorf("cooldownInterval(negative) = %v, want nil", got)
	}
	if got := cooldownInterval(10 * time.Second); got != "10000 milliseconds" {
		t.Errorf("cooldownInterval(10s) = %v, want 10000 milliseconds", got)
	}
	// Sub-second cooldowns must survive the conversion rather than truncating
	// to zero, which would silently disable the clause.
	if got := cooldownInterval(250 * time.Millisecond); got != "250 milliseconds" {
		t.Errorf("cooldownInterval(250ms) = %v, want 250 milliseconds", got)
	}
}

func TestUntilNextUTCDay(t *testing.T) {
	cases := []struct {
		name string
		now  time.Time
		want time.Duration
	}{
		{"just after midnight", time.Date(2026, 3, 4, 0, 0, 1, 0, time.UTC), 24*time.Hour - time.Second},
		{"midday", time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC), 12 * time.Hour},
		{"one second to midnight", time.Date(2026, 3, 4, 23, 59, 59, 0, time.UTC), time.Second},
		{"exactly midnight", time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := untilNextUTCDay(tc.now); got != tc.want {
				t.Errorf("untilNextUTCDay(%v) = %v, want %v", tc.now, got, tc.want)
			}
		})
	}
}

// A non-UTC clock must not shift which day the quota belongs to: the SQL keys
// the window on UTC, so the reported reset has to agree.
func TestUntilNextUTCDayIgnoresLocalZone(t *testing.T) {
	kiribati := time.FixedZone("LINT", 14*60*60)
	// 2026-03-04 13:00 UTC, expressed in a zone where it is already the 5th.
	now := time.Date(2026, 3, 5, 3, 0, 0, 0, kiribati)
	if got, want := untilNextUTCDay(now), 11*time.Hour; got != want {
		t.Errorf("untilNextUTCDay = %v, want %v (must follow UTC, not the local date)", got, want)
	}
}
