package ratelimit

import (
	"container/list"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
)

var ErrCostAboveBurst = errors.New("the cost exceeds the burst, so no wait makes it affordable")

type WaitError struct {
	Wait time.Duration
}

func (e *WaitError) Error() string { return fmt.Sprintf("rate limited; retry in %v", e.Wait) }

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

func (l *Limiter[K]) Allow(key K, cost float64, now time.Time) error {
	if cost > l.burst {
		return ErrCostAboveBurst
	}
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
		return nil
	}
	wait := (cost - b.tokens) / l.rate
	return &WaitError{time.Duration(math.Ceil(wait * float64(time.Second)))}
}

func (l *Limiter[K]) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
