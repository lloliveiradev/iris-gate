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

// farFuture keeps entries alive whatever the wall clock says when the cache
// makes room.
var farFuture = time.Now().Add(24 * time.Hour)

func session(id string) application.SessionTokens {
	return application.SessionTokens{SessionID: id}
}

func TestCache_GetUntilTheEndOfTheWindow(t *testing.T) {
	t.Parallel()
	c := gracecache.New(0)
	id := uuid.New()
	expiresAt := farFuture.Add(graceWindow)
	c.Put(id, session(fixtureSessionID), expiresAt)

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
	c.Put(id, session(fixtureSessionID), farFuture)
	c.Evict(id)
	if _, ok := c.Get(id, farFuture.Add(-time.Second)); ok {
		t.Fatal("evicted entry found")
	}
}

func TestCache_IsBounded(t *testing.T) {
	t.Parallel()
	c := gracecache.New(smallCapacity)
	soonest, later, newest := uuid.New(), uuid.New(), uuid.New()
	c.Put(soonest, session("soonest"), farFuture)
	c.Put(later, session("later"), farFuture.Add(time.Second))
	c.Put(newest, session("newest"), farFuture.Add(2*time.Second))

	if n := c.Len(); n != smallCapacity {
		t.Fatalf("Len = %d, want %d", n, smallCapacity)
	}
	if _, ok := c.Get(soonest, farFuture.Add(-time.Second)); ok {
		t.Error("the entry closest to expiry should have made room")
	}
	for _, id := range []uuid.UUID{later, newest} {
		if _, ok := c.Get(id, farFuture.Add(-time.Second)); !ok {
			t.Errorf("entry %s dropped", id)
		}
	}
}

func TestCache_FullCacheDropsExpiredEntriesFirst(t *testing.T) {
	t.Parallel()
	c := gracecache.New(smallCapacity)
	expired, live, newest := uuid.New(), uuid.New(), uuid.New()
	c.Put(expired, session("expired"), time.Now().Add(-time.Hour))
	c.Put(live, session("live"), farFuture)
	c.Put(newest, session("newest"), farFuture)

	if _, ok := c.Get(live, farFuture.Add(-time.Second)); !ok {
		t.Error("a live entry made room while an expired one was there")
	}
}

func TestCache_ConcurrentUse(t *testing.T) {
	t.Parallel()
	c := gracecache.New(concurrentPuts / 2)
	var wg sync.WaitGroup
	for range concurrentPuts {
		wg.Go(func() {
			id := uuid.New()
			c.Put(id, session(fixtureSessionID), farFuture)
			c.Get(id, farFuture.Add(-time.Second))
			c.Evict(id)
		})
	}
	wg.Wait()
	if n := c.Len(); n > concurrentPuts/2 {
		t.Errorf("Len = %d, above the bound", n)
	}
}
