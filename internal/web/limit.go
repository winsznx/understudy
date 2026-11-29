package web

import (
	"sync"
	"time"
)

// limiter is a keyed GCRA rate limiter: limit requests per period, with a
// burst of limit. GCRA keeps one timestamp per key, so a limiter keyed by IP
// or session stays small, and expired keys are dropped lazily on use rather
// than by a background goroutine that would need stopping.
type limiter struct {
	interval  time.Duration
	tolerance time.Duration
	now       func() time.Time

	mu        sync.Mutex
	tat       map[string]time.Time
	lastSweep time.Time
}

func newLimiter(limit int, period time.Duration, now func() time.Time) *limiter {
	interval := period / time.Duration(limit)
	return &limiter{
		interval:  interval,
		tolerance: period - interval,
		now:       now,
		tat:       make(map[string]time.Time),
	}
}

// allow reports whether one more request for key fits, and if not, how long
// until it would.
func (l *limiter) allow(key string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)

	tat := l.tat[key]
	if tat.Before(now) {
		tat = now
	}
	if wait := tat.Sub(now) - l.tolerance; wait > 0 {
		return false, wait
	}
	l.tat[key] = tat.Add(l.interval)
	return true, 0
}

func (l *limiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < l.interval+l.tolerance {
		return
	}
	l.lastSweep = now
	for k, tat := range l.tat {
		if !tat.After(now) {
			delete(l.tat, k)
		}
	}
}
