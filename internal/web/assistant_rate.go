package web

import (
	"sync"
	"time"
)

type assistantRateLimiter struct {
	mu       sync.Mutex
	attempts map[int64][]time.Time
}

func newAssistantRateLimiter() *assistantRateLimiter {
	return &assistantRateLimiter{attempts: make(map[int64][]time.Time)}
}

func (l *assistantRateLimiter) allow(userID int64, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-5 * time.Minute)
	for id, times := range l.attempts {
		n := 0
		for _, t := range times {
			if t.After(cutoff) {
				times[n] = t
				n++
			}
		}
		if n == 0 {
			delete(l.attempts, id)
		} else {
			l.attempts[id] = times[:n]
		}
	}
	if len(l.attempts[userID]) >= 20 {
		return false
	}
	l.attempts[userID] = append(l.attempts[userID], now)
	return true
}
