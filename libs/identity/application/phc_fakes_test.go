package application_test

import (
	"sync"
	"sync/atomic"

	"github.com/iris-gate/iris-gate/libs/identity/application"
)

// phcDigest is an Argon2id-shaped stand-in shared by the signup and password
// tests. It is not a real hash. The prefix is what domain.User.ChangePassword
// accepts, and the suffix is the test Hasher's SHA-256 hex.
func phcDigest(secret string) string {
	sum, _ := (fakeHasher{}).Hash(secret)
	return "$argon2id$" + sum
}

// phcHasher counts Argon2id work and returns PHC-shaped hashes, so the
// credential store accepts them the way it accepts a production hash.
//
// Signup tests count Hash calls in calls and inject failure through err.
// Password tests count Hash and Verify separately, record every Verify hash
// argument in seenHashes, and inject failure through fail. One type serves
// both suites, so they share a single digest.
type phcHasher struct {
	mu    sync.Mutex
	calls int
	err   error

	verifies atomic.Int64
	hashes   atomic.Int64
	fail     error
	// seenHashes are the hash arguments of Verify, in call order. The dummy
	// work and a real password check must be comparable across paths.
	seenHashes []string
}

func (h *phcHasher) Hash(secret string) (string, error) {
	h.mu.Lock()
	h.calls++
	err := h.err
	fail := h.fail
	h.mu.Unlock()
	h.hashes.Add(1)
	if err != nil {
		return "", err
	}
	if fail != nil {
		return "", fail
	}
	return phcDigest(secret), nil
}

func (h *phcHasher) Verify(secret, hash string) (bool, error) {
	h.mu.Lock()
	h.seenHashes = append(h.seenHashes, hash)
	err := h.err
	fail := h.fail
	h.mu.Unlock()
	h.verifies.Add(1)
	if err != nil {
		return false, err
	}
	if fail != nil {
		return false, fail
	}
	return phcDigest(secret) == hash, nil
}

var _ application.Hasher = (*phcHasher)(nil)
