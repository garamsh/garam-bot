package toolproxy

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// maxLimiters bounds the limiters held at once before the idle ones are dropped.
const maxLimiters = 4096

// limits is one limiter per key, each burst calls with one back every every (LIMIT-1, LIMIT-2). A
// limiter that is full again is dropped once maxLimiters are held, which forgets nothing it holds.
type limits struct {
	burst int
	every time.Duration

	mu       sync.Mutex
	limiters map[string]*rate.Limiter
}

// allow takes one call of key at now, and reports whether it was within the limit.
func (l *limits) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.limiters == nil {
		l.limiters = map[string]*rate.Limiter{}
	}
	limiter, ok := l.limiters[key]
	if !ok {
		if len(l.limiters) >= maxLimiters {
			for k, idle := range l.limiters {
				if idle.TokensAt(now) >= float64(l.burst) {
					delete(l.limiters, k)
				}
			}
		}
		limiter = rate.NewLimiter(rate.Every(l.every), l.burst)
		l.limiters[key] = limiter
	}
	return limiter.AllowN(now, 1)
}

// retryAfter is the whole seconds until one call is given back.
func (l *limits) retryAfter() int {
	return max(1, int((l.every+time.Second-1)/time.Second))
}

// size is how many limiters are held.
func (l *limits) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.limiters)
}
