package web

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// loginLimiter bounds sign-in attempts per key (an IP, or a lowercased
// username) so password guessing can neither brute-force an account nor
// burn bcrypt CPU on the shared box. Each key gets a token bucket: burst attempts
// at once, then one more per interval. Every attempt spends a token, a
// successful one included.
//
// Cloudflare's edge rule on POST /login (10 per 10 seconds per IP) only
// stops floods; this is what makes guessing slow.
type loginLimiter struct {
	mu      sync.Mutex
	entries map[string]*limiterEntry
	limit   rate.Limit
	burst   int
	idleTTL time.Duration
	maxKeys int
	nowFn   func() time.Time
}

type limiterEntry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

func newLoginLimiter(every time.Duration, burst int) *loginLimiter {
	return &loginLimiter{
		entries: make(map[string]*limiterEntry),
		limit:   rate.Every(every),
		burst:   burst,
		idleTTL: 15 * time.Minute,
		maxKeys: 4096,
		nowFn:   time.Now,
	}
}

func (l *loginLimiter) allow(key string) bool {
	if l == nil || key == "" {
		return true
	}
	now := l.nowFn()

	l.mu.Lock()
	defer l.mu.Unlock()

	if e, ok := l.entries[key]; ok {
		e.lastSeen = now
		return e.limiter.AllowN(now, 1)
	}

	if len(l.entries) >= l.maxKeys {
		l.pruneLocked(now)
	}
	if len(l.entries) >= l.maxKeys {
		// Still full of active keys, which is a distributed flood: refuse
		// rather than let the map grow without bound.
		return false
	}

	e := &limiterEntry{limiter: rate.NewLimiter(l.limit, l.burst), lastSeen: now}
	l.entries[key] = e
	return e.limiter.AllowN(now, 1)
}

func (l *loginLimiter) pruneLocked(now time.Time) {
	cutoff := now.Add(-l.idleTTL)
	for k, e := range l.entries {
		if e.lastSeen.Before(cutoff) {
			delete(l.entries, k)
		}
	}
}

// clientIP is the caller's address for rate limiting. Production sits behind
// the Cloudflare tunnel with no host port published, so nothing reaches the
// server except through Cloudflare, and CF-Connecting-IP carries the
// browser's address. Locally it falls back to RemoteAddr.
func clientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
		return cf
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
