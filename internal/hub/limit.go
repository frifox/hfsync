package hub

import (
	"context"
	"sync"
	"time"
)

// Limiter holds all connections together to a number of bytes per second. The
// zero value doesn't limit.
type Limiter struct {
	mu      sync.Mutex
	rate    int64
	next    time.Time     // when what was received so far is paid for
	changed chan struct{} // closed when the rate changes
}

// Set changes the limit, also for downloads that are running. 0 means none.
func (l *Limiter) Set(rate int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changed != nil {
		close(l.changed)
	}
	l.rate, l.next, l.changed = rate, time.Time{}, make(chan struct{})
}

// piece is how much to read at once, at most n: less if that's slow, so that
// the connections take turns often.
func (l *Limiter) piece(n int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rate == 0 {
		return n
	}
	return min(n, max(16<<10, int(min(l.rate/20, int64(n)))))
}

// wait is called after receiving n bytes, and returns when more may follow.
func (l *Limiter) wait(ctx context.Context, n int) error {
	l.mu.Lock()
	if l.rate == 0 {
		l.mu.Unlock()
		return nil
	}
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	l.next = l.next.Add(time.Duration(float64(n) / float64(l.rate) * float64(time.Second)))
	d, changed := l.next.Sub(now), l.changed
	l.mu.Unlock()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-changed:
	case <-t.C:
	}
	return nil
}
