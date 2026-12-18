package api

import (
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestIPLimiterStopTerminatesSweeper(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	l := newIPLimiterWithConfig(10, 5, 16, 5*time.Millisecond, clock)
	if !l.allow("10.0.0.1:1234") {
		t.Fatal("initial allow should succeed")
	}
	mu.Lock()
	now = now.Add(ipLimiterIdleTTL + time.Minute)
	mu.Unlock()

	// Wait for sweep ticker to remove idle bucket using l.currentTime().
	deadline := time.Now().Add(2 * time.Second)
	for {
		l.mu.Lock()
		n := len(l.buckets)
		l.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected idle bucket sweep to empty map, got %d entries", n)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// stop() is idempotent and cleanly terminates the sweeper goroutine.
	l.stop()
	l.stop()
	select {
	case <-l.done:
	default:
		t.Fatal("expected sweeper done channel to be closed after stop()")
	}
}

func TestIPLimiterCapsBucketsMapSize(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	l := newIPLimiterWithConfig(10, 5, 3, time.Hour, func() time.Time { return now })
	defer l.stop()

	for i := 0; i < 10; i++ {
		now = now.Add(time.Second)
		if !l.allow("192.0.2." + strconv.Itoa(i) + ":9999") {
			t.Fatalf("allow for unique ip %d should succeed", i)
		}
		l.mu.Lock()
		n := len(l.buckets)
		l.mu.Unlock()
		if n > 3 {
			t.Fatalf("buckets size %d exceeded maxBuckets 3", n)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) != 3 {
		t.Fatalf("buckets len = %d, want 3", len(l.buckets))
	}
	// Newest 3 IPs (7, 8, 9) must remain; older entries were evicted.
	for _, wantIP := range []string{"192.0.2.7", "192.0.2.8", "192.0.2.9"} {
		if _, ok := l.buckets[wantIP]; !ok {
			t.Fatalf("expected recent IP %s in buckets, got %v", wantIP, l.buckets)
		}
	}
}

func TestIPLimiterUsesLimiterNowConsistently(t *testing.T) {
	frozen := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	old := limiterNow
	limiterNow = func() time.Time { return frozen }
	t.Cleanup(func() { limiterNow = old })

	l := newIPLimiterWithConfig(1, 1, 10, time.Hour, nil)
	defer l.stop()

	if !l.allow("198.51.100.1:443") {
		t.Fatal("first token must succeed")
	}
	if l.allow("198.51.100.1:443") {
		t.Fatal("second request at frozen clock must be limited")
	}
	l.mu.Lock()
	seen := l.buckets["198.51.100.1"].seen
	l.mu.Unlock()
	if !seen.Equal(frozen) {
		t.Fatalf("b.seen = %v, want frozen limiterNow %v", seen, frozen)
	}

	// Advancing frozen clock refills token cleanly.
	frozen = frozen.Add(2 * time.Second)
	if !l.allow("198.51.100.1:443") {
		t.Fatal("token should refill after advancing limiterNow")
	}
}

func TestServerCloseStopsRegisteredLimiters(t *testing.T) {
	s := taskServer(t)
	if len(s.limiters) < 2 {
		t.Fatalf("expected sendLimiter + route-group limiters registered, got %d", len(s.limiters))
	}
	// Exercise a rate-limited endpoint so middleware is live, then Close idempotently.
	_ = do(t, s, http.MethodPost, "/v1/intake/webhook", `{"source":"ns","external_ref":"e1"}`)
	s.Close()
	s.Close()
	for i, lim := range s.limiters {
		select {
		case <-lim.done:
		default:
			t.Fatalf("limiter %d still running after Server.Close()", i)
		}
	}
}
