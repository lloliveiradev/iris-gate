// Package ratelimit holds the in-process RateLimiter and the client address
// resolver that feeds it.
package ratelimit

import (
	"container/heap"
	"context"
	"sync"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// DefaultMaxKeys bounds the keys held at once. A key is held only until its
// limit has refilled, so the bound only bites under a flood of new keys.
const DefaultMaxKeys = 100_000

// bucket is a token bucket stored as the instant it is full again, which is
// all a decision needs. A bucket that is already full equals no bucket.
type bucket struct {
	key    application.RateLimitKey
	fullAt time.Time
	index  int // position in the refill queue
}

// Memory is a token-bucket RateLimiter kept in process memory: each replica
// counts on its own and a restart forgets every count. An idle key may spend
// its whole limit at once and then regains one request per refill interval.
//
// Memory use is bounded. When the bound is reached, the bucket closest to full
// is dropped first, so a flood of new keys does not release a key that has
// spent its limit while lighter ones remain.
type Memory struct {
	clock   application.Clock
	maxKeys int

	mu      sync.Mutex
	buckets map[application.RateLimitKey]*bucket
	refills refillQueue
}

var _ application.RateLimiter = (*Memory)(nil)

// NewMemory returns a limiter that holds at most maxKeys keys; a value below 1
// selects DefaultMaxKeys.
func NewMemory(clock application.Clock, maxKeys int) *Memory {
	if maxKeys < 1 {
		maxKeys = DefaultMaxKeys
	}
	return &Memory{clock: clock, maxKeys: maxKeys, buckets: make(map[application.RateLimitKey]*bucket)}
}

// Allow implements application.RateLimiter.
func (m *Memory) Allow(_ context.Context, key application.RateLimitKey, limit application.RateLimit) (application.RateLimitDecision, error) {
	if limit.IsZero() {
		return application.RateLimitDecision{}, application.ErrInvalidRateLimit
	}
	refill := limit.RefillInterval()
	capacity := refill * time.Duration(limit.Requests())

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock.Now()
	m.dropRefilled(now)

	held, isHeld := m.buckets[key]
	fullAt := now
	if isHeld {
		fullAt = held.fullAt
	}
	fullAt = fullAt.Add(refill)
	if wait := fullAt.Sub(now) - capacity; wait > 0 {
		return application.RateLimitDecision{RetryAfter: wait}, nil
	}

	if isHeld {
		held.fullAt = fullAt
		heap.Fix(&m.refills, held.index)
	} else {
		m.hold(&bucket{key: key, fullAt: fullAt})
	}
	return application.RateLimitDecision{Allowed: true}, nil
}

// Len is the number of keys held.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.buckets)
}

// hold adds b, making room first when the limiter is full. It runs with mu held.
func (m *Memory) hold(b *bucket) {
	if len(m.buckets) >= m.maxKeys {
		m.dropSoonest()
	}
	m.buckets[b.key] = b
	heap.Push(&m.refills, b)
}

// dropRefilled drops the buckets that are full by now. It runs with mu held.
func (m *Memory) dropRefilled(now time.Time) {
	for len(m.refills) > 0 && !m.refills[0].fullAt.After(now) {
		m.dropSoonest()
	}
}

// dropSoonest drops the bucket closest to full. It runs with mu held.
func (m *Memory) dropSoonest() {
	soonest := m.refills[0]
	heap.Pop(&m.refills)
	delete(m.buckets, soonest.key)
}

// refillQueue is a container/heap ordered by fullAt, soonest first.
type refillQueue []*bucket

func (q refillQueue) Len() int           { return len(q) }
func (q refillQueue) Less(i, j int) bool { return q[i].fullAt.Before(q[j].fullAt) }

func (q refillQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}

// Push implements heap.Interface.
func (q *refillQueue) Push(x any) {
	b := x.(*bucket)
	b.index = len(*q)
	*q = append(*q, b)
}

// Pop implements heap.Interface.
func (q *refillQueue) Pop() any {
	last := len(*q) - 1
	b := (*q)[last]
	(*q)[last] = nil
	*q = (*q)[:last]
	return b
}
