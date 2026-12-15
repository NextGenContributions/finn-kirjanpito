package auth

import (
	"strings"
	"sync"
	"time"
)

// Default rate-limiting settings: 5 failed attempts per 15 minutes per IP+email.
const (
	DefaultMaxLoginAttempts = 5
	DefaultLoginWindow      = 15 * time.Minute
)

// RateLimiter tracks failed login attempts within a sliding time window keyed by IP and email.
type RateLimiter struct {
	mu          sync.Mutex
	maxAttempts int
	window      time.Duration
	now         func() time.Time
	attempts    map[string][]time.Time
}

// NewRateLimiter constructs a RateLimiter with the given max attempts and sliding window.
func NewRateLimiter(maxAttempts int, window time.Duration) *RateLimiter {
	return NewRateLimiterWithClock(maxAttempts, window, func() time.Time {
		return time.Now().UTC()
	})
}

// NewRateLimiterWithClock constructs a RateLimiter with an injectable clock for testing.
func NewRateLimiterWithClock(maxAttempts int, window time.Duration, now func() time.Time) *RateLimiter {
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxLoginAttempts
	}
	if window <= 0 {
		window = DefaultLoginWindow
	}
	return &RateLimiter{
		maxAttempts: maxAttempts,
		window:      window,
		now:         now,
		attempts:    make(map[string][]time.Time),
	}
}

// Allow reports whether another login attempt for (ip, email) is permitted right now.
func (r *RateLimiter) Allow(ip, email string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := rateKey(ip, email)
	cutoff := r.now().Add(-r.window)
	valid := pruneBefore(r.attempts[key], cutoff)
	if len(valid) == 0 {
		delete(r.attempts, key)
		return true
	}
	r.attempts[key] = valid
	return len(valid) < r.maxAttempts
}

// RecordFailure records a failed login attempt for (ip, email).
func (r *RateLimiter) RecordFailure(ip, email string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	cutoff := now.Add(-r.window)
	key := rateKey(ip, email)
	valid := pruneBefore(r.attempts[key], cutoff)
	valid = append(valid, now)
	r.attempts[key] = valid
}

// Reset clears recorded failures for (ip, email) after a successful login.
func (r *RateLimiter) Reset(ip, email string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.attempts, rateKey(ip, email))
}

func rateKey(ip, email string) string {
	return strings.TrimSpace(ip) + "|" + NormalizeEmail(email)
}

func pruneBefore(times []time.Time, cutoff time.Time) []time.Time {
	if len(times) == 0 {
		return nil
	}
	n := 0
	for _, t := range times {
		if t.After(cutoff) {
			times[n] = t
			n++
		}
	}
	return times[:n]
}
