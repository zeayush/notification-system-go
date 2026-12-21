// Package clock provides injectable wall-clock time for pure logic (breaker,
// retry policy, expiry checks, caches).
//
// Loops use a real time.Ticker and are tested inside testing/synctest bubbles,
// where time is virtual, so the interface has no NewTicker (a deliberate
// deviation from PLAN §24.12).
package clock

import "time"

// Clock tells the time.
type Clock interface {
	Now() time.Time
}

// Real is the system clock.
type Real struct{}

// Now returns time.Now().
func (Real) Now() time.Time { return time.Now() }
