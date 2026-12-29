package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	contracts "github.com/iris-gate/iris-gate/libs/contracts/generated/go/identity"
	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Named fake fixtures of the invitation accept handler tests. None is a real
// credential, token or email address.
const (
	acceptRoutePattern = "/v1/invitations/{token}/accept"

	acceptRouteInviteToken  = "fixture-accept-invite-token-0001"
	acceptRouteUnknownToken = "fixture-accept-unknown-token-0001"
	acceptRoutePassword     = "fixture-accept-password-ok"
	acceptRouteWrongPass    = "fixture-accept-password-no"
	acceptRouteShortPass    = "fixture-pw"
	acceptRouteName         = "Invited Person"
	acceptRouteRequestID    = "req-accept-0001"

	acceptRouteNewEmail   = "accept.new@example.test"
	acceptRouteUserEmail  = "accept.user@example.test"
	acceptRouteOtherEmail = "accept.other@example.test"
	acceptRouteStaffEmail = "accept.staff@example.test"

	acceptRouteUserBearer     = "jwt-accept-user"
	acceptRouteOtherBearer    = "jwt-accept-other"
	acceptRoutePlatformBearer = "jwt-accept-platform"
	acceptRouteRefusedBearer  = "jwt-accept-refused"

	acceptRouteAccessToken   = "fixture-accept-access-token"
	acceptRouteAccessTTL     = 15 * time.Minute
	acceptRouteSessionAge    = 10 * time.Minute
	acceptRouteDocHome       = "60000000000001"
	acceptRouteDocInviting   = "60000000000002"
	acceptRouteDocSuspended  = "60000000000003"
	acceptRouteMaxNameRunes  = 120
	acceptRouteMaxPassRunes  = 128
	acceptRouteCodeAuthReq   = "authentication_required"
	acceptRouteCodeBadCreds  = "invalid_credentials"
	acceptRouteNoStore       = "no-store"
	acceptRouteNewUserBody   = `{"name":"` + acceptRouteName + `","password":"` + acceptRoutePassword + `"}`
	acceptRoutePasswordBody  = `{"password":"` + acceptRoutePassword + `"}`
	acceptRouteWrongPassBody = `{"password":"` + acceptRouteWrongPass + `"}`
	acceptRouteEmptyBody     = `{}`
)

// ---------- fakes ----------

// acceptRouteUsers is the user side of invRouteStore with writes and an
// optional failure of the read by id.
type acceptRouteUsers struct {
	*invRouteStore
	getByIDErr error
}

func (u *acceptRouteUsers) GetByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	if u.getByIDErr != nil {
		return domain.User{}, u.getByIDErr
	}
	return u.invRouteStore.GetByID(ctx, id)
}

func (u *acceptRouteUsers) GetByEmailForUpdate(ctx context.Context, email string) (domain.User, error) {
	return u.GetByEmail(ctx, email)
}

func (u *acceptRouteUsers) Create(_ context.Context, user domain.User) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.users[user.ID] = user
	return nil
}

func (u *acceptRouteUsers) MarkEmailVerified(_ context.Context, _ application.Tx, userID uuid.UUID, at time.Time) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	user := u.users[userID]
	user.EmailVerifiedAt = &at
	u.users[userID] = user
	return nil
}

type acceptRouteMemberships struct{ invRouteMembershipRepo }

func (m acceptRouteMemberships) SaveReactivated(ctx context.Context, membership domain.Membership) error {
	return m.Create(ctx, membership)
}

type acceptRouteInvitations struct{ s *invRouteStore }

func (i acceptRouteInvitations) GetPendingByTokenHash(_ context.Context, hash string, now time.Time) (domain.Invitation, error) {
	i.s.mu.Lock()
	defer i.s.mu.Unlock()
	for _, inv := range i.s.invitations {
		if inv.TokenHash == hash && inv.Pending(now) {
			return inv, nil
		}
	}
	return domain.Invitation{}, domain.ErrInvitationUnavailable
}

func (i acceptRouteInvitations) ClaimByTokenHash(ctx context.Context, hash string, now time.Time) (domain.Invitation, error) {
	inv, err := i.GetPendingByTokenHash(ctx, hash, now)
	if err != nil {
		return domain.Invitation{}, err
	}
	if err := inv.MarkAccepted(now); err != nil {
		return domain.Invitation{}, err
	}
	i.s.mu.Lock()
	defer i.s.mu.Unlock()
	i.s.invitations[inv.ID] = inv
	return inv, nil
}

type acceptRouteRefreshTokens struct{}

func (acceptRouteRefreshTokens) Create(context.Context, domain.RefreshToken) error { return nil }

type acceptRouteIssuer struct{}

func (acceptRouteIssuer) Issue(application.AccessTokenRequest) (application.IssuedAccessToken, error) {
	return application.IssuedAccessToken{Token: acceptRouteAccessToken, ExpiresIn: acceptRouteAccessTTL}, nil
}

// acceptRouteTransactor restores the store when fn fails, as a rollback does.
type acceptRouteTransactor struct {
	mu        sync.Mutex
	store     *invRouteStore
	users     *acceptRouteUsers
	merchants *fakeMerchantRepo
}

func (x *acceptRouteTransactor) InInvitationAcceptTx(ctx context.Context, fn func(context.Context, application.InvitationAcceptTx) error) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.store.txErr != nil {
		return x.store.txErr
	}
	users, memberships, invitations := maps.Clone(x.store.users), maps.Clone(x.store.memberships), maps.Clone(x.store.invitations)
	audits := len(x.store.audits)
	err := fn(ctx, application.InvitationAcceptTx{
		Claimer:       acceptRouteInvitations{s: x.store},
		Users:         x.users,
		Memberships:   acceptRouteMemberships{invRouteMembershipRepo{s: x.store}},
		Merchants:     x.merchants,
		RefreshTokens: acceptRouteRefreshTokens{},
	})
	if err != nil {
		x.store.users, x.store.memberships, x.store.invitations = users, memberships, invitations
		x.store.audits = x.store.audits[:audits]
	}
	return err
}

// ---------- world ----------

// acceptRouteWorld is the accept route over the real use cases. The existing
// user belongs to the home merchant and is invited by another one.
type acceptRouteWorld struct {
	router      http.Handler
	store       *invRouteStore
	users       *acceptRouteUsers
	homeID      uuid.UUID
	invitingID  uuid.UUID
	suspendedID uuid.UUID
	userID      uuid.UUID
}

type acceptRouteOption func(*acceptRouteSetup)

type acceptRouteSetup struct{ withoutSigningKeys bool }

func acceptRouteWithoutSigningKeys(s *acceptRouteSetup) { s.withoutSigningKeys = true }

func acceptRouteNewWorld(t *testing.T, opts ...acceptRouteOption) *acceptRouteWorld {
	t.Helper()
	var setup acceptRouteSetup
	for _, opt := range opts {
		opt(&setup)
	}

	store := invRouteNewStore()
	users := &acceptRouteUsers{invRouteStore: store}
	w := &acceptRouteWorld{
		store: store, users: users,
		homeID: uuid.New(), invitingID: uuid.New(), suspendedID: uuid.New(), userID: uuid.New(),
	}

	merchants := newFakeMerchantRepo()
	for _, m := range []domain.Merchant{
		{ID: w.homeID, Document: acceptRouteDocHome, Status: domain.MerchantActive},
		{ID: w.invitingID, Document: acceptRouteDocInviting, Status: domain.MerchantActive},
		{ID: w.suspendedID, Document: acceptRouteDocSuspended, Status: domain.MerchantSuspended},
	} {
		if err := merchants.Create(context.Background(), m); err != nil {
			t.Fatalf("seed merchant: %v", err)
		}
	}

	hash, err := credentialPHCHasher{}.Hash(acceptRoutePassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	otherID, staffID := uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]string{w.userID: acceptRouteUserEmail, otherID: acceptRouteOtherEmail, staffID: acceptRouteStaffEmail} {
		store.users[id] = domain.User{ID: id, Email: email, Status: domain.UserActive, PasswordHash: hash}
	}
	for _, id := range []uuid.UUID{w.userID, otherID} {
		store.memberships[invRouteMemberKey{w.homeID, id}] = domain.Membership{
			MerchantID: w.homeID, UserID: id, Role: domain.RoleViewer, Status: domain.MembershipActive,
		}
	}

	authTime := invRouteNow.Add(-acceptRouteSessionAge)
	verifier := invRouteVerifier{
		domain.AudienceDashboard: {
			acceptRouteUserBearer:  {UserID: w.userID, MerchantID: w.homeID, SessionID: "sid-accept-user", AuthTime: authTime},
			acceptRouteOtherBearer: {UserID: otherID, MerchantID: w.homeID, SessionID: "sid-accept-other", AuthTime: authTime},
		},
		domain.AudiencePlatform: {
			acceptRoutePlatformBearer: {UserID: staffID, SessionID: "sid-accept-platform", AuthTime: authTime},
		},
	}
	staff := invRouteStaffRepo{byUser: map[uuid.UUID]domain.PlatformStaff{
		staffID: {UserID: staffID, Role: domain.PlatformAdmin},
	}}
	clock := invRouteClock{t: invRouteNow}
	var accessTokens *application.AuthenticateAccessTokenUseCase
	if !setup.withoutSigningKeys {
		accessTokens = application.NewAuthenticateAccessTokenUseCase(verifier, users, invRouteMembershipRepo{s: store}, staff, merchants)
	}
	accept, err := application.NewAcceptInvitationUseCase(application.AcceptInvitationDeps{
		Invitations: acceptRouteInvitations{s: store},
		Users:       users,
		Merchants:   merchants,
		Transactor:  &acceptRouteTransactor{store: store, users: users, merchants: merchants},
		Audit:       invRouteAuditLog{s: store},
		Hasher:      credentialPHCHasher{},
		Issuer:      acceptRouteIssuer{},
		Tokens:      &invRouteTokens{},
		IDs:         &seqIDs{},
		Clock:       clock,
	})
	if err != nil {
		t.Fatalf("NewAcceptInvitationUseCase: %v", err)
	}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	httpapi.Mount(r, httpapi.Deps{
		RequireAccess:      httpapi.NewAuthenticator(nil, accessTokens, clock).RequireAccess,
		RateLimits:         unlimitedRateLimits(),
		AcceptInvitation:   accept,
		InvitationSessions: httpapi.NewInvitationSessionResolver(accessTokens),
		Clock:              clock,
	})
	w.router = r
	return w
}

// invite seeds a pending invitation claimable with acceptRouteInviteToken.
func (w *acceptRouteWorld) invite(email string, mutate ...func(*domain.Invitation)) uuid.UUID {
	inv := domain.Invitation{
		ID: uuid.New(), MerchantID: w.invitingID, Email: email, Role: domain.RoleDeveloper,
		TokenHash:      application.HashInvitationToken(acceptRouteInviteToken),
		InvitedByActor: "user:" + uuid.NewString(),
		CreatedAt:      invRouteNow.Add(-time.Hour), ExpiresAt: invRouteNow.Add(time.Hour),
	}
	for _, m := range mutate {
		m(&inv)
	}
	w.store.invitations[inv.ID] = inv
	return inv.ID
}

func (w *acceptRouteWorld) disableUser() {
	u := w.store.users[w.userID]
	u.Status = domain.UserDisabled
	w.store.users[w.userID] = u
}

func (w *acceptRouteWorld) accept(token, authorization, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/invitations/"+token+"/accept", strings.NewReader(body))
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(middleware.RequestIDHeader, acceptRouteRequestID)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func (w *acceptRouteWorld) assertPending(t *testing.T, invitationID uuid.UUID) {
	t.Helper()
	if !w.store.invitations[invitationID].Pending(invRouteNow) {
		t.Fatal("the refused request spent the invitation")
	}
}

func acceptRouteAssertTokenPair(t *testing.T, rec *httptest.ResponseRecorder, wantAuthTime time.Time) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != acceptRouteNoStore {
		t.Errorf("Cache-Control = %q, want %q", got, acceptRouteNoStore)
	}
	var pair contracts.TokenPair
	if err := json.Unmarshal(rec.Body.Bytes(), &pair); err != nil {
		t.Fatalf("decode token pair: %v", err)
	}
	if pair.AccessToken != acceptRouteAccessToken || pair.TokenType != contracts.TokenPairTokenTypeBearer ||
		pair.ExpiresIn != int(acceptRouteAccessTTL/time.Second) || !strings.HasPrefix(pair.RefreshToken, invRouteTokenPrefix) {
		t.Errorf("token pair = %+v", pair)
	}
	if !pair.AuthTime.Equal(wantAuthTime) {
		t.Errorf("auth_time = %s, want %s", pair.AuthTime, wantAuthTime)
	}
}

func acceptRouteBearer(token string) string { return "Bearer " + token }

// ---------- tests ----------

func TestAcceptInvitationRoute_Declaration(t *testing.T) {
	t.Parallel()

	spec := httpapi.RouteAcceptInvitation
	if spec.Method != http.MethodPost || spec.Pattern != acceptRoutePattern {
		t.Fatalf("route = %s, want POST %s", spec.Key(), acceptRoutePattern)
	}
	if spec.TenantScope != httproute.ScopePublic || spec.Access != httproute.Public() {
		t.Fatalf("scope = %q access = %v, want public", spec.TenantScope, spec.Access)
	}
	if spec.RequireStepUp || spec.AllowPendingMerchant {
		t.Fatalf("RequireStepUp = %t AllowPendingMerchant = %t, want both false", spec.RequireStepUp, spec.AllowPendingMerchant)
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !slices.Contains(httpapi.Routes(), spec) {
		t.Fatal("the accept route is not exported in httpapi.Routes()")
	}
}

func TestAcceptInvitation_NewUserJoinsAndIsSignedIn(t *testing.T) {
	t.Parallel()
	w := acceptRouteNewWorld(t)
	id := w.invite(acceptRouteNewEmail)

	acceptRouteAssertTokenPair(t, w.accept(acceptRouteInviteToken, "", acceptRouteNewUserBody), invRouteNow)

	if w.store.invitations[id].AcceptedAt == nil {
		t.Error("the invitation was not spent")
	}
	user, err := w.users.GetByEmail(context.Background(), acceptRouteNewEmail)
	if err != nil {
		t.Fatalf("the invitee was not created: %v", err)
	}
	if user.Name != acceptRouteName {
		t.Errorf("name = %q, want %q", user.Name, acceptRouteName)
	}
	if m := w.store.memberships[invRouteMemberKey{w.invitingID, user.ID}]; m.Role != domain.RoleDeveloper || m.Status != domain.MembershipActive {
		t.Errorf("membership = %+v, want an active developer", m)
	}
	if len(w.store.audits) != 1 || w.store.audits[0].Actor.RequestID != acceptRouteRequestID {
		t.Errorf("audits = %+v, want one event with request id %q", w.store.audits, acceptRouteRequestID)
	}
}

// Decision 10: a session proof keeps its own auth_time, so accepting never
// renews step-up. Only a password typed in this request counts as a new proof.
func TestAcceptInvitation_ExistingUserProof(t *testing.T) {
	t.Parallel()

	sessionAuthTime := invRouteNow.Add(-acceptRouteSessionAge)
	cases := map[string]struct {
		authorization string
		body          string
		wantAuthTime  time.Time
	}{
		"password":                              {"", acceptRoutePasswordBody, invRouteNow},
		"dashboard session":                     {acceptRouteBearer(acceptRouteUserBearer), acceptRouteEmptyBody, sessionAuthTime},
		"dashboard session with password":       {acceptRouteBearer(acceptRouteUserBearer), acceptRoutePasswordBody, sessionAuthTime},
		"refused access token with password":    {acceptRouteBearer(acceptRouteRefusedBearer), acceptRoutePasswordBody, invRouteNow},
		"session of another user with password": {acceptRouteBearer(acceptRouteOtherBearer), acceptRoutePasswordBody, invRouteNow},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := acceptRouteNewWorld(t)
			w.invite(acceptRouteUserEmail)
			before := w.store.users[w.userID].PasswordHash

			acceptRouteAssertTokenPair(t, w.accept(acceptRouteInviteToken, tc.authorization, tc.body), tc.wantAuthTime)

			if w.store.users[w.userID].PasswordHash != before {
				t.Error("accepting changed the password of an existing user")
			}
			if _, ok := w.store.memberships[invRouteMemberKey{w.invitingID, w.userID}]; !ok {
				t.Error("the invitee did not join the merchant")
			}
		})
	}
}

func TestAcceptInvitation_ExistingUserWithoutProofIsRefused(t *testing.T) {
	t.Parallel()

	secretKey := domain.FormatToken(invRouteSecretKeyPrefix, invRouteKeySecret)
	cases := map[string]struct {
		authorization string
		opts          []acceptRouteOption
	}{
		"no credential":            {"", nil},
		"refused access token":     {acceptRouteBearer(acceptRouteRefusedBearer), nil},
		"another scheme":           {"Basic " + acceptRouteUserBearer, nil},
		"empty bearer":             {"Bearer ", nil},
		"session of another user":  {acceptRouteBearer(acceptRouteOtherBearer), nil},
		"platform session":         {acceptRouteBearer(acceptRoutePlatformBearer), nil},
		"api key":                  {acceptRouteBearer(secretKey), nil},
		"no signing keys, session": {acceptRouteBearer(acceptRouteUserBearer), []acceptRouteOption{acceptRouteWithoutSigningKeys}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := acceptRouteNewWorld(t, tc.opts...)
			id := w.invite(acceptRouteUserEmail)

			rec := w.accept(acceptRouteInviteToken, tc.authorization, acceptRouteEmptyBody)
			invRouteAssertProblem(t, rec, http.StatusUnauthorized, acceptRouteCodeAuthReq)
			w.assertPending(t, id)
		})
	}
}

// Decision 8: a disabled user is refused like a wrong password, and the
// invitation is not spent.
func TestAcceptInvitation_WrongPasswordAndDisabledUserAnswerTheSame(t *testing.T) {
	t.Parallel()

	refuse := func(t *testing.T, disabled bool, body string) string {
		t.Helper()
		w := acceptRouteNewWorld(t)
		id := w.invite(acceptRouteUserEmail)
		if disabled {
			w.disableUser()
		}
		rec := w.accept(acceptRouteInviteToken, "", body)
		invRouteAssertProblem(t, rec, http.StatusUnauthorized, acceptRouteCodeBadCreds)
		w.assertPending(t, id)
		return rec.Body.String()
	}

	wrongPassword := refuse(t, false, acceptRouteWrongPassBody)
	if got := refuse(t, true, acceptRoutePasswordBody); got != wrongPassword {
		t.Errorf("disabled user with the correct password answers %s, want %s", got, wrongPassword)
	}
	if got := refuse(t, true, acceptRouteWrongPassBody); got != wrongPassword {
		t.Errorf("disabled user with a wrong password answers %s, want %s", got, wrongPassword)
	}
}

func TestAcceptInvitation_UnavailableInvitationsAnswerTheSame410(t *testing.T) {
	t.Parallel()

	past := invRouteNow.Add(-time.Minute)
	cases := map[string]struct {
		token string
		seed  func(*acceptRouteWorld)
	}{
		"missing token": {"", func(*acceptRouteWorld) {}},
		"unknown token": {acceptRouteUnknownToken, func(w *acceptRouteWorld) { w.invite(acceptRouteNewEmail) }},
		"expired": {acceptRouteInviteToken, func(w *acceptRouteWorld) {
			w.invite(acceptRouteNewEmail, func(i *domain.Invitation) { i.ExpiresAt = past })
		}},
		"revoked": {acceptRouteInviteToken, func(w *acceptRouteWorld) {
			w.invite(acceptRouteNewEmail, func(i *domain.Invitation) { i.RevokedAt = &past })
		}},
		"consumed": {acceptRouteInviteToken, func(w *acceptRouteWorld) {
			w.invite(acceptRouteNewEmail, func(i *domain.Invitation) { i.AcceptedAt = &past })
		}},
		"suspended merchant": {acceptRouteInviteToken, func(w *acceptRouteWorld) {
			w.invite(acceptRouteNewEmail, func(i *domain.Invitation) { i.MerchantID = w.suspendedID })
		}},
		"already a member": {acceptRouteInviteToken, func(w *acceptRouteWorld) {
			w.invite(acceptRouteUserEmail, func(i *domain.Invitation) { i.MerchantID = w.homeID })
		}},
		"owner invitation for a removed member": {acceptRouteInviteToken, func(w *acceptRouteWorld) {
			w.invite(acceptRouteUserEmail, func(i *domain.Invitation) { i.Role = domain.RoleOwner })
			w.store.memberships[invRouteMemberKey{w.invitingID, w.userID}] = domain.Membership{
				MerchantID: w.invitingID, UserID: w.userID, Role: domain.RoleViewer, Status: domain.MembershipRemoved,
			}
		}},
	}
	var mu sync.Mutex
	bodies := make(map[string]string)
	t.Run("cases", func(t *testing.T) {
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w := acceptRouteNewWorld(t)
				tc.seed(w)
				rec := w.accept(tc.token, "", acceptRouteNewUserBody)
				invRouteAssertProblem(t, rec, http.StatusGone, invRouteCodeUnavailable)
				mu.Lock()
				defer mu.Unlock()
				bodies[rec.Body.String()] = name
			})
		}
	})
	if len(bodies) != 1 {
		t.Errorf("unavailable invitations are distinguishable: %v", bodies)
	}
}

func TestAcceptInvitation_IsSingleUse(t *testing.T) {
	t.Parallel()
	w := acceptRouteNewWorld(t)
	w.invite(acceptRouteNewEmail)

	acceptRouteAssertTokenPair(t, w.accept(acceptRouteInviteToken, "", acceptRouteNewUserBody), invRouteNow)
	invRouteAssertProblem(t, w.accept(acceptRouteInviteToken, "", acceptRouteNewUserBody), http.StatusGone, invRouteCodeUnavailable)
}

// Races the transaction reports with a conflict sentinel of the stores.
func TestAcceptInvitation_LostRacesAnswer410(t *testing.T) {
	t.Parallel()

	for name, sentinel := range map[string]error{
		"email taken meanwhile":  domain.ErrUserEmailExists,
		"joined meanwhile":       domain.ErrMembershipExists,
		"merchant got an owner":  domain.ErrMerchantOwnerExists,
		"token claimed by other": domain.ErrInvitationUnavailable,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := acceptRouteNewWorld(t)
			w.invite(acceptRouteNewEmail)
			w.store.txErr = sentinel
			invRouteAssertProblem(t, w.accept(acceptRouteInviteToken, "", acceptRouteNewUserBody), http.StatusGone, invRouteCodeUnavailable)
		})
	}
}

func TestAcceptInvitation_RejectsInvalidBodies(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"empty":              "",
		"null":               "null",
		"array":              "[]",
		"malformed":          `{"name":`,
		"wrong type":         `{"name":1,"password":"` + acceptRoutePassword + `"}`,
		"unknown field":      `{"name":"` + acceptRouteName + `","password":"` + acceptRoutePassword + `","role":"owner"}`,
		"trailing object":    acceptRouteNewUserBody + `{}`,
		"oversized":          `{"name":"` + acceptRouteName + `","password":"` + acceptRoutePassword + `"` + strings.Repeat(" ", invRouteMaxBodyBytes) + `}`,
		"missing name":       acceptRoutePasswordBody,
		"blank name":         `{"name":"  ","password":"` + acceptRoutePassword + `"}`,
		"name with control":  `{"name":"a\u0000b","password":"` + acceptRoutePassword + `"}`,
		"name too long":      `{"name":"` + strings.Repeat("n", acceptRouteMaxNameRunes+1) + `","password":"` + acceptRoutePassword + `"}`,
		"missing password":   `{"name":"` + acceptRouteName + `"}`,
		"password too short": `{"name":"` + acceptRouteName + `","password":"` + acceptRouteShortPass + `"}`,
		"password too long":  `{"name":"` + acceptRouteName + `","password":"` + strings.Repeat("p", acceptRouteMaxPassRunes+1) + `"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := acceptRouteNewWorld(t)
			id := w.invite(acceptRouteNewEmail)
			invRouteAssertProblem(t, w.accept(acceptRouteInviteToken, "", body), http.StatusBadRequest, invRouteCodeValidationError)
			w.assertPending(t, id)
		})
	}

	// A session needs no field, so only the decoder can refuse these.
	for name, body := range map[string]string{"session with empty body": "", "session with null": "null"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := acceptRouteNewWorld(t)
			id := w.invite(acceptRouteUserEmail)
			rec := w.accept(acceptRouteInviteToken, acceptRouteBearer(acceptRouteUserBearer), body)
			invRouteAssertProblem(t, rec, http.StatusBadRequest, invRouteCodeValidationError)
			w.assertPending(t, id)
		})
	}
}

// A store failure while the bearer token is checked is an outage, not a
// refused token: it must not turn into a request for the password.
func TestAcceptInvitation_InternalFailuresAnswer500(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		authorization string
		arrange       func(*acceptRouteWorld)
	}{
		"transaction": {"", func(w *acceptRouteWorld) { w.store.txErr = errInvRouteStoreDown }},
		"session": {acceptRouteBearer(acceptRouteUserBearer), func(w *acceptRouteWorld) {
			w.users.getByIDErr = errInvRouteStoreDown
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := acceptRouteNewWorld(t)
			id := w.invite(acceptRouteUserEmail)
			tc.arrange(w)
			rec := w.accept(acceptRouteInviteToken, tc.authorization, acceptRoutePasswordBody)
			invRouteAssertProblem(t, rec, http.StatusInternalServerError, invRouteCodeInternal)
			if strings.Contains(rec.Body.String(), errInvRouteStoreDown.Error()) {
				t.Errorf("500 exposes its cause: %s", rec.Body)
			}
			w.assertPending(t, id)
		})
	}
}

// Not parallel: it replaces the default logger.
func TestAcceptInvitation_LogsAndProblemsNeverContainSecrets(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	secrets := []string{
		acceptRouteInviteToken, acceptRouteUnknownToken, acceptRoutePassword, acceptRouteWrongPass, acceptRouteShortPass,
		acceptRouteUserBearer, acceptRouteRefusedBearer, acceptRouteName, acceptRouteNewEmail, acceptRouteUserEmail,
	}
	shortPassBody := `{"name":"` + acceptRouteName + `","password":"` + acceptRouteShortPass + `"}`
	steps := []struct {
		name, email, token, authorization, body string
		arrange                                 func(*acceptRouteWorld)
		want                                    int
	}{
		{name: "410", email: acceptRouteNewEmail, token: acceptRouteUnknownToken, body: acceptRouteNewUserBody, want: http.StatusGone},
		{name: "400", email: acceptRouteNewEmail, token: acceptRouteInviteToken, body: shortPassBody, want: http.StatusBadRequest},
		{
			name: "401 without proof", email: acceptRouteUserEmail, token: acceptRouteInviteToken,
			authorization: acceptRouteBearer(acceptRouteRefusedBearer), body: acceptRouteEmptyBody, want: http.StatusUnauthorized,
		},
		{name: "401 wrong password", email: acceptRouteUserEmail, token: acceptRouteInviteToken, body: acceptRouteWrongPassBody, want: http.StatusUnauthorized},
		{
			name: "500 transaction", email: acceptRouteNewEmail, token: acceptRouteInviteToken, body: acceptRouteNewUserBody,
			arrange: func(w *acceptRouteWorld) { w.store.txErr = errInvRouteStoreDown }, want: http.StatusInternalServerError,
		},
		{
			name: "500 session", email: acceptRouteUserEmail, token: acceptRouteInviteToken,
			authorization: acceptRouteBearer(acceptRouteUserBearer), body: acceptRoutePasswordBody,
			arrange: func(w *acceptRouteWorld) { w.users.getByIDErr = errInvRouteStoreDown }, want: http.StatusInternalServerError,
		},
	}
	for _, step := range steps {
		logs.Reset()
		w := acceptRouteNewWorld(t)
		w.invite(step.email)
		if step.arrange != nil {
			step.arrange(w)
		}
		rec := w.accept(step.token, step.authorization, step.body)
		if rec.Code != step.want {
			t.Fatalf("%s: status = %d, want %d; body=%s", step.name, rec.Code, step.want, rec.Body)
		}
		logged := logs.String()
		if !strings.Contains(logged, acceptRoutePattern) {
			t.Errorf("%s: http.problem does not carry the route pattern: %s", step.name, logged)
		}
		if step.want == http.StatusInternalServerError && !strings.Contains(logged, errInvRouteStoreDown.Error()) {
			t.Errorf("%s: the cause of the 500 was not logged: %s", step.name, logged)
		}
		for _, secret := range secrets {
			if strings.Contains(logged, secret) {
				t.Errorf("%s: log leaks %q: %s", step.name, secret, logged)
			}
			if strings.Contains(rec.Body.String(), secret) {
				t.Errorf("%s: response leaks %q: %s", step.name, secret, rec.Body)
			}
		}
	}
}

func TestInvitationSessionResolver_SessionOfAGoneUserIsNoSession(t *testing.T) {
	t.Parallel()
	w := acceptRouteNewWorld(t)
	id := w.invite(acceptRouteUserEmail)
	w.users.getByIDErr = domain.ErrUserNotFound

	rec := w.accept(acceptRouteInviteToken, acceptRouteBearer(acceptRouteUserBearer), acceptRouteEmptyBody)
	invRouteAssertProblem(t, rec, http.StatusUnauthorized, acceptRouteCodeAuthReq)
	w.assertPending(t, id)
}

func TestMount_AcceptRouteNeedsBothDependencies(t *testing.T) {
	t.Parallel()

	guard := httpapi.NewAuthenticator(nil, nil, nil).RequireAccess
	for name, deps := range map[string]httpapi.Deps{
		"no session resolver": {RequireAccess: guard, RateLimits: unlimitedRateLimits(), AcceptInvitation: &application.AcceptInvitationUseCase{}},
		"no use case":         {RequireAccess: guard, RateLimits: unlimitedRateLimits(), InvitationSessions: httpapi.NewInvitationSessionResolver(nil)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := chi.NewRouter()
			httpapi.Mount(r, deps)
			err := chi.Walk(r, func(_, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
				if route == acceptRoutePattern {
					return errors.New("the accept route is mounted")
				}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
}
