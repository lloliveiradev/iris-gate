//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Repository integration tests (phase 08 plan tests R1 to R5). Identity tables
// have no row-level security (Option B), so these tests are what proves that a
// merchant-scoped read never returns another merchant's rows.
//
// With IRIS_APP_DATABASE_URL set, the tests run as iris_app, the role the API
// uses, on a database `make migrate` already brought up to date; every value
// they write is unique, so they share that database with its other rows.
// Without it they fall back to a throwaway schema on DATABASE_URL (the go-libs
// CI job, which has no service roles). Without either, they skip.

const appDatabaseURLEnv = "IRIS_APP_DATABASE_URL"

// Fake values. None is a real credential.
const (
	fixtureEmailDomain     = "@example.com"
	fixtureTokenHashPrefix = "fixture-sha256-"
	fixtureActor           = "user:fixture"
	fixturePasswordHash    = "fixture-argon2id-password-hash"
	// fixtureArgon2idHash opens like an Argon2id PHC string. It is not a real hash.
	fixtureArgon2idHash = "$argon2id$fixture-password-hash"
	// fixtureArgon2idHashNext replaces fixtureArgon2idHash in a reset. It is not a real hash.
	fixtureArgon2idHashNext = "$argon2id$fixture-password-hash-next"
	fixtureUserName         = "Fixture User"
	// fixtureAPIKeyPrefixLead starts every generated key prefix; prefixes are
	// at most 32 characters.
	fixtureAPIKeyPrefixLead = "fx"
	apiKeyPrefixRandomChars = 30
	documentDigits          = 14
	// documentUpperBound is 10^documentDigits.
	documentUpperBound     = 100_000_000_000_000
	fixtureRestrictedScope = "payments.read"
)

// Lifetimes of the tokens and invitations the tests create.
const (
	invitationTTL     = 72 * time.Hour
	refreshTokenTTL   = 7 * 24 * time.Hour
	passwordResetTTL  = time.Hour
	apiKeyRollOverlap = 24 * time.Hour
)

// newRepositoryPool returns the pool the repository tests run on (see the
// comment at the top of this file).
func newRepositoryPool(ctx context.Context, t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(appDatabaseURLEnv)
	if url == "" {
		if os.Getenv(databaseURLEnv) == "" {
			t.Skipf("neither %s nor %s set", appDatabaseURLEnv, databaseURLEnv)
		}
		pool := newSchemaPool(ctx, t)
		migrateAll(ctx, t, pool)
		return pool
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect as iris_app: %v", err)
	}
	t.Cleanup(pool.Close)
	// refresh_tokens.auth_time is the last identity migration (0011).
	var migrated bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'refresh_tokens' AND column_name = 'auth_time')`).Scan(&migrated); err != nil {
		t.Fatalf("check migrations: %v", err)
	}
	if !migrated {
		t.Fatalf("%s points at a database without migration 0011; run make migrate", appDatabaseURLEnv)
	}
	return pool
}

// testNow is a timestamp Postgres stores without loss (microseconds).
func testNow() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func uniqueEmail() string { return "user-" + uuid.NewString() + fixtureEmailDomain }

func uniqueTokenHash() string { return fixtureTokenHashPrefix + uuid.NewString() }

func uniqueAPIKeyPrefix() string {
	return fixtureAPIKeyPrefixLead + strings.ReplaceAll(uuid.NewString(), "-", "")[:apiKeyPrefixRandomChars]
}

func uniqueDocument() string {
	return fmt.Sprintf("%0*d", documentDigits, rand.Int64N(documentUpperBound))
}

// requireEqual compares two domain values once every time field is in UTC:
// pgx returns timestamps in the local zone.
func requireEqual[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(inUTC(got), inUTC(want)) {
		t.Errorf("%s =\n  %+v\nwant\n  %+v", what, got, want)
	}
}

// inUTC returns a copy of the struct v with its time.Time and *time.Time
// fields converted to UTC.
func inUTC[T any](v T) T {
	rv := reflect.ValueOf(&v).Elem()
	for i := range rv.NumField() {
		field := rv.Field(i)
		switch value := field.Interface().(type) {
		case time.Time:
			field.Set(reflect.ValueOf(value.UTC()))
		case *time.Time:
			if value != nil {
				utc := value.UTC()
				field.Set(reflect.ValueOf(&utc))
			}
		}
	}
	return v
}

func requireErrorIs(t *testing.T, what string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s: err = %v, want %v", what, err, want)
	}
}

func createMerchant(ctx context.Context, t *testing.T, pool *pgxpool.Pool) domain.Merchant {
	t.Helper()
	m, err := domain.NewMerchant(uuid.New(), fixtureLegalName, uniqueDocument(), fixtureContactEmail, testNow())
	if err != nil {
		t.Fatalf("NewMerchant: %v", err)
	}
	if err := pgstore.New(pool).Create(ctx, m); err != nil {
		t.Fatalf("create merchant: %v", err)
	}
	return m
}

func createUser(ctx context.Context, t *testing.T, pool *pgxpool.Pool) domain.User {
	t.Helper()
	u, err := domain.NewUser(uuid.New(), uniqueEmail(), testNow())
	if err != nil {
		t.Fatalf("NewUser: %v", err)
	}
	if err := pgstore.NewUsersRepo(pool).Create(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return u
}

func createMembership(ctx context.Context, t *testing.T, repo *pgstore.MembershipsRepo, merchantID, userID uuid.UUID, role domain.Role) domain.Membership {
	t.Helper()
	m, err := domain.NewMembership(merchantID, userID, role, testNow())
	if err != nil {
		t.Fatalf("NewMembership: %v", err)
	}
	if err := repo.Create(ctx, m); err != nil {
		t.Fatalf("create membership: %v", err)
	}
	return m
}

func createInvitation(ctx context.Context, t *testing.T, repo *pgstore.InvitationsRepo, merchantID uuid.UUID, createdAt time.Time) domain.Invitation {
	t.Helper()
	inv, err := domain.NewInvitation(uuid.New(), merchantID, uniqueEmail(), domain.RoleDeveloper,
		uniqueTokenHash(), fixtureActor, createdAt.Add(invitationTTL), createdAt)
	if err != nil {
		t.Fatalf("NewInvitation: %v", err)
	}
	if err := repo.Create(ctx, inv); err != nil {
		t.Fatalf("create invitation: %v", err)
	}
	return inv
}

// TestIntegration_Users_CreateAndLoad covers R1 for users: a user round-trips
// with and without its optional columns, and email lookups ignore case.
func TestIntegration_Users_CreateAndLoad(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewUsersRepo(pool)

	bare := createUser(ctx, t, pool)
	got, err := repo.GetByID(ctx, bare.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	requireEqual(t, "user without name or password", got, bare)
	var nameIsNull, hashIsNull bool
	if err := pool.QueryRow(ctx, `SELECT name IS NULL, password_hash IS NULL FROM users WHERE id = $1`, bare.ID).
		Scan(&nameIsNull, &hashIsNull); err != nil {
		t.Fatalf("read optional columns: %v", err)
	}
	if !nameIsNull || !hashIsNull {
		t.Errorf("name IS NULL = %t, password_hash IS NULL = %t; want both NULL", nameIsNull, hashIsNull)
	}

	full, err := domain.NewUser(uuid.New(), uniqueEmail(), testNow())
	if err != nil {
		t.Fatalf("NewUser: %v", err)
	}
	verifiedAt := full.CreatedAt.Add(time.Minute)
	full.Name, full.PasswordHash = fixtureUserName, fixturePasswordHash
	full.EmailVerifiedAt, full.PasswordChangedAt, full.LastLoginAt = &verifiedAt, &verifiedAt, &verifiedAt
	if err := repo.Create(ctx, full); err != nil {
		t.Fatalf("create user: %v", err)
	}
	got, err = repo.GetByEmail(ctx, strings.ToUpper(full.Email))
	if err != nil {
		t.Fatalf("GetByEmail in upper case: %v", err)
	}
	requireEqual(t, "user with every column", got, full)

	_, err = repo.GetByID(ctx, uuid.New())
	requireErrorIs(t, "unknown id", err, domain.ErrUserNotFound)
	_, err = repo.GetByEmail(ctx, uniqueEmail())
	requireErrorIs(t, "unknown email", err, domain.ErrUserNotFound)
}

// TestIntegration_Users_RejectATakenEmail covers R1: the email is unique
// whatever its case.
func TestIntegration_Users_RejectATakenEmail(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	existing := createUser(ctx, t, pool)

	again, err := domain.NewUser(uuid.New(), strings.ToUpper(existing.Email), testNow())
	if err != nil {
		t.Fatalf("NewUser: %v", err)
	}
	err = pgstore.NewUsersRepo(pool).Create(ctx, again)
	requireErrorIs(t, "same email in another case", err, domain.ErrUserEmailExists)
}

// TestIntegration_PlatformStaff_CreateAndLoad covers R1 for platform staff.
func TestIntegration_PlatformStaff_CreateAndLoad(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewPlatformStaffRepo(pool)
	admin, other := createUser(ctx, t, pool), createUser(ctx, t, pool)

	staff, err := domain.NewPlatformStaff(admin.ID, domain.PlatformAdmin, testNow())
	if err != nil {
		t.Fatalf("NewPlatformStaff: %v", err)
	}
	if err := repo.Create(ctx, staff); err != nil {
		t.Fatalf("create staff: %v", err)
	}
	got, err := repo.GetByUserID(ctx, admin.ID)
	if err != nil {
		t.Fatalf("GetByUserID: %v", err)
	}
	requireEqual(t, "platform staff", got, staff)

	err = repo.Create(ctx, staff)
	requireErrorIs(t, "second staff row for the user", err, domain.ErrPlatformStaffExists)
	_, err = repo.GetByUserID(ctx, other.ID)
	requireErrorIs(t, "user who is not staff", err, domain.ErrPlatformStaffNotFound)
}

// TestIntegration_RefreshTokens_CreateAndLoadByHash covers R2 for refresh
// tokens, including a rotated token that points at its replacement.
func TestIntegration_RefreshTokens_CreateAndLoadByHash(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewRefreshTokensRepo(pool)
	user := createUser(ctx, t, pool)
	merchant := createMerchant(ctx, t, pool)
	familyID, now := uuid.New(), testNow()

	newToken := func() domain.RefreshToken {
		t.Helper()
		rt, err := domain.NewRefreshToken(domain.RefreshTokenParams{
			ID: uuid.New(), UserID: user.ID, FamilyID: familyID, Audience: domain.AudienceDashboard,
			MerchantID: merchant.ID, TokenHash: uniqueTokenHash(), AuthTime: now, ExpiresAt: now.Add(refreshTokenTTL),
		}, now)
		if err != nil {
			t.Fatalf("NewRefreshToken: %v", err)
		}
		return rt
	}
	replacement, rotated := newToken(), newToken()
	rotatedAt := now.Add(time.Minute)
	rotated.ReplacedBy, rotated.RotatedAt, rotated.RevokedAt = &replacement.ID, &rotatedAt, &rotatedAt
	for _, rt := range []domain.RefreshToken{replacement, rotated} {
		if err := repo.Create(ctx, rt); err != nil {
			t.Fatalf("create refresh token: %v", err)
		}
	}

	for name, want := range map[string]domain.RefreshToken{"replacement": replacement, "rotated": rotated} {
		got, err := repo.GetByTokenHash(ctx, want.TokenHash)
		if err != nil {
			t.Fatalf("GetByTokenHash %s: %v", name, err)
		}
		requireEqual(t, name+" token", got, want)
	}
	_, err := repo.GetByTokenHash(ctx, uniqueTokenHash())
	requireErrorIs(t, "unknown hash", err, domain.ErrRefreshTokenNotFound)
}

// TestIntegration_UserTokens_LoadByPurposeAndHash covers R2 for user tokens:
// a token is found only under its own purpose.
func TestIntegration_UserTokens_LoadByPurposeAndHash(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewUserTokensRepo(pool)
	user := createUser(ctx, t, pool)
	now := testNow()

	token, err := domain.NewUserToken(uuid.New(), user.ID, domain.UserTokenPasswordReset, uniqueTokenHash(), now.Add(passwordResetTTL), now)
	if err != nil {
		t.Fatalf("NewUserToken: %v", err)
	}
	if err := repo.Create(ctx, token); err != nil {
		t.Fatalf("create user token: %v", err)
	}

	got, err := repo.GetByTokenHash(ctx, domain.UserTokenPasswordReset, token.TokenHash)
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	requireEqual(t, "user token", got, token)

	for _, purpose := range []domain.UserTokenPurpose{domain.UserTokenEmailVerification, domain.UserTokenPasswordSetup} {
		_, err := repo.GetByTokenHash(ctx, purpose, token.TokenHash)
		requireErrorIs(t, "token under purpose "+string(purpose), err, domain.ErrUserTokenNotFound)
	}
	_, err = repo.GetByTokenHash(ctx, domain.UserTokenPasswordReset, uniqueTokenHash())
	requireErrorIs(t, "unknown hash", err, domain.ErrUserTokenNotFound)
}

// TestIntegration_Memberships_ScopedToMerchant covers R3: merchant-scoped
// reads return only that merchant's memberships, the user listing spans
// merchants, and removed memberships are left out of both listings.
func TestIntegration_Memberships_ScopedToMerchant(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	merchantA, merchantB := createMerchant(ctx, t, pool), createMerchant(ctx, t, pool)
	shared, onlyA, removed := createUser(ctx, t, pool), createUser(ctx, t, pool), createUser(ctx, t, pool)

	sharedInA := createMembership(ctx, t, repo, merchantA.ID, shared.ID, domain.RoleOwner)
	onlyAInA := createMembership(ctx, t, repo, merchantA.ID, onlyA.ID, domain.RoleViewer)
	sharedInB := createMembership(ctx, t, repo, merchantB.ID, shared.ID, domain.RoleAdmin)
	removedInA, err := domain.NewMembership(merchantA.ID, removed.ID, domain.RoleDeveloper, testNow())
	if err != nil {
		t.Fatalf("NewMembership: %v", err)
	}
	removedInA.Status = domain.MembershipRemoved
	if err := repo.Create(ctx, removedInA); err != nil {
		t.Fatalf("create removed membership: %v", err)
	}

	got, err := repo.Get(ctx, merchantB.ID, shared.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	requireEqual(t, "membership in B", got, sharedInB)
	got, err = repo.Get(ctx, merchantA.ID, removed.ID)
	if err != nil {
		t.Fatalf("Get removed: %v", err)
	}
	requireEqual(t, "removed membership", got, removedInA)
	_, err = repo.Get(ctx, merchantB.ID, onlyA.ID)
	requireErrorIs(t, "member of A read under B", err, domain.ErrMembershipNotFound)

	listed := func(list []domain.Membership, err error) []domain.Membership {
		t.Helper()
		if err != nil {
			t.Fatalf("list memberships: %v", err)
		}
		return list
	}
	requireMembers(t, "active members of A", listed(repo.ListActiveByMerchant(ctx, merchantA.ID)), sharedInA, onlyAInA)
	requireMembers(t, "active members of B", listed(repo.ListActiveByMerchant(ctx, merchantB.ID)), sharedInB)
	requireMembers(t, "memberships of the shared user", listed(repo.ListActiveByUser(ctx, shared.ID)), sharedInA, sharedInB)
	requireMembers(t, "memberships of the user only in A", listed(repo.ListActiveByUser(ctx, onlyA.ID)), onlyAInA)
	requireMembers(t, "memberships of the removed user", listed(repo.ListActiveByUser(ctx, removed.ID)))
}

// requireMembers compares a listing with want, ignoring order.
func requireMembers(t *testing.T, what string, got []domain.Membership, want ...domain.Membership) {
	t.Helper()
	key := func(m domain.Membership) string { return m.MerchantID.String() + "/" + m.UserID.String() }
	sortByKey := func(list []domain.Membership) {
		slices.SortFunc(list, func(a, b domain.Membership) int { return strings.Compare(key(a), key(b)) })
	}
	sortByKey(got)
	sortByKey(want)
	if len(got) != len(want) {
		t.Errorf("%s: got %d memberships %+v, want %d %+v", what, len(got), got, len(want), want)
		return
	}
	for i := range got {
		requireEqual(t, what, got[i], want[i])
	}
}

// TestIntegration_Memberships_RejectConflicts covers R3: a user has one
// membership per merchant, and a merchant one active owner.
func TestIntegration_Memberships_RejectConflicts(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewMembershipsRepo(pool)
	merchant := createMerchant(ctx, t, pool)
	owner, viewer, other := createUser(ctx, t, pool), createUser(ctx, t, pool), createUser(ctx, t, pool)
	createMembership(ctx, t, repo, merchant.ID, owner.ID, domain.RoleOwner)

	// A viewer, so the duplicate breaks only the primary key and not the
	// one-owner index as well.
	viewerMembership := createMembership(ctx, t, repo, merchant.ID, viewer.ID, domain.RoleViewer)
	err := repo.Create(ctx, viewerMembership)
	requireErrorIs(t, "second membership of the user", err, domain.ErrMembershipExists)

	secondOwner, err := domain.NewMembership(merchant.ID, other.ID, domain.RoleOwner, testNow())
	if err != nil {
		t.Fatalf("NewMembership: %v", err)
	}
	err = repo.Create(ctx, secondOwner)
	requireErrorIs(t, "second active owner", err, domain.ErrMerchantOwnerExists)
}

// TestIntegration_Invitations_ScopedToMerchant covers R4: reads by id and
// listings return only the merchant's invitations; the token lookup spans
// merchants.
func TestIntegration_Invitations_ScopedToMerchant(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.NewInvitationsRepo(pool)
	merchantA, merchantB := createMerchant(ctx, t, pool), createMerchant(ctx, t, pool)
	now := testNow()

	olderA := createInvitation(ctx, t, repo, merchantA.ID, now)
	newerA := createInvitation(ctx, t, repo, merchantA.ID, now.Add(time.Second))
	inB := createInvitation(ctx, t, repo, merchantB.ID, now)

	got, err := repo.GetByID(ctx, merchantA.ID, olderA.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	requireEqual(t, "invitation of A", got, olderA)
	_, err = repo.GetByID(ctx, merchantA.ID, inB.ID)
	requireErrorIs(t, "invitation of B read under A", err, domain.ErrInvitationNotFound)
	_, err = repo.GetByID(ctx, merchantB.ID, olderA.ID)
	requireErrorIs(t, "invitation of A read under B", err, domain.ErrInvitationNotFound)

	listA, err := repo.ListByMerchant(ctx, merchantA.ID)
	if err != nil {
		t.Fatalf("ListByMerchant A: %v", err)
	}
	if len(listA) != 2 {
		t.Fatalf("invitations of A = %+v, want 2", listA)
	}
	requireEqual(t, "newest invitation of A", listA[0], newerA)
	requireEqual(t, "oldest invitation of A", listA[1], olderA)
	listB, err := repo.ListByMerchant(ctx, merchantB.ID)
	if err != nil {
		t.Fatalf("ListByMerchant B: %v", err)
	}
	if len(listB) != 1 {
		t.Fatalf("invitations of B = %+v, want 1", listB)
	}
	requireEqual(t, "invitation of B", listB[0], inB)

	got, err = repo.GetByTokenHash(ctx, inB.TokenHash)
	if err != nil {
		t.Fatalf("GetByTokenHash: %v", err)
	}
	requireEqual(t, "invitation by token", got, inB)
	_, err = repo.GetByTokenHash(ctx, uniqueTokenHash())
	requireErrorIs(t, "unknown token hash", err, domain.ErrInvitationNotFound)
}

// TestIntegration_Merchants_OnboardingRoundTrip covers R5 for the merchant
// columns 0006 adds.
func TestIntegration_Merchants_OnboardingRoundTrip(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.New(pool)

	salesLed := createMerchant(ctx, t, pool)
	approvedAt := testNow()
	selfSignup, err := domain.NewMerchant(uuid.New(), fixtureLegalName, uniqueDocument(), fixtureContactEmail, approvedAt)
	if err != nil {
		t.Fatalf("NewMerchant: %v", err)
	}
	selfSignup.Onboarding, selfSignup.Status, selfSignup.ApprovedAt = domain.MerchantSelfSignup, domain.MerchantActive, &approvedAt
	if err := repo.Create(ctx, selfSignup); err != nil {
		t.Fatalf("create self-signup merchant: %v", err)
	}

	for _, want := range []domain.Merchant{salesLed, selfSignup} {
		got, err := repo.GetByID(ctx, want.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		requireEqual(t, string(want.Onboarding)+" merchant", got, want)
	}
}

// TestIntegration_APIKeys_KindsRoundTrip covers R5 for API keys: every kind
// round-trips with its name, actor and expiry, and a publishable key is stored
// without a hash while the other kinds cannot be.
func TestIntegration_APIKeys_KindsRoundTrip(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	repo := pgstore.New(pool)
	merchant := createMerchant(ctx, t, pool)
	now := testNow()
	expiresAt := now.Add(apiKeyRollOverlap)

	newKey := func(kind domain.APIKeyKind, hash string, scopes []string) domain.APIKey {
		return domain.APIKey{
			ID: uuid.New(), MerchantID: merchant.ID, Kind: kind, Name: string(kind) + " key",
			Prefix: uniqueAPIKeyPrefix(), Hash: hash, Status: domain.APIKeyActive, Scopes: scopes,
			CreatedByActor: fixtureActor, CreatedAt: now,
		}
	}
	secret := newKey(domain.APIKeySecret, fixtureKeyHash, []string{})
	secret.ExpiresAt = &expiresAt
	restricted := newKey(domain.APIKeyRestricted, fixtureKeyHash, []string{fixtureRestrictedScope})
	publishable := newKey(domain.APIKeyPublishable, "", []string{})
	for _, k := range []domain.APIKey{secret, restricted, publishable} {
		if err := repo.CreateAPIKey(ctx, k); err != nil {
			t.Fatalf("create %s key: %v", k.Kind, err)
		}
		got, err := repo.GetAPIKeyByPrefix(ctx, k.Prefix)
		if err != nil {
			t.Fatalf("GetAPIKeyByPrefix %s: %v", k.Kind, err)
		}
		requireEqual(t, string(k.Kind)+" key", got, k)
	}

	var hashIsNull bool
	if err := pool.QueryRow(ctx, `SELECT hash IS NULL FROM api_keys WHERE id = $1`, publishable.ID).Scan(&hashIsNull); err != nil {
		t.Fatalf("read publishable hash: %v", err)
	}
	if !hashIsNull {
		t.Error("publishable key hash is not NULL")
	}

	for name, k := range map[string]domain.APIKey{
		"secret key without a hash":   newKey(domain.APIKeySecret, "", []string{}),
		"publishable key with a hash": newKey(domain.APIKeyPublishable, fixtureKeyHash, []string{}),
	} {
		err := repo.CreateAPIKey(ctx, k)
		requireViolation(t, name, err, sqlStateCheckViolation, hashMatchesKindCheck)
	}
}

type integrationFixedClock struct{ now time.Time }

func (c integrationFixedClock) Now() time.Time { return c.now }

// TestIntegration_APIKeys_ScopedToMerchant proves that APIKeysRepo.GetByID
// filters by merchant_id (returning ErrAPIKeyNotFound for both a missing id
// and another merchant's id), GetByPrefix stays pre-merchant, and
// RevokeAPIKeyUseCase revokes only the owning merchant's key idempotently.
func TestIntegration_APIKeys_ScopedToMerchant(t *testing.T) {
	ctx := testContext(t)
	pool := newRepositoryPool(ctx, t)
	_, keys := pgstore.New(pool).Repos()
	merchantA, merchantB := createMerchant(ctx, t, pool), createMerchant(ctx, t, pool)
	now := testNow()

	keyA := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantA.ID, Kind: domain.APIKeySecret, Name: domain.LegacyAPIKeyName,
		Prefix: uniqueAPIKeyPrefix(), Hash: fixtureKeyHash, Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedByActor: fixtureActor, CreatedAt: now,
	}
	pubA := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantA.ID, Kind: domain.APIKeyPublishable, Name: domain.LegacyAPIKeyName,
		Prefix: uniqueAPIKeyPrefix(), Hash: "", Status: domain.APIKeyActive,
		Scopes: []string{}, CreatedByActor: fixtureActor, CreatedAt: now,
	}
	keyB := domain.APIKey{
		ID: uuid.New(), MerchantID: merchantB.ID, Kind: domain.APIKeyRestricted, Name: domain.LegacyAPIKeyName,
		Prefix: uniqueAPIKeyPrefix(), Hash: fixtureKeyHash, Status: domain.APIKeyActive,
		Scopes: []string{fixtureRestrictedScope}, CreatedByActor: fixtureActor, CreatedAt: now,
	}
	for _, k := range []domain.APIKey{keyA, pubA, keyB} {
		if err := keys.Create(ctx, k); err != nil {
			t.Fatalf("create %s key: %v", k.Kind, err)
		}
	}

	gotA, err := keys.GetByID(ctx, merchantA.ID, keyA.ID)
	if err != nil {
		t.Fatalf("GetByID A: %v", err)
	}
	requireEqual(t, "secret key of A", gotA, keyA)

	gotPubA, err := keys.GetByID(ctx, merchantA.ID, pubA.ID)
	if err != nil {
		t.Fatalf("GetByID publishable A: %v", err)
	}
	requireEqual(t, "publishable key of A", gotPubA, pubA)

	_, err = keys.GetByID(ctx, merchantA.ID, keyB.ID)
	requireErrorIs(t, "key of B read under A", err, domain.ErrAPIKeyNotFound)
	_, err = keys.GetByID(ctx, merchantB.ID, keyA.ID)
	requireErrorIs(t, "key of A read under B", err, domain.ErrAPIKeyNotFound)
	_, err = keys.GetByID(ctx, merchantA.ID, uuid.New())
	requireErrorIs(t, "unknown key id", err, domain.ErrAPIKeyNotFound)

	gotByPrefix, err := keys.GetByPrefix(ctx, keyB.Prefix)
	if err != nil {
		t.Fatalf("GetByPrefix B: %v", err)
	}
	requireEqual(t, "key of B by prefix", gotByPrefix, keyB)

	revokedAt := now.Add(time.Minute)
	_, err = keys.Revoke(ctx, merchantA.ID, keyB.ID, revokedAt)
	requireErrorIs(t, "direct repo revoke key of B under A", err, domain.ErrAPIKeyNotFound)

	revokeUC := application.NewRevokeAPIKeyUseCase(keys, integrationFixedClock{now: revokedAt})
	_, err = revokeUC.Execute(ctx, merchantA.ID, keyB.ID)
	requireErrorIs(t, "revoke key of B under A", err, domain.ErrAPIKeyNotFound)

	stillActiveB, err := keys.GetByID(ctx, merchantB.ID, keyB.ID)
	if err != nil {
		t.Fatalf("reload key B: %v", err)
	}
	if stillActiveB.Status != domain.APIKeyActive {
		t.Fatalf("key B status = %q, want active", stillActiveB.Status)
	}

	revokedA, err := revokeUC.Execute(ctx, merchantA.ID, keyA.ID)
	if err != nil {
		t.Fatalf("revoke key A: %v", err)
	}
	if revokedA.Status != domain.APIKeyRevoked || revokedA.RevokedAt == nil || !revokedA.RevokedAt.UTC().Equal(revokedAt) {
		t.Fatalf("revoked key A = %+v, want revoked at %v", revokedA, revokedAt)
	}

	repeatA, err := keys.Revoke(ctx, merchantA.ID, keyA.ID, revokedAt.Add(time.Hour))
	if err != nil {
		t.Fatalf("repeat revoke key A: %v", err)
	}
	if repeatA.RevokedAt == nil || !repeatA.RevokedAt.UTC().Equal(revokedAt) {
		t.Fatalf("repeat revoke RevokedAt = %v, want original %v", repeatA.RevokedAt, revokedAt)
	}
}
