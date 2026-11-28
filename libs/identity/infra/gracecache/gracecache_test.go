package gracecache_test

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/gracecache"
)

// Fake values. None is a real token.
const (
	fixtureSessionID = "fixture-session"
	graceWindow      = 10 * time.Second
	smallCapacity    = 2
	concurrentPuts   = 64
)

// now is the fixed instant of every test: the cache reads no clock.
var now = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func session(id string) application.SessionTokens {
	return application.SessionTokens{SessionID: id}
}

func TestCache_GetUntilTheEndOfTheWindow(t *testing.T) {
	t.Parallel()
	c := gracecache.New(0)
	id := uuid.New()
	expiresAt := now.Add(graceWindow)
	c.Put(id, session(fixtureSessionID), expiresAt, now)

	if got, ok := c.Get(id, expiresAt); !ok || got.SessionID != fixtureSessionID {
		t.Fatalf("Get at the end of the window = %v, %v; want the entry", got, ok)
	}
	if _, ok := c.Get(id, expiresAt.Add(time.Nanosecond)); ok {
		t.Fatal("Get after the window found the entry")
	}
	if n := c.Len(); n != 0 {
		t.Errorf("expired entry kept: Len = %d", n)
	}
}

func TestCache_Evict(t *testing.T) {
	t.Parallel()
	c := gracecache.New(0)
	id := uuid.New()
	c.Put(id, session(fixtureSessionID), now.Add(graceWindow), now)
	c.Evict(id)
	if _, ok := c.Get(id, now); ok {
		t.Fatal("evicted entry found")
	}
}

func TestCache_IsBounded(t *testing.T) {
	t.Parallel()
	c := gracecache.New(smallCapacity)
	soonest, later, newest := uuid.New(), uuid.New(), uuid.New()
	c.Put(soonest, session("soonest"), now.Add(graceWindow), now)
	c.Put(later, session("later"), now.Add(graceWindow+time.Second), now)
	c.Put(newest, session("newest"), now.Add(graceWindow+2*time.Second), now)

	if n := c.Len(); n != smallCapacity {
		t.Fatalf("Len = %d, want %d", n, smallCapacity)
	}
	if _, ok := c.Get(soonest, now); ok {
		t.Error("the entry closest to expiry should have made room")
	}
	for _, id := range []uuid.UUID{later, newest} {
		if _, ok := c.Get(id, now); !ok {
			t.Errorf("entry %s dropped", id)
		}
	}
}

func TestCache_FullCacheDropsExpiredEntriesFirst(t *testing.T) {
	t.Parallel()
	c := gracecache.New(smallCapacity)
	expired, live, newest := uuid.New(), uuid.New(), uuid.New()
	c.Put(expired, session("expired"), now.Add(-time.Hour), now.Add(-2*time.Hour))
	c.Put(live, session("live"), now.Add(graceWindow), now)
	c.Put(newest, session("newest"), now.Add(graceWindow), now)

	if _, ok := c.Get(live, now); !ok {
		t.Error("a live entry made room while an expired one was there")
	}
}

// Expired entries go on the next Put or Get even when the cache is far from
// full, so a plaintext token does not linger until the bound bites.
func TestCache_PrunesExpiredEntriesEagerly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		touch func(c *gracecache.Cache, later time.Time)
		// wantLen is the lasting entry, plus the new one after a Put.
		wantLen int
	}{
		{name: "put", touch: func(c *gracecache.Cache, later time.Time) {
			c.Put(uuid.New(), session("next"), later.Add(graceWindow), later)
		}, wantLen: 2},
		{name: "get", touch: func(c *gracecache.Cache, later time.Time) { c.Get(uuid.New(), later) }, wantLen: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := gracecache.New(0)
			expiring, lasting := uuid.New(), uuid.New()
			c.Put(expiring, session("expiring"), now.Add(graceWindow), now)
			c.Put(lasting, session("lasting"), now.Add(3*graceWindow), now)

			later := now.Add(2 * graceWindow)
			tt.touch(c, later)

			if got := c.Len(); got != tt.wantLen {
				t.Errorf("Len = %d, want %d: the expired entry should be gone", got, tt.wantLen)
			}
			if _, ok := c.Get(lasting, later); !ok {
				t.Error("a live entry was pruned")
			}
		})
	}
}

func TestCache_ConcurrentUse(t *testing.T) {
	t.Parallel()
	c := gracecache.New(concurrentPuts / 2)
	var wg sync.WaitGroup
	for range concurrentPuts {
		wg.Go(func() {
			id := uuid.New()
			c.Put(id, session(fixtureSessionID), now.Add(graceWindow), now)
			c.Get(id, now)
			c.Evict(id)
		})
	}
	wg.Wait()
	if n := c.Len(); n > concurrentPuts/2 {
		t.Errorf("Len = %d, above the bound", n)
	}
}
