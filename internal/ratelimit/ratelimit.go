// Package ratelimit keeps one token bucket per client in memory, for a
// bounded number of clients.
package ratelimit

import (
	"container/list"
	"math"
	"sync"
	"time"
)

// Limiter charges requests against a token bucket per key. A bucket holds at
// most Burst tokens and refills at Rate tokens per second. At most MaxKeys
// buckets are kept; a new key past that evicts the least recently charged
// one, which then starts again from a full bucket. It is safe for concurrent
// use.
type Limiter[K comparable] struct {
	rate, burst float64
	maxKeys     int

	mu      sync.Mutex
	buckets map[K]*list.Element // of *bucket[K]
	lru     list.List           // front is the most recently charged
}

type bucket[K comparable] struct {
	key    K
	tokens float64
	at     time.Time
}

// New returns a Limiter. rate must be positive, and burst at least the
// largest cost a caller will charge, or that charge never succeeds.
func New[K comparable](rate, burst float64, maxKeys int) *Limiter[K] {
	return &Limiter[K]{rate: rate, burst: burst, maxKeys: maxKeys, buckets: make(map[K]*list.Element)}
}

// Allow takes cost tokens from key's bucket at time now. When the bucket
// holds too few, it takes nothing and returns how long until it will hold
// enough.
func (l *Limiter[K]) Allow(key K, cost float64, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.buckets[key]
	if ok {
		l.lru.MoveToFront(e)
	} else {
		if len(l.buckets) >= l.maxKeys {
			oldest := l.lru.Back()
			delete(l.buckets, oldest.Value.(*bucket[K]).key)
			l.lru.Remove(oldest)
		}
		e = l.lru.PushFront(&bucket[K]{key: key, tokens: l.burst, at: now})
		l.buckets[key] = e
	}
	b := e.Value.(*bucket[K])
	if now.After(b.at) {
		b.tokens = min(l.burst, b.tokens+l.rate*now.Sub(b.at).Seconds())
		b.at = now
	}
	if b.tokens >= cost {
		b.tokens -= cost
		return true, 0
	}
	wait := (cost - b.tokens) / l.rate
	return false, time.Duration(math.Ceil(wait * float64(time.Second)))
}

// Len returns the number of buckets kept.
func (l *Limiter[K]) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
