package api

import (
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	ipLimiterSweepInterval = 5 * time.Minute
	ipLimiterIdleTTL       = 15 * time.Minute
	maxRateLimitBuckets    = 8192
)

// ipLimiter is a per-IP token bucket with idle eviction and bounded bucket
// capacity: intake endpoints face the internet-ish; a broken or spoofed sender
// must not be able to grind the coordinator or grow buckets unboundedly.
type ipLimiter struct {
	mu         sync.Mutex
	buckets    map[string]*ipBucket
	rps        rate.Limit
	burst      int
	maxBuckets int
	now        func() time.Time
	stopOnce   sync.Once
	stopCh     chan struct{}
	done       chan struct{}
}

type ipBucket struct {
	lim  *rate.Limiter
	seen time.Time
}

// limiterNow supplies the clock the token buckets refill against. Tests
// freeze it so a slow run cannot refill the bucket faster than the test
// drains it, which is what happens under -race on a loaded CI host.
var limiterNow = time.Now

func newIPLimiter(rps float64, burst int) *ipLimiter {
	return newIPLimiterWithConfig(rps, burst, maxRateLimitBuckets, ipLimiterSweepInterval, nil)
}

func newIPLimiterWithConfig(rps float64, burst, maxBuckets int, sweepInterval time.Duration, now func() time.Time) *ipLimiter {
	if maxBuckets <= 0 {
		maxBuckets = maxRateLimitBuckets
	}
	if sweepInterval <= 0 {
		sweepInterval = ipLimiterSweepInterval
	}
	l := &ipLimiter{
		buckets:    map[string]*ipBucket{},
		rps:        rate.Limit(rps),
		burst:      burst,
		maxBuckets: maxBuckets,
		now:        now,
		stopCh:     make(chan struct{}),
		done:       make(chan struct{}),
	}
	go l.sweepLoop(sweepInterval)
	return l
}

func (l *ipLimiter) currentTime() time.Time {
	if l.now != nil {
		return l.now()
	}
	return limiterNow()
}

func (l *ipLimiter) sweepLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	defer close(l.done)
	for {
		select {
		case <-l.stopCh:
			return
		case <-ticker.C:
			l.mu.Lock()
			l.sweepLocked(l.currentTime().Add(-ipLimiterIdleTTL))
			l.mu.Unlock()
		}
	}
}

func (l *ipLimiter) sweepLocked(cutoff time.Time) {
	for ip, b := range l.buckets {
		if b.seen.Before(cutoff) {
			delete(l.buckets, ip)
		}
	}
}

func (l *ipLimiter) evictOldestLocked() {
	var oldestIP string
	var oldestSeen time.Time
	first := true
	for ip, b := range l.buckets {
		if first || b.seen.Before(oldestSeen) {
			oldestIP, oldestSeen, first = ip, b.seen, false
		}
	}
	if !first {
		delete(l.buckets, oldestIP)
	}
}

func (l *ipLimiter) stop() {
	if l == nil {
		return
	}
	l.stopOnce.Do(func() { close(l.stopCh) })
	<-l.done
}

func (l *ipLimiter) allow(remoteAddr string) bool {
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		ip = remoteAddr
	}
	now := l.currentTime()
	l.mu.Lock()
	b, ok := l.buckets[ip]
	if !ok {
		if l.maxBuckets > 0 && len(l.buckets) >= l.maxBuckets {
			l.sweepLocked(now.Add(-ipLimiterIdleTTL))
			for len(l.buckets) >= l.maxBuckets {
				l.evictOldestLocked()
			}
		}
		b = &ipBucket{lim: rate.NewLimiter(l.rps, l.burst)}
		l.buckets[ip] = b
	}
	b.seen = now
	lim := b.lim
	l.mu.Unlock()
	return lim.AllowN(now, 1)
}

// rateLimit guards a route group. 429 with Retry-After on overflow.
func (s *Server) rateLimit(rps float64, burst int) func(http.Handler) http.Handler {
	lim := newIPLimiter(rps, burst)
	s.limiterMu.Lock()
	s.limiters = append(s.limiters, lim)
	s.limiterMu.Unlock()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !lim.allow(r.RemoteAddr) {
				w.Header().Set("Retry-After", "1")
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limited"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
