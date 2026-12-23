package relay

import (
	"fmt"
	"testing"
	"time"
)

// Given a 10-per-minute limiter, When the 11th attempt lands inside the
// window, Then it is denied while another IP keeps its own allowance, and
// the same IP is allowed again after 61 seconds refill the window.
func TestRateLimiterWindow(t *testing.T) {
	now := time.Now()
	l := NewRateLimiter(10, 100)
	l.now = func() time.Time { return now }

	for i := range 10 {
		if !l.Allow("1.2.3.4") {
			t.Fatalf("attempt %d denied inside the 10/min window", i+1)
		}
	}
	if l.Allow("1.2.3.4") {
		t.Fatal("11th attempt inside the window allowed")
	}
	// Buckets are per key: another IP has its own allowance.
	if !l.Allow("5.6.7.8") {
		t.Fatal("per-IP isolation broken")
	}
	now = now.Add(61 * time.Second)
	if !l.Allow("1.2.3.4") {
		t.Fatal("window did not refill")
	}
}

// Given 500 distinct source IPs against a 50-entry limiter, When all are
// allowed, Then the entry table stays bounded at maxEntries (memory-DoS
// posture, design §4.4).
func TestRateLimiterBounded(t *testing.T) {
	l := NewRateLimiter(10, 50)
	// A spray of distinct source IPs must not grow the table without
	// bound (memory-DoS posture, design §4.4).
	for i := range 500 {
		l.Allow(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	l.mu.Lock()
	n := len(l.entries)
	l.mu.Unlock()
	if n > 50 {
		t.Fatalf("entries %d exceed maxEntries 50", n)
	}
}

// Given two buckets idle past the ten-minute eviction horizon, When a
// third key is allowed, Then the idle entries are evicted rather than live
// ones, leaving just the fresh key.
func TestRateLimiterEvictsIdleEntries(t *testing.T) {
	now := time.Now()
	l := NewRateLimiter(10, 2)
	l.now = func() time.Time { return now }

	l.Allow("10.0.0.1")
	l.Allow("10.0.0.2")
	// Both buckets idle past the ten-minute eviction horizon: a third key
	// evicts them instead of trimming live entries.
	now = now.Add(11 * time.Minute)
	if !l.Allow("10.0.0.3") {
		t.Fatal("fresh key denied after idle eviction")
	}
	l.mu.Lock()
	_, stale1 := l.entries["10.0.0.1"]
	_, stale2 := l.entries["10.0.0.2"]
	n := len(l.entries)
	l.mu.Unlock()
	if stale1 || stale2 {
		t.Fatal("idle buckets survived eviction")
	}
	if n != 1 {
		t.Fatalf("entries %d, want just the fresh key", n)
	}
}
