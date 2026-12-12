package ratelimit

import (
	"container/list"
	"math"
	"sync"
	"time"
)

type Limiter[K comparable] struct {
	rate, burst float64
	maxKeys     int

	mu      sync.Mutex
	buckets map[K]*list.Element
	lru     list.List
}

type bucket[K comparable] struct {
	key    K
	tokens float64
	at     time.Time
}

func New[K comparable](rate, burst float64, maxKeys int) *Limiter[K] {
	return &Limiter[K]{rate: rate, burst: burst, maxKeys: maxKeys, buckets: make(map[K]*list.Element)}
}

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

func (l *Limiter[K]) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
