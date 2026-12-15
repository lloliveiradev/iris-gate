package application_test

import (
	"context"
	"maps"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// bootstrapDB is the in-memory store of bootstrap-admin. One mutex serializes
// every transaction, which is what the bootstrap advisory lock does in
// Postgres. A transaction works on copies of the rows and swaps them in only
// on commit, so a failed transaction writes nothing.
type bootstrapDB struct {
	mu         sync.Mutex
	users      map[uuid.UUID]domain.User
	staff      map[uuid.UUID]domain.PlatformStaff
	tokens     map[uuid.UUID]domain.UserToken
	txs        int
	failLock   error
	failStaff  error
	failTokens error
}

func newBootstrapDB() *bootstrapDB {
	return &bootstrapDB{
		users:  make(map[uuid.UUID]domain.User),
		staff:  make(map[uuid.UUID]domain.PlatformStaff),
		tokens: make(map[uuid.UUID]domain.UserToken),
	}
}

// bootstrapWork is the rows of one open transaction.
type bootstrapWork struct {
	db     *bootstrapDB
	users  map[uuid.UUID]domain.User
	staff  map[uuid.UUID]domain.PlatformStaff
	tokens map[uuid.UUID]domain.UserToken
}

func (db *bootstrapDB) InBootstrapAdminTx(
	ctx context.Context,
	fn func(ctx context.Context, tx application.BootstrapAdminTx) error,
) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.txs++
	work := &bootstrapWork{
		db:     db,
		users:  maps.Clone(db.users),
		staff:  maps.Clone(db.staff),
		tokens: maps.Clone(db.tokens),
	}
	if err := fn(ctx, application.BootstrapAdminTx{
		Users:  bootstrapUserRows{work},
		Staff:  bootstrapStaffRows{work},
		Tokens: bootstrapTokenRows{work},
	}); err != nil {
		return err
	}
	db.users, db.staff, db.tokens = work.users, work.staff, work.tokens
	return nil
}

// seedUser and seedStaff write committed rows, as an earlier run would.
func (db *bootstrapDB) seedUser(u domain.User) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.users[u.ID] = u
}

func (db *bootstrapDB) seedStaff(s domain.PlatformStaff) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.staff[s.UserID] = s
}

// rows returns the committed users, staff and tokens.
func (db *bootstrapDB) rows() ([]domain.User, []domain.PlatformStaff, []domain.UserToken) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return mapValues(db.users), mapValues(db.staff), mapValues(db.tokens)
}

func (db *bootstrapDB) txCount() int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.txs
}

func mapValues[K comparable, V any](m map[K]V) []V {
	out := make([]V, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

type bootstrapUserRows struct{ w *bootstrapWork }

func (r bootstrapUserRows) Create(_ context.Context, u domain.User) error {
	for _, existing := range r.w.users {
		if strings.EqualFold(existing.Email, u.Email) {
			return domain.ErrUserEmailExists
		}
	}
	r.w.users[u.ID] = u
	return nil
}

type bootstrapStaffRows struct{ w *bootstrapWork }

func (r bootstrapStaffRows) LockPlatformAdmins(context.Context) (bool, error) {
	if r.w.db.failLock != nil {
		return false, r.w.db.failLock
	}
	for _, s := range r.w.staff {
		if s.Role == domain.PlatformAdmin {
			return true, nil
		}
	}
	return false, nil
}

func (r bootstrapStaffRows) Create(_ context.Context, s domain.PlatformStaff) error {
	if r.w.db.failStaff != nil {
		return r.w.db.failStaff
	}
	if _, ok := r.w.staff[s.UserID]; ok {
		return domain.ErrPlatformStaffExists
	}
	r.w.staff[s.UserID] = s
	return nil
}

type bootstrapTokenRows struct{ w *bootstrapWork }

func (r bootstrapTokenRows) Create(_ context.Context, t domain.UserToken) error {
	if r.w.db.failTokens != nil {
		return r.w.db.failTokens
	}
	r.w.tokens[t.ID] = t
	return nil
}

var _ application.BootstrapAdminTransactor = (*bootstrapDB)(nil)
