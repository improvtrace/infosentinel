package page

import (
	"strings"
	"sync"
	"time"
)

// ReachabilityTTL is how long a host is paused after a read failure.
const ReachabilityTTL = 24 * time.Hour

// Reachability records the hosts that failed to read: a host is not read again during
// the validity period after its failure.
// Records live only in process memory and are cleared on restart. Both a nil pointer and
// an uninitialized zero value are usable; the latter works with the default validity
// period and is initialized on first use.
type Reachability struct {
	mu   sync.Mutex
	ttl  time.Duration
	now  func() time.Time
	down map[string]time.Time // host (lowercase) → time of failure
}

// NewReachability creates a reachability cache.
func NewReachability() *Reachability {
	return &Reachability{ttl: ReachabilityTTL, now: time.Now, down: map[string]time.Time{}}
}

// Remaining returns how long the host remains paused; it returns 0 when the host is not
// paused or the pause has expired, and removes expired entries along the way.
func (c *Reachability) Remaining(host string) time.Duration {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.init()

	host = strings.ToLower(host)
	failedAt, ok := c.down[host]
	if !ok {
		return 0
	}
	remaining := c.ttl - c.now().Sub(failedAt)
	if remaining <= 0 {
		delete(c.down, host)
		return 0
	}
	return remaining
}

// MarkFailed records a read failure for the host and pauses reading from this moment.
func (c *Reachability) MarkFailed(host string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.init()
	c.down[strings.ToLower(host)] = c.now()
}

// init fills in the fields missing from the zero value; the caller must already hold the lock.
func (c *Reachability) init() {
	if c.ttl <= 0 {
		c.ttl = ReachabilityTTL
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.down == nil {
		c.down = map[string]time.Time{}
	}
}
