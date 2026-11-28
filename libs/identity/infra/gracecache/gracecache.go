// Package gracecache is the in-process, memory-only RefreshGraceCache of
// ADR-0005. It holds plaintext refresh tokens for a few seconds and never
// writes them anywhere.
package gracecache

import (
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// DefaultMaxEntries bounds the cache. One entry is one rotation of the last
// grace window, so the bound only bites under a refresh flood; then the entry
// closest to expiry goes first and its late parallel request answers 409
// concurrent_refresh, which the client retries.
const DefaultMaxEntries = 10_000

type entry struct {
	session   application.SessionTokens
	expiresAt time.Time
}

// Cache is a bounded map of rotated token id to the session it rotated into.
// It is safe for concurrent use.
type Cache struct {
	mu         sync.Mutex
	maxEntries int
	entries    map[uuid.UUID]entry
	// earliest is no later than the soonest expiry held (zero when empty), so
	// pruning scans the map only once something may have expired.
	earliest time.Time
}

// New returns a cache that holds at most maxEntries entries; a value below 1
// selects DefaultMaxEntries.
func New(maxEntries int) *Cache {
	if maxEntries < 1 {
		maxEntries = DefaultMaxEntries
	}
	return &Cache{maxEntries: maxEntries, entries: make(map[uuid.UUID]entry)}
}

// Put keeps s until expiresAt. It first drops every entry expired by now, so
// a plaintext token does not outlive its window; when the cache is still full
// it drops the entry that expires soonest.
func (c *Cache) Put(rotatedTokenID uuid.UUID, s application.SessionTokens, expiresAt, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneExpired(now)
	if _, ok := c.entries[rotatedTokenID]; !ok && len(c.entries) >= c.maxEntries {
		c.dropSoonest()
	}
	c.entries[rotatedTokenID] = entry{session: s, expiresAt: expiresAt}
	if c.earliest.IsZero() || expiresAt.Before(c.earliest) {
		c.earliest = expiresAt
	}
}

// Get returns the entry while now is not after its expiry. It first drops
// every entry expired by now.
func (c *Cache) Get(rotatedTokenID uuid.UUID, now time.Time) (application.SessionTokens, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneExpired(now)
	e, ok := c.entries[rotatedTokenID]
	if !ok {
		return application.SessionTokens{}, false
	}
	return e.session, true
}

// Evict drops the entry.
func (c *Cache) Evict(rotatedTokenID uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, rotatedTokenID)
}

// Len is the number of entries held, expired or not.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// pruneExpired drops the entries that expired by now. It runs with mu held.
func (c *Cache) pruneExpired(now time.Time) {
	if c.earliest.IsZero() || !now.After(c.earliest) {
		return
	}
	c.earliest = time.Time{}
	for id, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, id)
			continue
		}
		if c.earliest.IsZero() || e.expiresAt.Before(c.earliest) {
			c.earliest = e.expiresAt
		}
	}
}

// dropSoonest drops the entry that expires soonest. It runs with mu held.
func (c *Cache) dropSoonest() {
	var soonest uuid.UUID
	var soonestAt time.Time
	for id, e := range c.entries {
		if soonestAt.IsZero() || e.expiresAt.Before(soonestAt) {
			soonest, soonestAt = id, e.expiresAt
		}
	}
	delete(c.entries, soonest)
}

var _ application.RefreshGraceCache = (*Cache)(nil)
