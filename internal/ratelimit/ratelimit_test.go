package ratelimit_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/ratelimit"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestChargesCostAndRefillsAtRate(t *testing.T) {
	l := ratelimit.New[string](10, 100, 10)
	if err := l.Allow("a", 100, t0); err != nil {
		t.Fatalf("a full bucket refused its burst: %v", err)
	}
	var wait *ratelimit.WaitError
	if err := l.Allow("a", 30, t0); !errors.As(err, &wait) || wait.Wait != 3*time.Second {
		t.Fatalf("empty bucket: error = %v; want a wait of 3s", err)
	}
	if err := l.Allow("a", 30, t0.Add(2900*time.Millisecond)); err == nil {
		t.Fatal("allowed 30 tokens after refilling 29")
	}
	if err := l.Allow("a", 30, t0.Add(3*time.Second)); err != nil {
		t.Fatalf("refused 30 tokens after refilling 30: %v", err)
	}
}

func TestRefillStopsAtBurst(t *testing.T) {
	l := ratelimit.New[string](10, 100, 10)
	_ = l.Allow("a", 1, t0)
	later := t0.Add(time.Hour)
	if err := l.Allow("a", 100, later); err != nil {
		t.Fatalf("a refilled bucket refused its burst: %v", err)
	}
	if err := l.Allow("a", 1, later); err == nil {
		t.Fatal("bucket refilled past its burst")
	}
}

func TestCostAboveBurstIsNeverAllowed(t *testing.T) {
	l := ratelimit.New[string](10, 100, 10)
	if err := l.Allow("a", 101, t0.Add(time.Hour)); !errors.Is(err, ratelimit.ErrCostAboveBurst) {
		t.Fatalf("charging 101 from a burst of 100: error = %v, want ErrCostAboveBurst", err)
	}
}

func TestKeysAreIndependent(t *testing.T) {
	l := ratelimit.New[string](1, 5, 10)
	_ = l.Allow("a", 5, t0)
	if err := l.Allow("b", 5, t0); err != nil {
		t.Fatal("charging a drained b's bucket")
	}
}

func TestKeepsAtMostMaxKeys(t *testing.T) {
	l := ratelimit.New[int](1, 5, 3)
	for k := range 1000 {
		_ = l.Allow(k, 1, t0)
	}
	if n := l.Len(); n != 3 {
		t.Fatalf("kept %d buckets, want 3", n)
	}
}

func TestEvictsLeastRecentlyCharged(t *testing.T) {
	l := ratelimit.New[string](1, 5, 2)
	_ = l.Allow("a", 5, t0)
	_ = l.Allow("b", 5, t0)
	_ = l.Allow("a", 0, t0)
	_ = l.Allow("c", 1, t0)
	if err := l.Allow("a", 1, t0); err == nil {
		t.Fatal("a was evicted although b was charged less recently")
	}
	if err := l.Allow("b", 5, t0); err != nil {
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
				if l.Allow("a", 1, t0) == nil {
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
