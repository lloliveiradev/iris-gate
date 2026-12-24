package application_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestRefresh_RotatesAFreshToken(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	rig.clock.advance(time.Minute)

	s2, err := rig.refreshWith(s1.RefreshToken)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if s2.RefreshToken == s1.RefreshToken || s2.AccessToken == s1.AccessToken {
		t.Fatalf("refresh returned the old tokens: %v", s2)
	}
	if s2.SessionID != s1.SessionID || s2.MerchantID != fakeMerchantID || s2.Audience != domain.AudienceDashboard {
		t.Errorf("session = %v, want the same session as %v", s2, s1)
	}
	rotatedAt := sessionNow.Add(time.Minute)
	if want := rotatedAt.Add(fixtureRefreshTTL); !s2.RefreshExpiresAt.Equal(want) {
		t.Errorf("refresh expires at %v, want %v", s2.RefreshExpiresAt, want)
	}

	t1, _ := rig.store.byHash(application.HashRefreshToken(s1.RefreshToken))
	t2, ok := rig.store.byHash(application.HashRefreshToken(s2.RefreshToken))
	if !ok {
		t.Fatal("successor not stored under its hash")
	}
	if t1.ReplacedBy == nil || *t1.ReplacedBy != t2.ID || t1.RotatedAt == nil || !t1.RotatedAt.Equal(rotatedAt) {
		t.Errorf("T1 replaced by %v at %v; want %s at %v", t1.ReplacedBy, t1.RotatedAt, t2.ID, rotatedAt)
	}
	if t2.FamilyID != t1.FamilyID || t2.MerchantID != t1.MerchantID || !t2.AuthTime.Equal(t1.AuthTime) {
		t.Errorf("T2 = %+v, want the family, merchant and auth time of T1", t2)
	}

	issued := rig.issuer.issued()
	last := issued[len(issued)-1]
	// The sign-in time stays: a refresh never satisfies step-up.
	if !last.AuthTime.Equal(sessionNow) || last.SessionID != s1.SessionID || last.Role != string(domain.RoleAdmin) {
		t.Errorf("access token request = %+v", last)
	}
	rig.requireFamilyIntact(s1)
}

// TestRefresh_S2_ParallelRefreshesShareOneRotation covers S2: N concurrent
// refreshes of T1 in one process converge on one T2, and the family stands.
func TestRefresh_S2_ParallelRefreshesShareOneRotation(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()

	release := make(chan struct{})
	var holdFirst sync.Once
	rig.store.inTx = func() { holdFirst.Do(func() { <-release }) }

	results := refreshInParallel(t, rig, s1.RefreshToken, func() {
		// Every caller has started; keep the first rotation open a moment so
		// the others join it, then let it commit.
		time.Sleep(50 * time.Millisecond)
		close(release)
	})

	requireConverged(t, results)
	if n := rig.store.rowCount(); n != 2 {
		t.Errorf("%d refresh tokens stored, want T1 and one T2", n)
	}
	// One transaction: every caller joined the single flight. A second one
	// would mean a caller got T2 from the grace cache instead, which hides a
	// broken single flight in this process.
	if n := rig.store.transactionCount(); n != 1 {
		t.Errorf("%d store transactions, want 1", n)
	}
	rig.requireFamilyIntact(s1)
}

// TestRefresh_LeaderCancelDoesNotFailTheFlight checks that the caller that
// started a rotation can go away: it returns at once, a caller that joined
// the flight still gets the successor, and the committed rotation still
// reaches the grace cache.
func TestRefresh_LeaderCancelDoesNotFailTheFlight(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()

	entered := make(chan struct{})
	release := make(chan struct{})
	var holdFirst sync.Once
	rig.store.inTx = func() {
		holdFirst.Do(func() {
			close(entered)
			<-release
		})
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := rig.refresh.Execute(leaderCtx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken})
		leaderErr <- err
	}()
	<-entered

	waiter := make(chan refreshResult, 1)
	go func() {
		s, err := rig.refreshWith(s1.RefreshToken)
		waiter <- refreshResult{session: s, err: err}
	}()
	// Let the waiter join the flight that is held open.
	time.Sleep(20 * time.Millisecond)

	cancelLeader()
	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	close(release)

	got := <-waiter
	if got.err != nil {
		t.Fatalf("waiter err = %v, want the successor", got.err)
	}
	if got.session.RefreshToken == s1.RefreshToken || got.session.SessionID != s1.SessionID {
		t.Fatalf("waiter session = %v, want the successor of %v", got.session, s1)
	}
	t1, _ := rig.store.byHash(application.HashRefreshToken(s1.RefreshToken))
	cached, ok := rig.cache.Get(t1.ID, rig.clock.Now())
	if !ok || cached.RefreshToken != got.session.RefreshToken {
		t.Fatalf("grace cache = %v, %v; want the committed successor", cached, ok)
	}
	rig.requireFamilyIntact(s1)
}

// TestRefresh_S3_ParallelRefreshesAfterTheCommitGetTheCachedSuccessor covers
// S3: once T1 has rotated, N concurrent presentations of T1 within the grace
// window all answer the cached T2 without another rotation or a revocation.
func TestRefresh_S3_ParallelRefreshesAfterTheCommitGetTheCachedSuccessor(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	first, err := rig.refreshWith(s1.RefreshToken)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	rig.clock.advance(fixtureGraceWindow)

	results := refreshInParallel(t, rig, s1.RefreshToken, func() {})

	requireConverged(t, results)
	if results[0].session.RefreshToken != first.RefreshToken || results[0].session.AccessToken != first.AccessToken {
		t.Errorf("parallel refreshes answered %v, want the first rotation %v", results[0].session, first)
	}
	if n := rig.store.rowCount(); n != 2 {
		t.Errorf("%d refresh tokens stored, want T1 and one T2", n)
	}
	rig.requireFamilyIntact(s1)
}

// TestRefresh_S4_GraceCacheMissAnswersConcurrentRefresh covers S4: another
// replica (an empty grace cache) sees T1 rotated within the window and
// answers 409 concurrent_refresh, leaving the family intact.
func TestRefresh_S4_GraceCacheMissAnswersConcurrentRefresh(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	s2, err := rig.refreshWith(s1.RefreshToken)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	rig.clock.advance(fixtureGraceWindow / 2)

	otherReplica := rig.newRefresh(newFakeGraceCache())
	_, err = otherReplica.Execute(context.Background(), application.RefreshSessionInput{RefreshToken: s1.RefreshToken})
	if !errors.Is(err, domain.ErrConcurrentRefresh) {
		t.Fatalf("err = %v, want ErrConcurrentRefresh", err)
	}
	rig.requireFamilyIntact(s1)
	if strings.Contains(rig.logs.String(), application.EventRefreshTokenReused) {
		t.Error("a benign race was logged as reuse")
	}

	// The client retries with T2, which still works.
	if _, err := rig.refreshWith(s2.RefreshToken); err != nil {
		t.Fatalf("refresh with T2: %v", err)
	}
}

// TestRefresh_S5_ReuseAfterTheGraceWindowRevokesTheFamily covers S5.
func TestRefresh_S5_ReuseAfterTheGraceWindowRevokesTheFamily(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	s2, err := rig.refreshWith(s1.RefreshToken)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	rig.clock.advance(fixtureGraceWindow + time.Second)

	if _, err := rig.refreshWith(s1.RefreshToken); !errors.Is(err, domain.ErrRefreshTokenReused) {
		t.Fatalf("err = %v, want ErrRefreshTokenReused", err)
	}
	rig.requireFamilyRevoked(s1)
	if n := rig.cache.len(); n != 0 {
		t.Errorf("grace cache holds %d entries after the reuse, want 0", n)
	}
	requireReuseLogged(t, rig, s1, s2)

	// T2 died with its family.
	if _, err := rig.refreshWith(s2.RefreshToken); !errors.Is(err, domain.ErrRefreshTokenReused) {
		t.Fatalf("refresh with T2: err = %v, want ErrRefreshTokenReused", err)
	}
}

func TestRefresh_RevokedTokenIsReuse(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	if err := rig.store.RevokeAllByUser(context.Background(), fakeUserID, sessionNow); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	if _, err := rig.refreshWith(s1.RefreshToken); !errors.Is(err, domain.ErrRefreshTokenReused) {
		t.Fatalf("err = %v, want ErrRefreshTokenReused", err)
	}
	requireReuseLogged(t, rig, s1)
}

// TestRefresh_S7_FailsAtOnceWhenTheSessionMayNoLongerStand covers S7: the
// refresh fails and revokes the family even though the token is fresh.
func TestRefresh_S7_FailsAtOnceWhenTheSessionMayNoLongerStand(t *testing.T) {
	tests := []struct {
		name   string
		change func(*sessionRig)
	}{
		{"disabled user", func(r *sessionRig) {
			setUser(r, fakeUserID, func(u *domain.User) { u.Status = domain.UserDisabled })
		}},
		{"removed membership", func(r *sessionRig) { removeMembership(r, fakeMerchantID) }},
		{"membership gone", func(r *sessionRig) { delete(r.store.memberships, membershipKey{fakeMerchantID, fakeUserID}) }},
		{"suspended merchant", func(r *sessionRig) {
			m := r.store.merchants[fakeMerchantID]
			m.Status = domain.MerchantSuspended
			r.store.merchants[fakeMerchantID] = m
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newSessionRig(t)
			s1 := rig.signIn()
			tt.change(rig)
			issuedBefore := len(rig.issuer.issued())

			_, err := rig.refreshWith(s1.RefreshToken)
			if !errors.Is(err, domain.ErrSessionRevoked) {
				t.Fatalf("err = %v, want ErrSessionRevoked", err)
			}
			rig.requireFamilyRevoked(s1)
			if n := len(rig.issuer.issued()); n != issuedBefore {
				t.Errorf("%d access tokens issued by the refused refresh", n-issuedBefore)
			}
		})
	}
}

func TestRefresh_S7_InsideTheGraceWindowToo(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	if _, err := rig.refreshWith(s1.RefreshToken); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	setUser(rig, fakeUserID, func(u *domain.User) { u.Status = domain.UserDisabled })

	if _, err := rig.refreshWith(s1.RefreshToken); !errors.Is(err, domain.ErrSessionRevoked) {
		t.Fatalf("err = %v, want ErrSessionRevoked", err)
	}
	rig.requireFamilyRevoked(s1)
	if n := rig.cache.len(); n != 0 {
		t.Errorf("grace cache holds %d entries, want 0", n)
	}
}

func TestRefresh_PlatformStaffRemovedRevokesTheFamily(t *testing.T) {
	rig := newSessionRig(t)
	s1, err := rig.login.Execute(context.Background(), application.LoginInput{
		Email: fixtureStaffEmail, Password: fakePassword, Audience: domain.AudiencePlatform,
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	s2, err := rig.refreshWith(s1.RefreshToken)
	if err != nil || s2.MerchantID != uuid.Nil {
		t.Fatalf("refresh = %v, %v; want a platform session", s2, err)
	}

	delete(rig.store.staff, fakeStaffID)
	if _, err := rig.refreshWith(s2.RefreshToken); !errors.Is(err, domain.ErrSessionRevoked) {
		t.Fatalf("err = %v, want ErrSessionRevoked", err)
	}
	rig.requireFamilyRevoked(s1)
}

func TestRefresh_PendingMerchantMayRefresh(t *testing.T) {
	rig := newSessionRig(t)
	s1, err := rig.login.Execute(context.Background(), dashboardLogin(fakePendingMerchantID))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, err := rig.refreshWith(s1.RefreshToken); err != nil {
		t.Fatalf("refresh: %v", err)
	}
}

func TestRefresh_RefusesWithoutRevoking(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()

	tests := []struct {
		name  string
		token string
		at    time.Duration
	}{
		{"empty token", "", 0},
		{"unknown token", fixtureUnknownToken, 0},
		{"expired token", s1.RefreshToken, fixtureRefreshTTL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &stepClock{t: sessionNow.Add(tt.at)}
			uc, err := application.NewRefreshSessionUseCase(application.RefreshSessionDeps{
				Transactor: rig.store, Issuer: rig.issuer, Tokens: rig.tokens, IDs: rig.ids,
				Clock: clock, Cache: rig.cache, GraceWindow: fixtureGraceWindow,
			})
			if err != nil {
				t.Fatalf("NewRefreshSessionUseCase: %v", err)
			}
			_, err = uc.Execute(context.Background(), application.RefreshSessionInput{RefreshToken: tt.token})
			if !errors.Is(err, domain.ErrRefreshTokenInvalid) {
				t.Fatalf("err = %v, want ErrRefreshTokenInvalid", err)
			}
			rig.requireFamilyIntact(s1)
		})
	}
}

func TestRefresh_FailureRollsBackTheRotation(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	rig.issuer.err = errIssuerBroken

	if _, err := rig.refreshWith(s1.RefreshToken); !errors.Is(err, errIssuerBroken) {
		t.Fatalf("err = %v, want the issuer error", err)
	}
	t1, _ := rig.store.byHash(application.HashRefreshToken(s1.RefreshToken))
	if t1.ReplacedBy != nil || rig.store.rowCount() != 1 || rig.cache.len() != 0 {
		t.Fatalf("a failed refresh left T1 = %+v, %d rows, %d cache entries", t1, rig.store.rowCount(), rig.cache.len())
	}

	rig.issuer.err = nil
	if _, err := rig.refreshWith(s1.RefreshToken); err != nil {
		t.Fatalf("retry after the failure: %v", err)
	}
}

func TestRefresh_PropagatesStoreErrors(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	rig.store.failRead = errStoreBroken

	_, err := rig.refreshWith(s1.RefreshToken)
	if !errors.Is(err, errStoreBroken) {
		t.Fatalf("err = %v, want the store error", err)
	}
	for _, sentinel := range []error{domain.ErrRefreshTokenInvalid, domain.ErrRefreshTokenReused, domain.ErrSessionRevoked} {
		if errors.Is(err, sentinel) {
			t.Errorf("a store failure answered %v", sentinel)
		}
	}
}

func TestRefresh_ContextCanceledWhileWaiting(t *testing.T) {
	rig := newSessionRig(t)
	s1 := rig.signIn()
	release := make(chan struct{})
	rig.store.inTx = func() { <-release }
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := rig.refresh.Execute(ctx, application.RefreshSessionInput{RefreshToken: s1.RefreshToken})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestNewRefreshSessionUseCase_RejectsNegativeDurations(t *testing.T) {
	for _, deps := range []application.RefreshSessionDeps{
		{RefreshTokenTTL: -time.Second},
		{GraceWindow: -time.Second},
	} {
		if _, err := application.NewRefreshSessionUseCase(deps); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("deps %+v: err = %v, want ErrValidation", deps, err)
		}
	}
}

func TestSessionTokens_NeverPrintTheTokens(t *testing.T) {
	rig := newSessionRig(t)
	s := rig.signIn()

	var logs syncBuffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("session", "session", s, "session_ptr", &s)

	for name, text := range map[string]string{
		"value String": s.String(),
		"value %v":     fmt.Sprintf("%v", s),
		"value %+v":    fmt.Sprintf("%+v", s),
		"value %#v":    fmt.Sprintf("%#v", s),
		"pointer %v":   fmt.Sprintf("%v", &s),
		"pointer %+v":  fmt.Sprintf("%+v", &s),
		"pointer %#v":  fmt.Sprintf("%#v", &s),
		"log":          logs.String(),
	} {
		if strings.Contains(text, s.RefreshToken) || strings.Contains(text, s.AccessToken) {
			t.Fatalf("%s leaks a token: %s", name, text)
		}
		if !strings.Contains(text, s.SessionID) {
			t.Fatalf("%s lost the session id: %s", name, text)
		}
	}
}

type refreshResult struct {
	session application.SessionTokens
	err     error
}

// refreshInParallel presents token from parallelRefreshes goroutines at once.
// started runs once every goroutine is about to call Execute.
func refreshInParallel(t *testing.T, rig *sessionRig, token string, started func()) []refreshResult {
	t.Helper()
	results := make([]refreshResult, parallelRefreshes)
	var ready, done sync.WaitGroup
	ready.Add(parallelRefreshes)
	done.Add(parallelRefreshes)
	gate := make(chan struct{})
	for i := range parallelRefreshes {
		go func() {
			defer done.Done()
			ready.Done()
			<-gate
			s, err := rig.refreshWith(token)
			results[i] = refreshResult{session: s, err: err}
		}()
	}
	ready.Wait()
	close(gate)
	started()
	done.Wait()
	return results
}

func requireConverged(t *testing.T, results []refreshResult) {
	t.Helper()
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("refresh %d: %v", i, r.err)
		}
		if r.session.RefreshToken != results[0].session.RefreshToken || r.session.AccessToken != results[0].session.AccessToken {
			t.Fatalf("refresh %d answered %v, refresh 0 answered %v", i, r.session, results[0].session)
		}
	}
}

// requireReuseLogged checks the security event names the user and the family
// and that no log line carries a token or a token hash.
func requireReuseLogged(t *testing.T, rig *sessionRig, sessions ...application.SessionTokens) {
	t.Helper()
	logs := rig.logs.String()
	var found bool
	for line := range strings.Lines(logs) {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		if event["event"] == application.EventRefreshTokenReused {
			found = true
			if event["user_id"] != fakeUserID.String() || event["family_id"] != sessions[0].SessionID {
				t.Errorf("reuse event = %v", event)
			}
		}
	}
	if !found {
		t.Fatalf("no %s event in logs: %s", application.EventRefreshTokenReused, logs)
	}
	for _, s := range sessions {
		for _, secret := range []string{s.RefreshToken, application.HashRefreshToken(s.RefreshToken), s.AccessToken} {
			if strings.Contains(logs, secret) {
				t.Fatalf("logs carry a token or token hash: %s", logs)
			}
		}
	}
}
