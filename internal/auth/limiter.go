package auth

import (
	"sync"
	"time"
)

// Limiter throttles failed logins per client IP (design §10): after
// MaxFailures failures within Window, the IP is locked out. Each lockout
// doubles the previous one, up to MaxLockout. A successful login clears the
// IP's record. State is in memory, so a restart clears it.
type Limiter struct {
	MaxFailures int
	Window      time.Duration
	BaseLockout time.Duration
	MaxLockout  time.Duration
	Now         func() time.Time

	mu      sync.Mutex
	clients map[string]*client
}

type client struct {
	failures    []time.Time // within Window
	lockouts    int         // consecutive lockouts so far
	lockedUntil time.Time
	lastSeen    time.Time
}

// NewLimiter returns a limiter with the design's policy: 5 failures per 15
// minutes, then a 15-minute lockout that doubles each time, capped at 4 hours.
func NewLimiter() *Limiter {
	return &Limiter{
		MaxFailures: 5,
		Window:      15 * time.Minute,
		BaseLockout: 15 * time.Minute,
		MaxLockout:  4 * time.Hour,
		Now:         time.Now,
	}
}

// Allow reports whether ip may attempt a login now, and if not, how long
// until it may.
func (l *Limiter) Allow(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	c := l.clients[ip]
	if c == nil || !now.Before(c.lockedUntil) {
		return true, 0
	}
	return false, c.lockedUntil.Sub(now)
}

// Failure records a failed login from ip.
func (l *Limiter) Failure(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	l.prune(now)
	if l.clients == nil {
		l.clients = map[string]*client{}
	}
	c := l.clients[ip]
	if c == nil {
		c = &client{}
		l.clients[ip] = c
	}
	c.lastSeen = now

	recent := c.failures[:0]
	for _, t := range c.failures {
		if now.Sub(t) < l.Window {
			recent = append(recent, t)
		}
	}
	c.failures = append(recent, now)

	if len(c.failures) >= l.MaxFailures {
		lockout := l.BaseLockout << c.lockouts
		if lockout > l.MaxLockout || lockout <= 0 {
			lockout = l.MaxLockout
		}
		c.lockedUntil = now.Add(lockout)
		c.lockouts++
		c.failures = nil
	}
}

// Success clears ip's record.
func (l *Limiter) Success(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.clients, ip)
}

// prune drops records that can no longer affect anything, so the map can't
// grow without bound. Records are kept for a day after their last activity
// so repeat offenders keep their doubled lockout.
func (l *Limiter) prune(now time.Time) {
	for ip, c := range l.clients {
		if now.After(c.lockedUntil) && now.Sub(c.lastSeen) > 24*time.Hour {
			delete(l.clients, ip)
		}
	}
}
