package client

import (
	"context"
	"sync"
	"testing"
	"time"
)

// eventually is how long the suite waits for a client to act, and tick how often it looks.
const (
	eventually = 10 * time.Second
	tick       = 5 * time.Millisecond
)

// clock is the time a client keeps, which the suite moves: a wait of the client's ends when the suite
// advances the clock to it.
type clock struct {
	mu       sync.Mutex
	now      time.Time
	sleepers []*sleeper
	waits    []time.Duration
}

type sleeper struct {
	until time.Time
	done  chan struct{}
}

func newClock() *clock { return &clock{now: time.Now()} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Sleep is the client's wait: it is recorded, and ends when the clock reaches it.
func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	s := &sleeper{until: c.now.Add(d), done: make(chan struct{})}
	c.sleepers = append(c.sleepers, s)
	c.waits = append(c.waits, d)
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return nil
	}
}

// Advance moves the clock by d, and ends each wait it reaches.
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	kept := c.sleepers[:0]
	for _, s := range c.sleepers {
		if c.now.Before(s.until) {
			kept = append(kept, s)
			continue
		}
		close(s.done)
	}
	c.sleepers = kept
}

// waited answers the waits the client has asked for, once there are n of them.
func (c *clock) waited(t *testing.T, n int) []time.Duration {
	t.Helper()
	var waits []time.Duration
	await(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		waits = append([]time.Duration(nil), c.waits...)
		return len(waits) >= n
	}, "the client has not waited %d times", n)
	return waits
}

// await waits for ok to be true, and fails the test with msg where it is not by then.
func await(t *testing.T, ok func() bool, msg string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(eventually)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: "+msg, args...)
		}
		time.Sleep(tick)
	}
}
