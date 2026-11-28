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
}

// New returns a cache that holds at most maxEntries entries; a value below 1
// selects DefaultMaxEntries.
func New(maxEntries int) *Cache {
	if maxEntries < 1 {
		maxEntries = DefaultMaxEntries
	}
	return &Cache{maxEntries: maxEntries, entries: make(map[uuid.UUID]entry)}
}

// Put keeps s until expiresAt. When the cache is full it first drops the
// entries that expired by now, then the entry that expires soonest.
func (c *Cache) Put(rotatedTokenID uuid.UUID, s application.SessionTokens, expiresAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[rotatedTokenID]; !ok && len(c.entries) >= c.maxEntries {
		c.makeRoom(time.Now())
	}
	c.entries[rotatedTokenID] = entry{session: s, expiresAt: expiresAt}
}

// Get returns the entry while now is not after its expiry, and drops it once
// it has expired.
func (c *Cache) Get(rotatedTokenID uuid.UUID, now time.Time) (application.SessionTokens, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[rotatedTokenID]
	if !ok {
		return application.SessionTokens{}, false
	}
	if now.After(e.expiresAt) {
		delete(c.entries, rotatedTokenID)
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

// makeRoom runs with mu held.
func (c *Cache) makeRoom(now time.Time) {
	var soonest uuid.UUID
	var soonestAt time.Time
	for id, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, id)
			continue
		}
		if soonestAt.IsZero() || e.expiresAt.Before(soonestAt) {
			soonest, soonestAt = id, e.expiresAt
		}
	}
	if len(c.entries) >= c.maxEntries {
		delete(c.entries, soonest)
	}
}

var _ application.RefreshGraceCache = (*Cache)(nil)
