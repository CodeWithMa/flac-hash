package ratelimit_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/ratelimit"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestChargesCostAndRefillsAtRate(t *testing.T) {
	l := ratelimit.New[string](10, 100, 10)
	if ok, _ := l.Allow("a", 100, t0); !ok {
		t.Fatal("a full bucket refused its burst")
	}
	ok, wait := l.Allow("a", 30, t0)
	if ok || wait != 3*time.Second {
		t.Fatalf("empty bucket: got %v, wait %v; want refused, wait 3s", ok, wait)
	}
	if ok, _ := l.Allow("a", 30, t0.Add(2900*time.Millisecond)); ok {
		t.Fatal("allowed 30 tokens after refilling 29")
	}
	if ok, _ := l.Allow("a", 30, t0.Add(3*time.Second)); !ok {
		t.Fatal("refused 30 tokens after refilling 30")
	}
}

func TestRefillStopsAtBurst(t *testing.T) {
	l := ratelimit.New[string](10, 100, 10)
	l.Allow("a", 1, t0)
	if ok, _ := l.Allow("a", 101, t0.Add(time.Hour)); ok {
		t.Fatal("bucket refilled past its burst")
	}
}

func TestKeysAreIndependent(t *testing.T) {
	l := ratelimit.New[string](1, 5, 10)
	l.Allow("a", 5, t0)
	if ok, _ := l.Allow("b", 5, t0); !ok {
		t.Fatal("charging a drained b's bucket")
	}
}

func TestKeepsAtMostMaxKeys(t *testing.T) {
	l := ratelimit.New[int](1, 5, 3)
	for k := range 1000 {
		l.Allow(k, 1, t0)
	}
	if n := l.Len(); n != 3 {
		t.Fatalf("kept %d buckets, want 3", n)
	}
}

func TestEvictsLeastRecentlyCharged(t *testing.T) {
	l := ratelimit.New[string](1, 5, 2)
	l.Allow("a", 5, t0)
	l.Allow("b", 5, t0)
	l.Allow("a", 0, t0) // a is now the most recent; b is evicted next
	l.Allow("c", 1, t0)
	if ok, _ := l.Allow("a", 1, t0); ok {
		t.Fatal("a was evicted although b was charged less recently")
	}
	if ok, _ := l.Allow("b", 5, t0); !ok {
		t.Fatal("b was not evicted")
	}
}

func TestConcurrentChargesNeverExceedBurst(t *testing.T) {
	l := ratelimit.New[string](1e-9, 1000, 10)
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			for range 100 {
				if ok, _ := l.Allow("a", 1, t0); ok {
					allowed.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if n := allowed.Load(); n != 1000 {
		t.Fatalf("allowed %d charges of 1 from a burst of 1000", n)
	}
}
