package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/apps/api/internal/httpapi"
	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identitydomain "github.com/iris-gate/iris-gate/libs/identity/domain"
	identityhttp "github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
	paymentsapp "github.com/iris-gate/iris-gate/libs/payments/application"
	paymentsdomain "github.com/iris-gate/iris-gate/libs/payments/domain"
	paymentshttp "github.com/iris-gate/iris-gate/libs/payments/infra/httpapi"
	"github.com/iris-gate/iris-gate/libs/payments/infra/idempotency"
	"github.com/iris-gate/iris-gate/libs/payments/testfixtures"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
	"github.com/iris-gate/iris-gate/libs/shared/httproute"
)

// Fake values of the cross-tenant suite. None is a real credential.
const (
	fakeKeySecret         = "fixture-key-secret"
	fakeKeyPrefixA        = "prefixmerchanta0"
	fakeKeyPrefixB        = "prefixmerchantb0"
	fakePubKeyPrefixB     = "prefixpubb000000"
	fakeContactEmail      = "merchant@example.test"
	idempotencyScope      = "create_payment_intent"
	idempotencyHeader     = "Idempotency-Key"
	idempotencyKeyA       = "idem-key-merchant-a-0001"
	createIntentBody      = `{"amount":{"amount_cents":1000,"currency":"BRL"},"card_token":"` + testfixtures.TokenApproved + `"}`
	notFoundProblem       = "payment_intent_not_found"
	memberNotFoundCode    = "not_found"
	changeMemberRoleBody  = `{"role":"viewer"}`
	memberOwnerAEmail     = "owner.a@example.test"
	memberDevAEmail       = "dev.a@example.test"
	insufficientScopeCode = "insufficient_scope"
	wrongAudienceCode     = "wrong_audience"
	auditActionMerchant   = "api_key.created"
	auditActionPlatform   = "staff.granted"
	inviteEmailA          = "invite.a@example.test"
	inviteEmailB          = "invite.b@example.test"
	inviteEmailCross      = "invite.cross@example.test"
	inviteTokenFixture    = "fixture-cross-tenant-invite-token"
	inviteAcceptURLBase   = "https://app.example.test/en/invitations"
	inviteNotFoundCode    = "not_found"
	managedKeyPrefixA     = "prefixmanageda00"
	managedKeyPrefixB     = "prefixmanagedb00"
	issuedKeyPrefix       = "prefixissued0000"
	fakeKeyHash           = "fixture-key-hash"
	createAPIKeyFields    = `"kind":"secret","name":"cross-tenant"}`
	createAPIKeyBody      = `{` + createAPIKeyFields
	apiKeyNotFoundCode    = "not_found"
	reauthenticationCode  = "reauthentication_required"
	crossTenantHelpMsg    = "tenant-scoped route %s has no cross-tenant case; add it to crossTenantProbes"
)

// crossTenantProbe is how the cross-tenant suite exercises one tenant-scoped
// route as merchant B against merchant A's data.
type crossTenantProbe int

const (
	// probeForeignResource calls the route on merchant A's `{id}` and expects
	// the same 404 as for an id that does not exist.
	probeForeignResource crossTenantProbe = iota + 1
	// probeTenantRead calls a parameterless read and expects none of merchant
	// A's ids in the answer.
	probeTenantRead
	// probeSelfRead is a probeTenantRead that must also answer merchant B's
	// own id.
	probeSelfRead
	// probeAuditRead calls GET /v1/audit-events as merchant B and expects
	// merchant B's event without merchant A's or platform (merchant_id IS NULL)
	// events.
	probeAuditRead
	// probeMembersRead calls GET /v1/members as merchant B's owner and expects
	// merchant B's owner without any user id of merchant A.
	probeMembersRead
	// probeForeignMemberPatch calls PATCH /v1/members/{user_id} on merchant A's
	// member as merchant B's owner and expects the same 404 as for a missing id.
	probeForeignMemberPatch
	// probeForeignMemberDelete calls DELETE /v1/members/{user_id} on merchant
	// A's member as merchant B's owner and expects the same 404 as for a
	// missing id.
	probeForeignMemberDelete
	// probeForeignTransfer calls POST /v1/members/transfer-ownership targeting
	// merchant A's member as merchant B's owner and expects the same 404 as
	// for a missing id.
	probeForeignTransfer
	// probeInvitationsRead calls GET /v1/invitations as merchant B's owner and
	// expects merchant B's invitation without merchant A's.
	probeInvitationsRead
	// probeCreateInvitation calls POST /v1/invitations as merchant B's owner
	// and expects the new invitation to belong to merchant B.
	probeCreateInvitation
	// probeForeignInvitationRevoke calls POST /v1/invitations/{id}/revoke on
	// merchant A's invitation as merchant B's owner and expects the same 404
	// as for a missing id.
	probeForeignInvitationRevoke
	// probeAPIKeysRead calls GET /v1/api-keys as merchant B's owner and expects
	// merchant B's key without merchant A's.
	probeAPIKeysRead
	// probeCreateAPIKey calls POST /v1/api-keys as merchant B's owner and
	// expects the new key to belong to merchant B.
	probeCreateAPIKey
	// probeForeignAPIKey calls a POST /v1/api-keys/{id} action on merchant A's
	// key as merchant B's owner and expects the same 404 as for a missing id.
	probeForeignAPIKey
	// probeCreate creates a resource with merchant A's idempotency key and
	// expects it to belong to merchant B.
	probeCreate
)

// crossTenantProbes holds one case per tenant-scoped route, keyed by
// RouteSpec.Key(). A tenant-scoped route of the registry without a case here
// fails REG2, so a new route cannot skip the suite.
var crossTenantProbes = map[string]crossTenantProbe{
	identityhttp.RouteMe.Key():                     probeSelfRead,
	identityhttp.RouteListMembers.Key():            probeMembersRead,
	identityhttp.RouteChangeMemberRole.Key():       probeForeignMemberPatch,
	identityhttp.RouteRemoveMember.Key():           probeForeignMemberDelete,
	identityhttp.RouteTransferOwnership.Key():      probeForeignTransfer,
	identityhttp.RouteListInvitations.Key():        probeInvitationsRead,
	identityhttp.RouteCreateInvitation.Key():       probeCreateInvitation,
	identityhttp.RouteRevokeInvitation.Key():       probeForeignInvitationRevoke,
	identityhttp.RouteListAPIKeys.Key():            probeAPIKeysRead,
	identityhttp.RouteCreateAPIKey.Key():           probeCreateAPIKey,
	identityhttp.RouteRollAPIKey.Key():             probeForeignAPIKey,
	identityhttp.RouteRevokeAPIKey.Key():           probeForeignAPIKey,
	identityhttp.RouteListAuditEvents.Key():        probeAuditRead,
	paymentshttp.RouteListPaymentIntents.Key():     probeTenantRead,
	paymentshttp.RouteCreatePaymentIntent.Key():    probeCreate,
	paymentshttp.RouteGetPaymentIntent.Key():       probeForeignResource,
	paymentshttp.RouteAuthorizePaymentIntent.Key(): probeForeignResource,
	paymentshttp.RouteCapturePaymentIntent.Key():   probeForeignResource,
}

// ---------- identity stubs ----------

type keysByPrefix struct {
	identityapp.APIKeyRepo
	byPrefix map[string]identitydomain.APIKey
}

func (s keysByPrefix) GetByPrefix(_ context.Context, prefix string) (identitydomain.APIKey, error) {
	k, ok := s.byPrefix[prefix]
	if !ok {
		return identitydomain.APIKey{}, identitydomain.ErrAPIKeyNotFound
	}
	return k, nil
}

func (keysByPrefix) TouchLastUsed(context.Context, uuid.UUID, time.Time) error { return nil }

type merchantsByID struct {
	identityapp.MerchantRepo
	byID map[uuid.UUID]identitydomain.Merchant
}

func (s merchantsByID) GetByID(_ context.Context, id uuid.UUID) (identitydomain.Merchant, error) {
	m, ok := s.byID[id]
	if !ok {
		return identitydomain.Merchant{}, identitydomain.ErrMerchantNotFound
	}
	return m, nil
}

type acceptAnySecret struct{ identityapp.Hasher }

func (acceptAnySecret) Verify(string, string) (bool, error) { return true, nil }

func (acceptAnySecret) Hash(string) (string, error) { return fakeKeyHash, nil }

type stubTokenVerifier map[identitydomain.Audience]map[string]identityapp.AccessTokenClaims

func (v stubTokenVerifier) Verify(token string, audience identitydomain.Audience) (identityapp.AccessTokenClaims, error) {
	claims, ok := v[audience][token]
	if !ok {
		return identityapp.AccessTokenClaims{}, identitydomain.ErrAccessTokenInvalid
	}
	return claims, nil
}

type stubUserRepo struct {
	identityapp.UserRepo
	byID map[uuid.UUID]identitydomain.User
}

func (r stubUserRepo) GetByID(_ context.Context, id uuid.UUID) (identitydomain.User, error) {
	u, ok := r.byID[id]
	if !ok {
		return identitydomain.User{}, identitydomain.ErrUserNotFound
	}
	return u, nil
}

func (r stubUserRepo) GetByEmail(_ context.Context, email string) (identitydomain.User, error) {
	for _, u := range r.byID {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return identitydomain.User{}, identitydomain.ErrUserNotFound
}

type stubMembershipKey struct{ merchantID, userID uuid.UUID }

type tenantClock struct{ t time.Time }

func (c tenantClock) Now() time.Time { return c.t }

type memMemberships struct {
	mu    sync.Mutex
	byKey map[stubMembershipKey]identitydomain.Membership
	users stubUserRepo
}

func (r *memMemberships) Create(_ context.Context, m identitydomain.Membership) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byKey[stubMembershipKey{m.MerchantID, m.UserID}] = m
	return nil
}

func (r *memMemberships) Get(_ context.Context, merchantID, userID uuid.UUID) (identitydomain.Membership, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.byKey[stubMembershipKey{merchantID, userID}]
	if !ok {
		return identitydomain.Membership{}, identitydomain.ErrMembershipNotFound
	}
	return m, nil
}

func (r *memMemberships) ListActiveByMerchant(_ context.Context, merchantID uuid.UUID) ([]identitydomain.Membership, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []identitydomain.Membership
	for _, m := range r.byKey {
		if m.MerchantID == merchantID && m.Status == identitydomain.MembershipActive {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b identitydomain.Membership) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return bytes.Compare(a.UserID[:], b.UserID[:])
	})
	return out, nil
}

func (r *memMemberships) ListActiveByUser(_ context.Context, userID uuid.UUID) ([]identitydomain.Membership, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []identitydomain.Membership
	for _, m := range r.byKey {
		if m.UserID == userID && m.Status == identitydomain.MembershipActive {
			out = append(out, m)
		}
	}
	return out, nil
}

func (r *memMemberships) snapshot() map[stubMembershipKey]identitydomain.Membership {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.byKey)
}

func (r *memMemberships) InMembershipTx(
	ctx context.Context,
	merchantID uuid.UUID,
	fn func(ctx context.Context, tx identityapp.MembershipTx) error,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rows []identitydomain.Membership
	for _, m := range r.byKey {
		if m.MerchantID == merchantID {
			rows = append(rows, m)
		}
	}
	tx := &memMembershipTx{rows: rows, users: r.users}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	for _, m := range tx.rows {
		r.byKey[stubMembershipKey{m.MerchantID, m.UserID}] = m
	}
	return nil
}

type memMembershipTx struct {
	rows  []identitydomain.Membership
	users stubUserRepo
}

func (t *memMembershipTx) Raw() identityapp.Tx { return nil }

func (t *memMembershipTx) Membership(userID uuid.UUID) (identitydomain.Membership, error) {
	for _, m := range t.rows {
		if m.UserID == userID {
			return m, nil
		}
	}
	return identitydomain.Membership{}, identitydomain.ErrMembershipNotFound
}

func (t *memMembershipTx) User(ctx context.Context, userID uuid.UUID) (identitydomain.User, error) {
	return t.users.GetByID(ctx, userID)
}

func (t *memMembershipTx) ChangeRole(_ context.Context, userID uuid.UUID, role identitydomain.Role, now time.Time) (identitydomain.Membership, error) {
	return t.apply(userID, func(m *identitydomain.Membership) error { return m.ChangeRole(role, now) })
}

func (t *memMembershipTx) Remove(_ context.Context, userID uuid.UUID, now time.Time) (identitydomain.Membership, error) {
	return t.apply(userID, func(m *identitydomain.Membership) error { return m.Remove(now) })
}

func (t *memMembershipTx) Reactivate(_ context.Context, userID uuid.UUID, role identitydomain.Role, now time.Time) (identitydomain.Membership, error) {
	return t.apply(userID, func(m *identitydomain.Membership) error { return m.Reactivate(role, now) })
}

func (t *memMembershipTx) TransferOwnership(_ context.Context, expectedOwner, userID uuid.UUID, now time.Time) (identitydomain.Membership, identitydomain.Membership, error) {
	demoted, promoted, err := identitydomain.TransferOwnership(t.rows, expectedOwner, userID, now)
	if err != nil {
		return identitydomain.Membership{}, identitydomain.Membership{}, err
	}
	t.store(demoted)
	t.store(promoted)
	return demoted, promoted, nil
}

func (t *memMembershipTx) apply(userID uuid.UUID, fn func(*identitydomain.Membership) error) (identitydomain.Membership, error) {
	for i := range t.rows {
		if t.rows[i].UserID == userID {
			m := t.rows[i]
			if err := fn(&m); err != nil {
				return identitydomain.Membership{}, err
			}
			t.rows[i] = m
			return m, nil
		}
	}
	return identitydomain.Membership{}, identitydomain.ErrMembershipNotFound
}

func (t *memMembershipTx) store(m identitydomain.Membership) {
	for i := range t.rows {
		if t.rows[i].UserID == m.UserID {
			t.rows[i] = m
			return
		}
	}
}

type stubStaffRepo struct {
	identityapp.PlatformStaffRepo
	byUser map[uuid.UUID]identitydomain.PlatformStaff
}

func (r stubStaffRepo) GetByUserID(_ context.Context, userID uuid.UUID) (identitydomain.PlatformStaff, error) {
	s, ok := r.byUser[userID]
	if !ok {
		return identitydomain.PlatformStaff{}, identitydomain.ErrPlatformStaffNotFound
	}
	return s, nil
}

// memInvitations is an in-memory invitation store mirroring InvitationsRepo
// and InvitationTransactor.
type memInvitations struct {
	mu      sync.Mutex
	byID    map[uuid.UUID]identitydomain.Invitation
	users   stubUserRepo
	members *memMemberships
}

func (r *memInvitations) ListByMerchant(_ context.Context, merchantID uuid.UUID) ([]identitydomain.Invitation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []identitydomain.Invitation
	for _, inv := range r.byID {
		if inv.MerchantID == merchantID {
			out = append(out, inv)
		}
	}
	slices.SortFunc(out, func(a, b identitydomain.Invitation) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return bytes.Compare(b.ID[:], a.ID[:])
	})
	return out, nil
}

func (r *memInvitations) InInvitationTx(ctx context.Context, fn func(context.Context, identityapp.InvitationTx) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	snap := maps.Clone(r.byID)
	tx := &memInvitationTx{r: r}
	if err := fn(ctx, identityapp.InvitationTx{
		Writer:      tx,
		Pending:     tx,
		Revoker:     tx,
		Users:       r.users,
		Memberships: r.members,
		Raw:         nil,
	}); err != nil {
		r.byID = snap
		return err
	}
	return nil
}

func (r *memInvitations) snapshot() map[uuid.UUID]identitydomain.Invitation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.byID)
}

type memInvitationTx struct{ r *memInvitations }

func (t *memInvitationTx) Create(_ context.Context, inv identitydomain.Invitation) error {
	t.r.byID[inv.ID] = inv
	return nil
}

func (t *memInvitationTx) HasPendingInvitation(_ context.Context, merchantID uuid.UUID, email string, now time.Time) (bool, error) {
	for _, inv := range t.r.byID {
		if inv.MerchantID == merchantID && strings.EqualFold(inv.Email, email) && inv.Pending(now) {
			return true, nil
		}
	}
	return false, nil
}

func (t *memInvitationTx) RevokeByMerchant(_ context.Context, merchantID, id uuid.UUID, now time.Time) (identitydomain.Invitation, error) {
	inv, ok := t.r.byID[id]
	if !ok || inv.MerchantID != merchantID {
		return identitydomain.Invitation{}, identitydomain.ErrInvitationNotFound
	}
	if err := inv.Revoke(now); err != nil {
		return identitydomain.Invitation{}, err
	}
	t.r.byID[id] = inv
	return inv, nil
}

type staticInviteTokenGen struct{}

func (staticInviteTokenGen) NewOpaqueToken() (string, error) { return inviteTokenFixture, nil }

// memAPIKeys is an in-memory store of the API keys the management routes work
// on, scoped to the merchant as the Postgres adapters are. The keys that
// authenticate the suite's callers live in keysByPrefix.
type memAPIKeys struct {
	mu        sync.Mutex
	byID      map[uuid.UUID]identitydomain.APIKey
	merchants merchantsByID
}

func (r *memAPIKeys) snapshot() map[uuid.UUID]identitydomain.APIKey {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.byID)
}

func (r *memAPIKeys) GetByID(_ context.Context, merchantID, id uuid.UUID) (identitydomain.APIKey, error) {
	k, ok := r.snapshot()[id]
	if !ok || k.MerchantID != merchantID {
		return identitydomain.APIKey{}, identitydomain.ErrAPIKeyNotFound
	}
	return k, nil
}

func (r *memAPIKeys) LockByID(ctx context.Context, merchantID, id uuid.UUID) (identitydomain.APIKey, error) {
	return r.GetByID(ctx, merchantID, id)
}

func (r *memAPIKeys) ListByMerchant(_ context.Context, merchantID uuid.UUID) ([]identitydomain.APIKey, error) {
	var out []identitydomain.APIKey
	for _, k := range r.snapshot() {
		if k.MerchantID == merchantID {
			out = append(out, k)
		}
	}
	return out, nil
}

func (r *memAPIKeys) Create(_ context.Context, k identitydomain.APIKey) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byID[k.ID] = k
	return nil
}

func (r *memAPIKeys) SaveExpiry(ctx context.Context, merchantID, id uuid.UUID, expiresAt time.Time) error {
	k, err := r.GetByID(ctx, merchantID, id)
	if err != nil {
		return err
	}
	k.ExpiresAt = &expiresAt
	return r.Create(ctx, k)
}

func (r *memAPIKeys) Revoke(ctx context.Context, merchantID, id uuid.UUID, at time.Time) (identitydomain.APIKey, error) {
	k, err := r.GetByID(ctx, merchantID, id)
	if err != nil {
		return identitydomain.APIKey{}, err
	}
	revoked, _ := k.Revoke(at)
	return revoked, r.Create(ctx, revoked)
}

func (r *memAPIKeys) InIssueAPIKeyTx(ctx context.Context, fn func(context.Context, identityapp.IssueAPIKeyTx) error) error {
	return fn(ctx, identityapp.IssueAPIKeyTx{Merchants: r.merchants, Keys: r})
}

func (r *memAPIKeys) InAPIKeyLifecycleTx(ctx context.Context, fn func(context.Context, identityapp.APIKeyLifecycleTx) error) error {
	return fn(ctx, identityapp.APIKeyLifecycleTx{Keys: r})
}

type staticKeySecrets struct{}

func (staticKeySecrets) NewToken() (string, string, error) {
	return issuedKeyPrefix, fakeKeySecret, nil
}

// memAuditEvents is an in-memory AuditLog that mirrors AuditEventsRepo.ListByMerchant.
type memAuditEvents struct {
	mu     sync.Mutex
	events []identitydomain.AuditEvent
}

func (r *memAuditEvents) Append(_ context.Context, _ identityapp.Tx, e identitydomain.AuditEvent) (identitydomain.AuditEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return e, nil
}

func (r *memAuditEvents) ListByMerchant(_ context.Context, merchantID uuid.UUID, filter identityapp.AuditListFilter) ([]identitydomain.AuditEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []identitydomain.AuditEvent
	for _, e := range r.events {
		if e.MerchantID == nil || *e.MerchantID != merchantID {
			continue
		}
		if filter.Action != "" && e.Action != filter.Action {
			continue
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b identitydomain.AuditEvent) int {
		if !a.OccurredAt.Equal(b.OccurredAt) {
			if a.OccurredAt.After(b.OccurredAt) {
				return -1
			}
			return 1
		}
		return bytes.Compare(b.ID[:], a.ID[:])
	})
	if filter.After != nil {
		var after []identitydomain.AuditEvent
		for _, e := range out {
			if e.OccurredAt.Before(filter.After.OccurredAt) ||
				(e.OccurredAt.Equal(filter.After.OccurredAt) && bytes.Compare(e.ID[:], filter.After.ID[:]) < 0) {
				after = append(after, e)
			}
		}
		out = after
	}
	if limit := filter.FetchLimit(); len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ---------- payments in-memory adapters ----------

// memIntents is an in-memory PaymentIntentRepo that scopes every read to the
// merchant, as the Postgres adapter does.
type memIntents struct {
	mu      sync.Mutex
	intents map[uuid.UUID]paymentsdomain.PaymentIntent
	writes  int
}

func (r *memIntents) CreateWithOutbox(_ context.Context, p paymentsdomain.PaymentIntent, _ paymentsapp.OutboxMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.intents[p.ID] = p
	r.writes++
	return nil
}

func (r *memIntents) UpdateWithOutbox(_ context.Context, p paymentsdomain.PaymentIntent, _ paymentsapp.OutboxMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.intents[p.ID] = p
	r.writes++
	return nil
}

func (r *memIntents) GetByID(_ context.Context, merchantID, id uuid.UUID) (paymentsdomain.PaymentIntent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.intents[id]
	if !ok || p.MerchantID != merchantID {
		return paymentsdomain.PaymentIntent{}, paymentsdomain.ErrPaymentIntentNotFound
	}
	return p, nil
}

func (r *memIntents) ListByMerchant(_ context.Context, merchantID uuid.UUID, _ int) ([]paymentsdomain.PaymentIntent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []paymentsdomain.PaymentIntent
	for _, p := range r.intents {
		if p.MerchantID == merchantID {
			out = append(out, p)
		}
	}
	return out, nil
}

func (r *memIntents) snapshot() (map[uuid.UUID]paymentsdomain.PaymentIntent, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[uuid.UUID]paymentsdomain.PaymentIntent, len(r.intents))
	for id, p := range r.intents {
		out[id] = p
	}
	return out, r.writes
}

type memIdempotencyStore struct {
	mu      sync.Mutex
	records map[string]*idempotency.Record
}

func idempotencyRecordKey(m uuid.UUID, scope, key string) string {
	return m.String() + "|" + scope + "|" + key
}

func (s *memIdempotencyStore) Reserve(_ context.Context, m uuid.UUID, scope, key string, _ uuid.UUID, hash []byte) (*idempotency.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := idempotencyRecordKey(m, scope, key)
	if rec, ok := s.records[k]; ok {
		stored := *rec
		return &stored, nil
	}
	s.records[k] = &idempotency.Record{RequestHash: hash, InProgress: true}
	return nil, nil
}

func (s *memIdempotencyStore) Complete(_ context.Context, m uuid.UUID, scope, key string, _ uuid.UUID, status int, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.records[idempotencyRecordKey(m, scope, key)]
	rec.InProgress, rec.ResponseStatus, rec.ResponseBody = false, status, body
	return nil
}

func (s *memIdempotencyStore) Release(_ context.Context, m uuid.UUID, scope, key string, _ uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := idempotencyRecordKey(m, scope, key)
	if rec, ok := s.records[k]; ok && rec.InProgress {
		delete(s.records, k)
	}
	return nil
}

type countingAcquirer struct {
	paymentsapp.Acquirer // the operations these tests never call

	mu    sync.Mutex
	calls int
}

func (a *countingAcquirer) Authorize(_ context.Context, in paymentsapp.AuthorizeInput) (paymentsapp.AcquirerResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	return paymentsapp.AcquirerResult{AcquirerRef: "ref-" + in.IntentID.String(), Approved: true}, nil
}

// ---------- the world: the real router with two merchants ----------

type tenantWorld struct {
	router        http.Handler
	intents       *memIntents
	audit         *memAuditEvents
	members       *memMemberships
	invitations   *memInvitations
	apiKeys       *memAPIKeys
	acquirer      *countingAcquirer
	merchantA     uuid.UUID
	merchantB     uuid.UUID
	pendingID     uuid.UUID
	ownerAID      uuid.UUID
	memberAID     uuid.UUID
	ownerBID      uuid.UUID
	invA          identitydomain.Invitation
	invB          identitydomain.Invitation
	keyA          identitydomain.APIKey
	keyB          identitydomain.APIKey
	tokenA        string
	tokenB        string
	pubTokenB     string
	userTokens    map[string]string
	auditEventA   identitydomain.AuditEvent
	auditEventB   identitydomain.AuditEvent
	auditPlatform identitydomain.AuditEvent
}

// newTenantWorld builds the router of apps/api with the real access
// middleware, idempotency middleware, handlers and use cases over in-memory
// adapters, and two active merchants with one secret key each, plus role
// tokens and a publishable key for permission checks.
func newTenantWorld(t *testing.T) *tenantWorld {
	t.Helper()
	w := &tenantWorld{
		intents:    &memIntents{intents: map[uuid.UUID]paymentsdomain.PaymentIntent{}},
		audit:      &memAuditEvents{},
		acquirer:   &countingAcquirer{},
		merchantA:  uuid.New(),
		merchantB:  uuid.New(),
		pendingID:  uuid.New(),
		tokenA:     identitydomain.FormatToken(fakeKeyPrefixA, fakeKeySecret),
		tokenB:     identitydomain.FormatToken(fakeKeyPrefixB, fakeKeySecret),
		pubTokenB:  identitydomain.PublishableTokenScheme + "_" + fakePubKeyPrefixB,
		userTokens: map[string]string{},
	}

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	w.auditEventA = identitydomain.AuditEvent{
		ID: uuid.New(), MerchantID: &w.merchantA, Action: auditActionMerchant,
		EntityType: "api_key", EntityID: "audit-entity-merchant-a",
		Actor: actor.Actor{Type: actor.TypeUser, ID: uuid.NewString()}, OccurredAt: now,
	}
	w.auditEventB = identitydomain.AuditEvent{
		ID: uuid.New(), MerchantID: &w.merchantB, Action: auditActionMerchant,
		EntityType: "api_key", EntityID: "audit-entity-merchant-b",
		Actor: actor.Actor{Type: actor.TypeUser, ID: uuid.NewString()}, OccurredAt: now.Add(time.Second),
	}
	w.auditPlatform = identitydomain.AuditEvent{
		ID: uuid.New(), MerchantID: nil, Action: auditActionPlatform,
		EntityType: "platform_staff", EntityID: "audit-entity-platform-only",
		Actor: actor.Actor{Type: actor.TypeSystem, ID: "irisctl"}, OccurredAt: now.Add(2 * time.Second),
	}
	w.audit.events = []identitydomain.AuditEvent{w.auditEventA, w.auditEventB, w.auditPlatform}

	keys := keysByPrefix{byPrefix: map[string]identitydomain.APIKey{}}
	merchants := merchantsByID{byID: map[uuid.UUID]identitydomain.Merchant{}}
	for prefix, merchantID := range map[string]uuid.UUID{fakeKeyPrefixA: w.merchantA, fakeKeyPrefixB: w.merchantB} {
		// GET /v1/me encodes the contact email as an OpenAPI email, which
		// refuses an empty value.
		merchants.byID[merchantID] = identitydomain.Merchant{
			ID: merchantID, Status: identitydomain.MerchantActive, ContactEmail: fakeContactEmail,
		}
		keys.byPrefix[prefix] = identitydomain.APIKey{
			ID: uuid.New(), MerchantID: merchantID, Kind: identitydomain.APIKeySecret,
			Prefix: prefix, Status: identitydomain.APIKeyActive,
		}
	}
	merchants.byID[w.pendingID] = identitydomain.Merchant{
		ID: w.pendingID, Status: identitydomain.MerchantPending, ContactEmail: fakeContactEmail,
	}
	keys.byPrefix[fakePubKeyPrefixB] = identitydomain.APIKey{
		ID: uuid.New(), MerchantID: w.merchantB, Kind: identitydomain.APIKeyPublishable,
		Prefix: fakePubKeyPrefixB, Status: identitydomain.APIKeyActive,
	}

	users := stubUserRepo{byID: map[uuid.UUID]identitydomain.User{}}
	members := &memMemberships{byKey: map[stubMembershipKey]identitydomain.Membership{}, users: users}
	w.members = members
	invitations := &memInvitations{byID: map[uuid.UUID]identitydomain.Invitation{}, users: users, members: members}
	w.invitations = invitations
	w.invA = identitydomain.Invitation{
		ID: uuid.New(), MerchantID: w.merchantA, Email: inviteEmailA, Role: identitydomain.RoleViewer,
		TokenHash: identityapp.HashInvitationToken(inviteTokenFixture + "-a"), InvitedByActor: "user:" + uuid.NewString(),
		CreatedAt: now, ExpiresAt: now.Add(identitydomain.InvitationTTL),
	}
	w.invB = identitydomain.Invitation{
		ID: uuid.New(), MerchantID: w.merchantB, Email: inviteEmailB, Role: identitydomain.RoleViewer,
		TokenHash: identityapp.HashInvitationToken(inviteTokenFixture + "-b"), InvitedByActor: "user:" + uuid.NewString(),
		CreatedAt: now, ExpiresAt: now.Add(identitydomain.InvitationTTL),
	}
	invitations.byID[w.invA.ID] = w.invA
	invitations.byID[w.invB.ID] = w.invB
	managedKey := func(merchantID uuid.UUID, prefix string) identitydomain.APIKey {
		return identitydomain.APIKey{
			ID: uuid.New(), MerchantID: merchantID, Kind: identitydomain.APIKeySecret, Name: prefix, Prefix: prefix,
			Hash: fakeKeyHash, Status: identitydomain.APIKeyActive, CreatedAt: now,
		}
	}
	w.keyA, w.keyB = managedKey(w.merchantA, managedKeyPrefixA), managedKey(w.merchantB, managedKeyPrefixB)
	w.apiKeys = &memAPIKeys{
		byID:      map[uuid.UUID]identitydomain.APIKey{w.keyA.ID: w.keyA, w.keyB.ID: w.keyB},
		merchants: merchants,
	}
	staff := stubStaffRepo{byUser: map[uuid.UUID]identitydomain.PlatformStaff{}}
	verifier := stubTokenVerifier{
		identitydomain.AudienceDashboard: {},
		identitydomain.AudiencePlatform:  {},
	}
	addMemberWithAuthTime := func(name string, merchantID uuid.UUID, role identitydomain.Role, email string, authTime time.Time) uuid.UUID {
		uid := uuid.New()
		tok := "jwt-" + name
		users.byID[uid] = identitydomain.User{
			ID: uid, Name: name, Email: email, Status: identitydomain.UserActive,
		}
		members.byKey[stubMembershipKey{merchantID, uid}] = identitydomain.Membership{
			MerchantID: merchantID, UserID: uid, Role: role, Status: identitydomain.MembershipActive, CreatedAt: now,
		}
		verifier[identitydomain.AudienceDashboard][tok] = identityapp.AccessTokenClaims{
			UserID: uid, MerchantID: merchantID, SessionID: "sid-" + name, AuthTime: authTime,
		}
		w.userTokens[name] = tok
		return uid
	}
	addMember := func(name string, merchantID uuid.UUID, role identitydomain.Role) uuid.UUID {
		return addMemberWithAuthTime(name, merchantID, role, name+"@example.test", now)
	}
	w.ownerAID = addMemberWithAuthTime("owner_a", w.merchantA, identitydomain.RoleOwner, memberOwnerAEmail, now)
	w.memberAID = addMemberWithAuthTime("member_a", w.merchantA, identitydomain.RoleDeveloper, memberDevAEmail, now)
	for _, role := range []identitydomain.Role{
		identitydomain.RoleOwner, identitydomain.RoleAdmin, identitydomain.RoleDeveloper,
		identitydomain.RoleOperations, identitydomain.RoleRiskAnalyst, identitydomain.RoleViewer,
	} {
		uid := addMember(string(role), w.merchantB, role)
		if role == identitydomain.RoleOwner {
			w.ownerBID = uid
		}
	}
	addMember("pending_owner", w.pendingID, identitydomain.RoleOwner)
	verifier[identitydomain.AudienceDashboard]["jwt-owner_stale"] = identityapp.AccessTokenClaims{
		UserID: w.ownerBID, MerchantID: w.merchantB, SessionID: "sid-owner_stale", AuthTime: now.Add(-10 * time.Minute),
	}
	w.userTokens["owner_stale"] = "jwt-owner_stale"

	staffID := uuid.New()
	users.byID[staffID] = identitydomain.User{ID: staffID, Status: identitydomain.UserActive}
	staff.byUser[staffID] = identitydomain.PlatformStaff{UserID: staffID, Role: identitydomain.PlatformAdmin}
	verifier[identitydomain.AudiencePlatform]["jwt-platform"] = identityapp.AccessTokenClaims{
		UserID: staffID, SessionID: "sid-platform", AuthTime: now,
	}
	w.userTokens["platform"] = "jwt-platform"

	clock := tenantClock{t: now}
	auth := identityhttp.NewAuthenticator(
		identityapp.NewAuthenticateAPIKeyUseCase(keys, merchants, acceptAnySecret{}, clock),
		identityapp.NewAuthenticateAccessTokenUseCase(verifier, users, members, staff, merchants),
		clock,
	)
	paymentsClock, paymentsIDs := paymentsapp.SystemClock{}, paymentsapp.UUIDGen{}
	ids := identityapp.UUIDGen{}
	createInvitation, err := identityapp.NewInviteMemberUseCase(identityapp.InviteMemberDeps{
		Transactor:    invitations,
		Audit:         w.audit,
		Mail:          identityapp.NewFakeMailer(),
		Tokens:        staticInviteTokenGen{},
		IDs:           ids,
		Clock:         clock,
		Render:        mailer.InvitationMessage,
		AcceptURLBase: inviteAcceptURLBase,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewInviteMemberUseCase: %v", err)
	}
	createAPIKey, err := identityapp.NewIssueAPIKeyUseCase(identityapp.IssueAPIKeyDeps{
		Tx: w.apiKeys, Audit: w.audit, Hasher: acceptAnySecret{}, Secrets: staticKeySecrets{}, Clock: clock, IDs: ids,
	})
	if err != nil {
		t.Fatalf("NewIssueAPIKeyUseCase: %v", err)
	}
	w.router = mustRouter(t, httpapi.Mounters{
		// The JWKS, credential, login, refresh, logout, re-authentication,
		// switch-merchant, own-name, own-memberships, invitation-accept and
		// platform merchant routes are not tenant-scoped; they are wired only
		// because the router refuses a declared route that is not mounted.
		Identity: identityhttp.Deps{
			RequireAccess:        auth.RequireAccess,
			RateLimits:           unlimitedRateLimits(),
			JWKS:                 &tokens.KeySet{},
			SignUp:               &identityapp.SignUpUseCase{},
			VerifyEmail:          &identityapp.VerifyEmailUseCase{},
			ResendVerification:   &identityapp.ResendVerificationUseCase{},
			Login:                &identityapp.LoginUseCase{},
			RefreshSession:       &identityapp.RefreshSessionUseCase{},
			Logout:               &identityapp.LogoutUseCase{},
			RequestPasswordReset: &identityapp.RequestPasswordResetUseCase{},
			ConfirmPasswordReset: &identityapp.ConfirmPasswordResetUseCase{},
			ChangePassword:       &identityapp.ChangePasswordUseCase{},
			Reauthenticate:       &identityapp.ReauthenticateUseCase{},
			SwitchMerchant:       &identityapp.SwitchMerchantUseCase{},
			ChangeMyName:         &identityapp.ChangeMyNameUseCase{},
			ListMyMemberships:    &identityapp.ListMyMembershipsUseCase{},
			ListMembers:          identityapp.NewListMembersUseCase(members, users),
			ChangeMemberRole: identityapp.NewChangeMemberRoleUseCase(identityapp.ChangeMemberRoleDeps{
				Transactor: members, Audit: w.audit, IDs: ids, Clock: clock,
			}),
			RemoveMember: identityapp.NewRemoveMemberUseCase(identityapp.RemoveMemberDeps{
				Transactor: members, Audit: w.audit, IDs: ids, Clock: clock,
			}),
			TransferOwnership: identityapp.NewTransferOwnershipUseCase(identityapp.TransferOwnershipDeps{
				Transactor: members, Audit: w.audit, IDs: ids, Clock: clock,
			}),
			ListInvitations:  identityapp.NewListInvitationsUseCase(invitations, clock),
			CreateInvitation: createInvitation,
			RevokeInvitation: identityapp.NewRevokeInvitationUseCase(identityapp.RevokeInvitationDeps{
				Transactor: invitations, Audit: w.audit, IDs: ids, Clock: clock,
			}),
			AcceptInvitation:   &identityapp.AcceptInvitationUseCase{},
			InvitationSessions: identityhttp.NewInvitationSessionResolver(nil),
			ListAPIKeys:        identityapp.NewListAPIKeysUseCase(w.apiKeys, clock),
			CreateAPIKey:       createAPIKey,
			RollAPIKey: identityapp.NewRollAPIKeyUseCase(identityapp.RollAPIKeyDeps{
				Keys: w.apiKeys, Transactor: w.apiKeys, Audit: w.audit, Hasher: acceptAnySecret{},
				Secrets: staticKeySecrets{}, IDs: ids, Clock: clock,
			}),
			RevokeAPIKey: identityapp.NewRevokeAPIKeyUseCase(identityapp.RevokeAPIKeyDeps{
				Transactor: w.apiKeys, Audit: w.audit, IDs: ids, Clock: clock,
			}),
			ListAuditEvents:        identityapp.NewListAuditEventsUseCase(w.audit),
			ListPlatformMerchants:  &identityapp.ListPlatformMerchantsUseCase{},
			CreatePlatformMerchant: &identityapp.CreatePlatformMerchantUseCase{},
			ApproveMerchant:        &identityapp.ApproveMerchantUseCase{},
			SuspendMerchant:        &identityapp.SuspendMerchantUseCase{},
			ReactivateMerchant:     &identityapp.ReactivateMerchantUseCase{},
		},
		Payments: paymentshttp.Deps{
			CreatePaymentIntent: paymentsapp.NewCreatePaymentIntentUseCase(w.intents, paymentsClock, paymentsIDs),
			AuthorizePayment:    paymentsapp.NewAuthorizePaymentUseCase(w.intents, w.acquirer, paymentsClock, paymentsIDs),
			CapturePayment:      paymentsapp.NewCapturePaymentUseCase(w.intents, paymentsClock, paymentsIDs),
			Repo:                w.intents,
			RequireAccess:       auth.RequireAccess,
			IdempotencyMW: idempotency.Middleware(
				&memIdempotencyStore{records: map[string]*idempotency.Record{}}, idempotencyScope),
		},
	})
	return w
}

func (w *tenantWorld) do(method, path, token, idempotencyKey, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if idempotencyKey != "" {
		req.Header.Set(idempotencyHeader, idempotencyKey)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

type intentAnswer struct {
	ID         string `json:"id"`
	MerchantID string `json:"merchant_id"`
}

func (w *tenantWorld) createIntent(t *testing.T, token, idempotencyKey string) intentAnswer {
	t.Helper()
	rec := w.do(http.MethodPost, paymentshttp.RouteCreatePaymentIntent.Pattern, token, idempotencyKey, createIntentBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create intent: status %d body=%s", rec.Code, rec.Body)
	}
	var out intentAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode intent: %v body=%s", err, rec.Body)
	}
	return out
}

func problemTitle(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v body=%s", err, rec.Body)
	}
	return p.Title
}

// REG2: the cross-tenant suite, driven by the registry. For every
// tenant-scoped route, merchant B never reads or changes what belongs to
// merchant A:
//   - a route on one resource (`{id}`) answers 404 for A's id, exactly as for
//     an id that does not exist, and changes nothing;
//   - a read without a path parameter never returns A's ids;
//   - the create route writes under B's merchant, taken from the principal.
//
// Each route is probed by the case crossTenantProbes declares for its key,
// never by its shape. A tenant-scoped route without a case fails the test, and
// so does a case whose route is no longer a tenant-scoped route.
func TestCrossTenant_EveryTenantRouteIsIsolated(t *testing.T) {
	t.Parallel()

	world := newTenantWorld(t)
	intentA := world.createIntent(t, world.tokenA, idempotencyKeyA)
	if intentA.MerchantID != world.merchantA.String() {
		t.Fatalf("merchant A's intent belongs to %s", intentA.MerchantID)
	}
	before, writesBefore := world.intents.snapshot()
	membersBefore := world.members.snapshot()
	invitationsBefore := world.invitations.snapshot()
	apiKeysBefore := world.apiKeys.snapshot()
	auditBefore := len(world.audit.events)
	createdByB := 0
	invCreatedByB := 0
	apiKeysCreatedByB := 0

	probed := map[string]bool{}
	for _, spec := range mustRegistry(t).Specs() {
		if spec.TenantScope != httproute.ScopeTenant {
			continue
		}
		probe, ok := crossTenantProbes[spec.Key()]
		if !ok {
			t.Errorf(crossTenantHelpMsg, spec.Key())
			continue
		}
		probed[spec.Key()] = true
		switch probe {
		case probeForeignResource:
			world.probeForeignResource(t, spec, intentA)
		case probeTenantRead:
			world.probeTenantRead(t, spec, intentA)
		case probeSelfRead:
			body := world.probeTenantRead(t, spec, intentA)
			if !strings.Contains(body, world.merchantB.String()) {
				t.Errorf("%s as merchant B does not answer merchant B's id: %s", spec.Key(), body)
			}
		case probeAuditRead:
			world.probeAuditRead(t, spec, intentA)
		case probeMembersRead:
			world.probeMembersRead(t, spec)
		case probeForeignMemberPatch:
			world.probeForeignMember(t, spec, changeMemberRoleBody)
		case probeForeignMemberDelete:
			world.probeForeignMember(t, spec, "")
		case probeForeignTransfer:
			world.probeForeignTransfer(t, spec)
		case probeInvitationsRead:
			world.probeInvitationsRead(t, spec)
		case probeCreateInvitation:
			world.probeCreateInvitation(t, spec)
			invCreatedByB++
		case probeForeignInvitationRevoke:
			world.probeForeignInvitationRevoke(t, spec)
		case probeAPIKeysRead:
			world.probeAPIKeysRead(t, spec)
		case probeCreateAPIKey:
			world.probeCreateAPIKey(t, spec)
			apiKeysCreatedByB++
		case probeForeignAPIKey:
			world.probeForeignAPIKey(t, spec)
		case probeCreate:
			world.probeCreate(t, spec, intentA)
			createdByB++
		default:
			t.Errorf("%s: unknown cross-tenant probe %d", spec.Key(), probe)
		}
	}
	if len(probed) == 0 {
		t.Fatal("the registry declares no tenant-scoped route")
	}
	for key := range crossTenantProbes {
		if !probed[key] {
			t.Errorf("cross-tenant case %s matches no tenant-scoped route of the registry", key)
		}
	}

	// Zero side effect on merchant A, whatever merchant B called.
	after, writesAfter := world.intents.snapshot()
	if !reflect.DeepEqual(after[uuid.MustParse(intentA.ID)], before[uuid.MustParse(intentA.ID)]) {
		t.Errorf("merchant A's intent changed: %+v", after[uuid.MustParse(intentA.ID)])
	}
	if len(after) != len(before)+createdByB || writesAfter != writesBefore+createdByB {
		t.Errorf("merchant B's calls wrote %d intents and %d rows, want %d and %d",
			len(after)-len(before), writesAfter-writesBefore, createdByB, createdByB)
	}
	if !reflect.DeepEqual(world.members.snapshot(), membersBefore) {
		t.Errorf("cross-tenant probes modified memberships")
	}
	invAfter := world.invitations.snapshot()
	if !reflect.DeepEqual(invAfter[world.invA.ID], invitationsBefore[world.invA.ID]) {
		t.Errorf("merchant A's invitation changed: %+v", invAfter[world.invA.ID])
	}
	if len(invAfter) != len(invitationsBefore)+invCreatedByB {
		t.Errorf("merchant B's calls created %d invitations, want %d",
			len(invAfter)-len(invitationsBefore), invCreatedByB)
	}
	apiKeysAfter := world.apiKeys.snapshot()
	if !reflect.DeepEqual(apiKeysAfter[world.keyA.ID], apiKeysBefore[world.keyA.ID]) {
		t.Errorf("merchant A's API key changed: %+v", apiKeysAfter[world.keyA.ID])
	}
	if len(apiKeysAfter) != len(apiKeysBefore)+apiKeysCreatedByB {
		t.Errorf("merchant B's calls created %d API keys, want %d",
			len(apiKeysAfter)-len(apiKeysBefore), apiKeysCreatedByB)
	}
	if wantAudits := invCreatedByB + apiKeysCreatedByB; len(world.audit.events) != auditBefore+wantAudits {
		t.Errorf("cross-tenant probes appended %d audit events, want %d", len(world.audit.events)-auditBefore, wantAudits)
	}
	if world.acquirer.calls != 0 {
		t.Errorf("the acquirer was called %d times on behalf of the wrong merchant", world.acquirer.calls)
	}

	// The probes above are meaningful: merchant A reaches its own intent, its
	// own members, its own invitations, its own API keys and its own audit
	// events, without seeing merchant B or platform rows.
	ownAPIKeys := world.do(http.MethodGet, identityhttp.RouteListAPIKeys.Pattern, world.userTokens["owner_a"], "", "")
	if ownAPIKeys.Code != http.StatusOK || !strings.Contains(ownAPIKeys.Body.String(), world.keyA.ID.String()) {
		t.Errorf("merchant A reading its own API keys: status %d body=%s", ownAPIKeys.Code, ownAPIKeys.Body)
	}
	if strings.Contains(ownAPIKeys.Body.String(), world.keyB.ID.String()) || strings.Contains(ownAPIKeys.Body.String(), issuedKeyPrefix) {
		t.Errorf("merchant A API key listing leaked merchant B data: %s", ownAPIKeys.Body)
	}
	ownInvitations := world.do(http.MethodGet, identityhttp.RouteListInvitations.Pattern, world.userTokens["owner_a"], "", "")
	if ownInvitations.Code != http.StatusOK || !strings.Contains(ownInvitations.Body.String(), world.invA.ID.String()) {
		t.Errorf("merchant A reading its own invitations: status %d body=%s", ownInvitations.Code, ownInvitations.Body)
	}
	if strings.Contains(ownInvitations.Body.String(), world.invB.ID.String()) || strings.Contains(ownInvitations.Body.String(), inviteEmailB) {
		t.Errorf("merchant A invitations listing leaked merchant B data: %s", ownInvitations.Body)
	}
	ownMembers := world.do(http.MethodGet, identityhttp.RouteListMembers.Pattern, world.userTokens["owner_a"], "", "")
	if ownMembers.Code != http.StatusOK ||
		!strings.Contains(ownMembers.Body.String(), world.ownerAID.String()) ||
		!strings.Contains(ownMembers.Body.String(), world.memberAID.String()) {
		t.Errorf("merchant A reading its own members: status %d body=%s", ownMembers.Code, ownMembers.Body)
	}
	if strings.Contains(ownMembers.Body.String(), world.ownerBID.String()) {
		t.Errorf("merchant A members listing leaked merchant B owner: %s", ownMembers.Body)
	}
	own := world.do(http.MethodGet, strings.ReplaceAll(paymentshttp.RouteGetPaymentIntent.Pattern, idParam, intentA.ID), world.tokenA, "", "")
	if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), intentA.ID) {
		t.Errorf("merchant A reading its own intent: status %d body=%s", own.Code, own.Body)
	}
	ownAudit := world.do(http.MethodGet, identityhttp.RouteListAuditEvents.Pattern, world.tokenA, "", "")
	if ownAudit.Code != http.StatusOK || !strings.Contains(ownAudit.Body.String(), world.auditEventA.ID.String()) {
		t.Errorf("merchant A reading its own audit events: status %d body=%s", ownAudit.Code, ownAudit.Body)
	}
	for name, leaked := range map[string]string{
		"merchant B's audit event": world.auditEventB.ID.String(),
		"platform audit event":     world.auditPlatform.ID.String(),
	} {
		if strings.Contains(ownAudit.Body.String(), leaked) {
			t.Errorf("merchant A audit listing leaked %s: %s", name, ownAudit.Body)
		}
	}
}

// probeForeignResource calls spec on merchant A's intent as merchant B and
// expects the same 404 as for an id that does not exist.
func (w *tenantWorld) probeForeignResource(t *testing.T, spec httproute.RouteSpec, intentA intentAnswer) {
	t.Helper()
	foreign := w.do(spec.Method, strings.ReplaceAll(spec.Pattern, idParam, intentA.ID), w.tokenB, "", "")
	absent := w.do(spec.Method, strings.ReplaceAll(spec.Pattern, idParam, uuid.NewString()), w.tokenB, "", "")
	if foreign.Code != http.StatusNotFound || problemTitle(t, foreign) != notFoundProblem {
		t.Errorf("%s on merchant A's resource as merchant B: status %d body=%s, want 404 %s",
			spec.Key(), foreign.Code, foreign.Body, notFoundProblem)
	}
	if foreign.Code != absent.Code || foreign.Body.String() != absent.Body.String() {
		t.Errorf("%s: the answer for merchant A's id differs from the answer for a missing id:\n%s\n%s",
			spec.Key(), foreign.Body, absent.Body)
	}
}

// probeTenantRead calls a parameterless read as merchant B, expects 200 with
// none of merchant A's ids, and returns the body.
func (w *tenantWorld) probeTenantRead(t *testing.T, spec httproute.RouteSpec, intentA intentAnswer) string {
	t.Helper()
	rec := w.do(spec.Method, spec.Pattern, w.tokenB, "", "")
	if rec.Code != http.StatusOK {
		t.Errorf("%s as merchant B: status %d body=%s, want 200", spec.Key(), rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for name, leaked := range map[string]string{"merchant A's id": w.merchantA.String(), "merchant A's intent": intentA.ID} {
		if strings.Contains(body, leaked) {
			t.Errorf("%s as merchant B returned %s: %s", spec.Key(), name, body)
		}
	}
	return body
}

// probeCreate creates through spec as merchant B with the idempotency key
// merchant A already used (keys are per merchant) and expects a new intent of
// merchant B.
func (w *tenantWorld) probeCreate(t *testing.T, spec httproute.RouteSpec, intentA intentAnswer) {
	t.Helper()
	rec := w.do(spec.Method, spec.Pattern, w.tokenB, idempotencyKeyA, createIntentBody)
	if rec.Code != http.StatusCreated {
		t.Errorf("%s as merchant B: status %d body=%s, want 201", spec.Key(), rec.Code, rec.Body)
		return
	}
	var created intentAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode intent: %v body=%s", err, rec.Body)
	}
	if created.MerchantID != w.merchantB.String() || created.ID == intentA.ID {
		t.Errorf("%s as merchant B answered intent %s of merchant %s, want a new intent of merchant B",
			spec.Key(), created.ID, created.MerchantID)
	}
}

// probeAuditRead calls GET /v1/audit-events as merchant B and verifies it sees
// merchant B's own event and never merchant A's or platform (merchant_id IS
// NULL) events, even when filtering by a platform action.
func (w *tenantWorld) probeAuditRead(t *testing.T, spec httproute.RouteSpec, intentA intentAnswer) {
	t.Helper()
	body := w.probeTenantRead(t, spec, intentA)
	if !strings.Contains(body, w.auditEventB.ID.String()) {
		t.Errorf("%s as merchant B does not include merchant B's audit event %s: %s",
			spec.Key(), w.auditEventB.ID, body)
	}
	for name, leaked := range map[string]string{
		"merchant A's audit event":  w.auditEventA.ID.String(),
		"merchant A's audit entity": w.auditEventA.EntityID,
		"platform audit event":      w.auditPlatform.ID.String(),
		"platform audit entity":     w.auditPlatform.EntityID,
	} {
		if strings.Contains(body, leaked) {
			t.Errorf("%s as merchant B leaked %s: %s", spec.Key(), name, body)
		}
	}

	platformFiltered := w.do(spec.Method, spec.Pattern+"?action="+auditActionPlatform, w.tokenB, "", "")
	if platformFiltered.Code != http.StatusOK {
		t.Errorf("%s?action=%s as merchant B: status %d body=%s, want 200",
			spec.Key(), auditActionPlatform, platformFiltered.Code, platformFiltered.Body)
	}
	if strings.Contains(platformFiltered.Body.String(), w.auditPlatform.ID.String()) {
		t.Errorf("%s?action=%s as merchant B leaked platform event: %s",
			spec.Key(), auditActionPlatform, platformFiltered.Body)
	}

	// A cursor is only a keyset position, so one forged from merchant A's or a
	// platform event is well formed: merchant B gets 200 with its own older
	// rows and never the row the cursor was built from.
	for name, source := range map[string]identitydomain.AuditEvent{
		"merchant A's event": w.auditEventA,
		"platform event":     w.auditPlatform,
	} {
		cursor := identityapp.EncodeAuditCursor(identityapp.AuditCursor{OccurredAt: source.OccurredAt, ID: source.ID})
		rec := w.do(spec.Method, spec.Pattern+"?cursor="+cursor, w.tokenB, "", "")
		if rec.Code != http.StatusOK {
			t.Errorf("%s with a cursor from %s as merchant B: status %d body=%s, want 200",
				spec.Key(), name, rec.Code, rec.Body)
			continue
		}
		page := rec.Body.String()
		if strings.Contains(page, w.auditEventA.ID.String()) || strings.Contains(page, w.auditPlatform.ID.String()) {
			t.Errorf("%s with a cursor from %s as merchant B leaked a foreign or platform event: %s",
				spec.Key(), name, page)
		}
	}
}

// probeMembersRead calls GET /v1/members as merchant B's owner and verifies it
// sees merchant B's owner and never any user id of merchant A.
func (w *tenantWorld) probeMembersRead(t *testing.T, spec httproute.RouteSpec) {
	t.Helper()
	rec := w.do(spec.Method, spec.Pattern, w.userTokens["owner"], "", "")
	if rec.Code != http.StatusOK {
		t.Errorf("%s as merchant B owner: status %d body=%s, want 200", spec.Key(), rec.Code, rec.Body)
		return
	}
	body := rec.Body.String()
	if !strings.Contains(body, w.ownerBID.String()) {
		t.Errorf("%s as merchant B owner does not include merchant B owner %s: %s", spec.Key(), w.ownerBID, body)
	}
	for name, leaked := range map[string]string{
		"merchant A owner id":  w.ownerAID.String(),
		"merchant A member id": w.memberAID.String(),
		"merchant A id":        w.merchantA.String(),
	} {
		if strings.Contains(body, leaked) {
			t.Errorf("%s as merchant B owner leaked %s: %s", spec.Key(), name, body)
		}
	}
}

// probeForeignMember calls PATCH or DELETE /v1/members/{user_id} on merchant
// A's member as merchant B's owner and expects the same 404 as for a missing
// id.
func (w *tenantWorld) probeForeignMember(t *testing.T, spec httproute.RouteSpec, body string) {
	t.Helper()
	foreign := w.do(spec.Method, strings.ReplaceAll(spec.Pattern, userIDParam, w.memberAID.String()), w.userTokens["owner"], "", body)
	absent := w.do(spec.Method, strings.ReplaceAll(spec.Pattern, userIDParam, uuid.NewString()), w.userTokens["owner"], "", body)
	if foreign.Code != http.StatusNotFound || problemTitle(t, foreign) != memberNotFoundCode {
		t.Errorf("%s on merchant A's member as merchant B owner: status %d body=%s, want 404 %s",
			spec.Key(), foreign.Code, foreign.Body, memberNotFoundCode)
	}
	if foreign.Code != absent.Code || foreign.Body.String() != absent.Body.String() {
		t.Errorf("%s: the answer for merchant A's member differs from the answer for a missing member:\n%s\n%s",
			spec.Key(), foreign.Body, absent.Body)
	}
}

// probeForeignTransfer calls POST /v1/members/transfer-ownership targeting
// merchant A's member as merchant B's owner and expects the same 404 as for a
// missing id.
func (w *tenantWorld) probeForeignTransfer(t *testing.T, spec httproute.RouteSpec) {
	t.Helper()
	foreignBody := `{"target_user_id":"` + w.memberAID.String() + `"}`
	absentBody := `{"target_user_id":"` + uuid.NewString() + `"}`
	foreign := w.do(spec.Method, spec.Pattern, w.userTokens["owner"], "", foreignBody)
	absent := w.do(spec.Method, spec.Pattern, w.userTokens["owner"], "", absentBody)
	if foreign.Code != http.StatusNotFound || problemTitle(t, foreign) != memberNotFoundCode {
		t.Errorf("%s targeting merchant A's member as merchant B owner: status %d body=%s, want 404 %s",
			spec.Key(), foreign.Code, foreign.Body, memberNotFoundCode)
	}
	if foreign.Code != absent.Code || foreign.Body.String() != absent.Body.String() {
		t.Errorf("%s: the answer for merchant A's member differs from the answer for a missing member:\n%s\n%s",
			spec.Key(), foreign.Body, absent.Body)
	}
}

// REG1 + REG2: member routes require members.manage, allow pending merchants,
// enforce step-up on role change and ownership transfer, and answer 403
// insufficient_scope when an admin attempts ownership transfer.
func TestCrossTenant_MemberRoutesPermissions(t *testing.T) {
	t.Parallel()

	w := newTenantWorld(t)
	cases := []struct {
		name      string
		method    string
		path      string
		body      string
		token     string
		wantCode  int
		wantTitle string
	}{
		{"list owner", http.MethodGet, identityhttp.RouteListMembers.Pattern, "", w.userTokens["owner"], http.StatusOK, ""},
		{"list admin", http.MethodGet, identityhttp.RouteListMembers.Pattern, "", w.userTokens["admin"], http.StatusOK, ""},
		{"list pending owner", http.MethodGet, identityhttp.RouteListMembers.Pattern, "", w.userTokens["pending_owner"], http.StatusOK, ""},
		{"list developer denied", http.MethodGet, identityhttp.RouteListMembers.Pattern, "", w.userTokens["developer"], http.StatusForbidden, insufficientScopeCode},
		{"list secret key denied", http.MethodGet, identityhttp.RouteListMembers.Pattern, "", w.tokenB, http.StatusForbidden, insufficientScopeCode},
		{"list publishable key denied", http.MethodGet, identityhttp.RouteListMembers.Pattern, "", w.pubTokenB, http.StatusForbidden, insufficientScopeCode},
		{"list platform denied", http.MethodGet, identityhttp.RouteListMembers.Pattern, "", w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
		{"transfer stale step-up", http.MethodPost, identityhttp.RouteTransferOwnership.Pattern, `{"target_user_id":"` + uuid.NewString() + `"}`, w.userTokens["owner_stale"], http.StatusForbidden, "reauthentication_required"},
		{"patch stale step-up", http.MethodPatch, strings.ReplaceAll(identityhttp.RouteChangeMemberRole.Pattern, userIDParam, uuid.NewString()), changeMemberRoleBody, w.userTokens["owner_stale"], http.StatusForbidden, "reauthentication_required"},
		{"delete without step-up reaches lookup", http.MethodDelete, strings.ReplaceAll(identityhttp.RouteRemoveMember.Pattern, userIDParam, uuid.NewString()), "", w.userTokens["owner_stale"], http.StatusNotFound, memberNotFoundCode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.do(tc.method, tc.path, tc.token, "", tc.body)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantTitle != "" && problemTitle(t, rec) != tc.wantTitle {
				t.Fatalf("problem title = %q, want %q; body=%s", problemTitle(t, rec), tc.wantTitle, rec.Body)
			}
		})
	}

	t.Run("transfer admin denied leaves memberships and audit unchanged", func(t *testing.T) {
		t.Parallel()
		wAdm := newTenantWorld(t)
		beforeMembers := wAdm.members.snapshot()
		wAdm.audit.mu.Lock()
		beforeAudits := slices.Clone(wAdm.audit.events)
		wAdm.audit.mu.Unlock()

		rec := wAdm.do(http.MethodPost, identityhttp.RouteTransferOwnership.Pattern, wAdm.userTokens["admin"], "", `{"target_user_id":"`+uuid.NewString()+`"}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403; body=%s", rec.Code, rec.Body)
		}
		if got := problemTitle(t, rec); got != insufficientScopeCode {
			t.Fatalf("problem title = %q, want %q; body=%s", got, insufficientScopeCode, rec.Body)
		}
		if afterMembers := wAdm.members.snapshot(); !maps.Equal(afterMembers, beforeMembers) {
			t.Fatalf("memberships changed after denied transfer: got %+v, want %+v", afterMembers, beforeMembers)
		}
		wAdm.audit.mu.Lock()
		afterAudits := slices.Clone(wAdm.audit.events)
		wAdm.audit.mu.Unlock()
		if !reflect.DeepEqual(afterAudits, beforeAudits) {
			t.Fatalf("audit events changed after denied transfer: got %d, want %d", len(afterAudits), len(beforeAudits))
		}
	})
}

// probeInvitationsRead calls GET /v1/invitations as merchant B's owner and
// verifies it sees merchant B's invitation and never merchant A's.
func (w *tenantWorld) probeInvitationsRead(t *testing.T, spec httproute.RouteSpec) {
	t.Helper()
	rec := w.do(spec.Method, spec.Pattern, w.userTokens["owner"], "", "")
	if rec.Code != http.StatusOK {
		t.Errorf("%s as merchant B owner: status %d body=%s, want 200", spec.Key(), rec.Code, rec.Body)
		return
	}
	body := rec.Body.String()
	if !strings.Contains(body, w.invB.ID.String()) {
		t.Errorf("%s as merchant B owner does not include merchant B invitation %s: %s", spec.Key(), w.invB.ID, body)
	}
	for name, leaked := range map[string]string{
		"merchant A invitation id":    w.invA.ID.String(),
		"merchant A invitation email": inviteEmailA,
		"merchant A id":               w.merchantA.String(),
	} {
		if strings.Contains(body, leaked) {
			t.Errorf("%s as merchant B owner leaked %s: %s", spec.Key(), name, body)
		}
	}
}

// probeCreateInvitation calls POST /v1/invitations as merchant B's owner using
// the same email pending on merchant A, verifying tenant isolation and that
// the created row belongs to merchant B.
func (w *tenantWorld) probeCreateInvitation(t *testing.T, spec httproute.RouteSpec) {
	t.Helper()
	body := `{"email":"` + inviteEmailA + `","role":"viewer"}`
	rec := w.do(spec.Method, spec.Pattern, w.userTokens["owner"], "", body)
	if rec.Code != http.StatusCreated {
		t.Errorf("%s as merchant B owner: status %d body=%s, want 201", spec.Key(), rec.Code, rec.Body)
		return
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode invitation: %v body=%s", err, rec.Body)
	}
	createdID, err := uuid.Parse(out.ID)
	if err != nil {
		t.Fatalf("parse invitation id: %v body=%s", err, rec.Body)
	}
	stored, ok := w.invitations.snapshot()[createdID]
	if !ok || stored.MerchantID != w.merchantB || createdID == w.invA.ID {
		t.Errorf("%s as merchant B owner stored invitation %s under merchant %s, want merchant B",
			spec.Key(), createdID, stored.MerchantID)
	}
}

// probeForeignInvitationRevoke calls POST /v1/invitations/{id}/revoke on
// merchant A's invitation as merchant B's owner and expects the same 404 as
// for a missing id.
func (w *tenantWorld) probeForeignInvitationRevoke(t *testing.T, spec httproute.RouteSpec) {
	t.Helper()
	foreign := w.do(spec.Method, strings.ReplaceAll(spec.Pattern, idParam, w.invA.ID.String()), w.userTokens["owner"], "", "")
	absent := w.do(spec.Method, strings.ReplaceAll(spec.Pattern, idParam, uuid.NewString()), w.userTokens["owner"], "", "")
	if foreign.Code != http.StatusNotFound || problemTitle(t, foreign) != inviteNotFoundCode {
		t.Errorf("%s on merchant A's invitation as merchant B owner: status %d body=%s, want 404 %s",
			spec.Key(), foreign.Code, foreign.Body, inviteNotFoundCode)
	}
	if foreign.Code != absent.Code || foreign.Body.String() != absent.Body.String() {
		t.Errorf("%s: the answer for merchant A's invitation differs from the answer for a missing invitation:\n%s\n%s",
			spec.Key(), foreign.Body, absent.Body)
	}
}

// REG1 + REG2: invitation routes require members.manage, allow pending
// merchants, do not require step-up, and deny API keys and platform tokens.
func TestCrossTenant_InvitationRoutesPermissions(t *testing.T) {
	t.Parallel()

	w := newTenantWorld(t)
	cases := []struct {
		name      string
		method    string
		path      string
		body      string
		token     string
		wantCode  int
		wantTitle string
	}{
		{"list owner", http.MethodGet, identityhttp.RouteListInvitations.Pattern, "", w.userTokens["owner"], http.StatusOK, ""},
		{"list admin", http.MethodGet, identityhttp.RouteListInvitations.Pattern, "", w.userTokens["admin"], http.StatusOK, ""},
		{"list pending owner", http.MethodGet, identityhttp.RouteListInvitations.Pattern, "", w.userTokens["pending_owner"], http.StatusOK, ""},
		{"list owner stale auth_time allowed", http.MethodGet, identityhttp.RouteListInvitations.Pattern, "", w.userTokens["owner_stale"], http.StatusOK, ""},
		{"list developer denied", http.MethodGet, identityhttp.RouteListInvitations.Pattern, "", w.userTokens["developer"], http.StatusForbidden, insufficientScopeCode},
		{"list secret key denied", http.MethodGet, identityhttp.RouteListInvitations.Pattern, "", w.tokenB, http.StatusForbidden, insufficientScopeCode},
		{"list publishable key denied", http.MethodGet, identityhttp.RouteListInvitations.Pattern, "", w.pubTokenB, http.StatusForbidden, insufficientScopeCode},
		{"list platform denied", http.MethodGet, identityhttp.RouteListInvitations.Pattern, "", w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
		{"create owner stale auth_time allowed", http.MethodPost, identityhttp.RouteCreateInvitation.Pattern, `{"email":"` + inviteEmailCross + `","role":"viewer"}`, w.userTokens["owner_stale"], http.StatusCreated, ""},
		{"create developer denied", http.MethodPost, identityhttp.RouteCreateInvitation.Pattern, `{"email":"` + inviteEmailCross + `","role":"viewer"}`, w.userTokens["developer"], http.StatusForbidden, insufficientScopeCode},
		{"create secret key denied", http.MethodPost, identityhttp.RouteCreateInvitation.Pattern, `{"email":"` + inviteEmailCross + `","role":"viewer"}`, w.tokenB, http.StatusForbidden, insufficientScopeCode},
		{"create publishable key denied", http.MethodPost, identityhttp.RouteCreateInvitation.Pattern, `{"email":"` + inviteEmailCross + `","role":"viewer"}`, w.pubTokenB, http.StatusForbidden, insufficientScopeCode},
		{"create platform denied", http.MethodPost, identityhttp.RouteCreateInvitation.Pattern, `{"email":"` + inviteEmailCross + `","role":"viewer"}`, w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
		{"revoke owner stale auth_time reaches lookup", http.MethodPost, strings.ReplaceAll(identityhttp.RouteRevokeInvitation.Pattern, idParam, uuid.NewString()), "", w.userTokens["owner_stale"], http.StatusNotFound, inviteNotFoundCode},
		{"revoke developer denied", http.MethodPost, strings.ReplaceAll(identityhttp.RouteRevokeInvitation.Pattern, idParam, uuid.NewString()), "", w.userTokens["developer"], http.StatusForbidden, insufficientScopeCode},
		{"revoke secret key denied", http.MethodPost, strings.ReplaceAll(identityhttp.RouteRevokeInvitation.Pattern, idParam, uuid.NewString()), "", w.tokenB, http.StatusForbidden, insufficientScopeCode},
		{"revoke publishable key denied", http.MethodPost, strings.ReplaceAll(identityhttp.RouteRevokeInvitation.Pattern, idParam, uuid.NewString()), "", w.pubTokenB, http.StatusForbidden, insufficientScopeCode},
		{"revoke platform denied", http.MethodPost, strings.ReplaceAll(identityhttp.RouteRevokeInvitation.Pattern, idParam, uuid.NewString()), "", w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.do(tc.method, tc.path, tc.token, "", tc.body)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantTitle != "" && problemTitle(t, rec) != tc.wantTitle {
				t.Fatalf("problem title = %q, want %q; body=%s", problemTitle(t, rec), tc.wantTitle, rec.Body)
			}
		})
	}
}

// probeAPIKeysRead calls GET /v1/api-keys as merchant B's owner and verifies it
// sees merchant B's key and never merchant A's.
func (w *tenantWorld) probeAPIKeysRead(t *testing.T, spec httproute.RouteSpec) {
	t.Helper()
	rec := w.do(spec.Method, spec.Pattern, w.userTokens["owner"], "", "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, w.keyB.ID.String()) {
		t.Errorf("%s as merchant B owner: status %d body=%s, want 200 with key %s", spec.Key(), rec.Code, body, w.keyB.ID)
	}
	for name, leaked := range map[string]string{
		"merchant A key id":     w.keyA.ID.String(),
		"merchant A key prefix": managedKeyPrefixA,
		"merchant A id":         w.merchantA.String(),
		"a key hash":            fakeKeyHash,
	} {
		if strings.Contains(body, leaked) {
			t.Errorf("%s as merchant B owner leaked %s: %s", spec.Key(), name, body)
		}
	}
}

// probeCreateAPIKey calls POST /v1/api-keys as merchant B's owner, first naming
// merchant A in the body, which is refused, and then without a merchant,
// verifying that the created key belongs to merchant B.
func (w *tenantWorld) probeCreateAPIKey(t *testing.T, spec httproute.RouteSpec) {
	t.Helper()
	namingA := `{"merchant_id":"` + w.merchantA.String() + `",` + createAPIKeyFields
	if rec := w.do(spec.Method, spec.Pattern, w.userTokens["owner"], "", namingA); rec.Code != http.StatusBadRequest {
		t.Errorf("%s naming merchant A: status %d body=%s, want 400", spec.Key(), rec.Code, rec.Body)
	}
	rec := w.do(spec.Method, spec.Pattern, w.userTokens["owner"], "", createAPIKeyBody)
	if rec.Code != http.StatusCreated {
		t.Errorf("%s as merchant B owner: status %d body=%s, want 201", spec.Key(), rec.Code, rec.Body)
		return
	}
	var out struct {
		ID uuid.UUID `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode API key: %v body=%s", err, rec.Body)
	}
	if stored, ok := w.apiKeys.snapshot()[out.ID]; !ok || stored.MerchantID != w.merchantB {
		t.Errorf("%s as merchant B owner stored key %s under merchant %s, want merchant B", spec.Key(), out.ID, stored.MerchantID)
	}
}

// probeForeignAPIKey calls spec on merchant A's key as merchant B's owner and
// expects the same 404 as for a missing id.
func (w *tenantWorld) probeForeignAPIKey(t *testing.T, spec httproute.RouteSpec) {
	t.Helper()
	foreign := w.do(spec.Method, strings.ReplaceAll(spec.Pattern, idParam, w.keyA.ID.String()), w.userTokens["owner"], "", "")
	absent := w.do(spec.Method, strings.ReplaceAll(spec.Pattern, idParam, uuid.NewString()), w.userTokens["owner"], "", "")
	if foreign.Code != http.StatusNotFound || problemTitle(t, foreign) != apiKeyNotFoundCode {
		t.Errorf("%s on merchant A's key as merchant B owner: status %d body=%s, want 404 %s",
			spec.Key(), foreign.Code, foreign.Body, apiKeyNotFoundCode)
	}
	if foreign.Code != absent.Code || foreign.Body.String() != absent.Body.String() {
		t.Errorf("%s: the answer for merchant A's key differs from the answer for a missing key:\n%s\n%s",
			spec.Key(), foreign.Body, absent.Body)
	}
}

// REG1 + REG2 + KEY7: API key routes require api_keys.manage and stay open to
// pending merchants. Create and roll require step-up, which no API key passes;
// list and revoke do not.
func TestCrossTenant_APIKeyRoutesPermissions(t *testing.T) {
	t.Parallel()

	w := newTenantWorld(t)
	collection := identityhttp.RouteListAPIKeys.Pattern
	roll := strings.ReplaceAll(identityhttp.RouteRollAPIKey.Pattern, idParam, uuid.NewString())
	revoke := strings.ReplaceAll(identityhttp.RouteRevokeAPIKey.Pattern, idParam, uuid.NewString())
	cases := []struct {
		name      string
		method    string
		path      string
		body      string
		token     string
		wantCode  int
		wantTitle string
	}{
		{"list developer", http.MethodGet, collection, "", w.userTokens["developer"], http.StatusOK, ""},
		{"list pending owner", http.MethodGet, collection, "", w.userTokens["pending_owner"], http.StatusOK, ""},
		{"list stale auth_time allowed", http.MethodGet, collection, "", w.userTokens["owner_stale"], http.StatusOK, ""},
		{"list viewer denied", http.MethodGet, collection, "", w.userTokens["viewer"], http.StatusForbidden, insufficientScopeCode},
		{"list publishable key denied", http.MethodGet, collection, "", w.pubTokenB, http.StatusForbidden, insufficientScopeCode},
		{"list platform denied", http.MethodGet, collection, "", w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
		{"create pending owner", http.MethodPost, collection, createAPIKeyBody, w.userTokens["pending_owner"], http.StatusCreated, ""},
		{"create stale auth_time denied", http.MethodPost, collection, createAPIKeyBody, w.userTokens["owner_stale"], http.StatusForbidden, reauthenticationCode},
		{"create secret key denied", http.MethodPost, collection, createAPIKeyBody, w.tokenB, http.StatusForbidden, reauthenticationCode},
		{"create viewer denied", http.MethodPost, collection, createAPIKeyBody, w.userTokens["viewer"], http.StatusForbidden, insufficientScopeCode},
		{"create publishable key denied", http.MethodPost, collection, createAPIKeyBody, w.pubTokenB, http.StatusForbidden, insufficientScopeCode},
		{"create platform denied", http.MethodPost, collection, createAPIKeyBody, w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
		{"roll recent auth_time reaches lookup", http.MethodPost, roll, "", w.userTokens["owner"], http.StatusNotFound, apiKeyNotFoundCode},
		{"roll stale auth_time denied", http.MethodPost, roll, "", w.userTokens["owner_stale"], http.StatusForbidden, reauthenticationCode},
		{"roll secret key denied", http.MethodPost, roll, "", w.tokenB, http.StatusForbidden, reauthenticationCode},
		{"roll viewer denied", http.MethodPost, roll, "", w.userTokens["viewer"], http.StatusForbidden, insufficientScopeCode},
		{"roll platform denied", http.MethodPost, roll, "", w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
		{"revoke stale auth_time reaches lookup", http.MethodPost, revoke, "", w.userTokens["owner_stale"], http.StatusNotFound, apiKeyNotFoundCode},
		{"revoke viewer denied", http.MethodPost, revoke, "", w.userTokens["viewer"], http.StatusForbidden, insufficientScopeCode},
		{"revoke publishable key denied", http.MethodPost, revoke, "", w.pubTokenB, http.StatusForbidden, insufficientScopeCode},
		{"revoke platform denied", http.MethodPost, revoke, "", w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.do(tc.method, tc.path, tc.token, "", tc.body)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantTitle != "" && problemTitle(t, rec) != tc.wantTitle {
				t.Fatalf("problem title = %q, want %q; body=%s", problemTitle(t, rec), tc.wantTitle, rec.Body)
			}
		})
	}
}

// REG1 + REG2: GET /v1/audit-events requires logs.read, stays open to pending
// merchants, and rejects roles without logs.read as well as publishable keys
// and platform tokens.
func TestCrossTenant_AuditEventsPermissions(t *testing.T) {
	t.Parallel()

	w := newTenantWorld(t)
	cases := []struct {
		name      string
		token     string
		wantCode  int
		wantTitle string
	}{
		{"owner allowed", w.userTokens["owner"], http.StatusOK, ""},
		{"admin allowed", w.userTokens["admin"], http.StatusOK, ""},
		{"developer allowed", w.userTokens["developer"], http.StatusOK, ""},
		{"pending merchant owner allowed", w.userTokens["pending_owner"], http.StatusOK, ""},
		{"viewer denied", w.userTokens["viewer"], http.StatusForbidden, insufficientScopeCode},
		{"operations denied", w.userTokens["operations"], http.StatusForbidden, insufficientScopeCode},
		{"risk_analyst denied", w.userTokens["risk_analyst"], http.StatusForbidden, insufficientScopeCode},
		{"publishable key denied", w.pubTokenB, http.StatusForbidden, insufficientScopeCode},
		{"platform token denied", w.userTokens["platform"], http.StatusForbidden, wrongAudienceCode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.do(identityhttp.RouteListAuditEvents.Method, identityhttp.RouteListAuditEvents.Pattern, tc.token, "", "")
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantTitle != "" && problemTitle(t, rec) != tc.wantTitle {
				t.Fatalf("problem title = %q, want %q; body=%s", problemTitle(t, rec), tc.wantTitle, rec.Body)
			}
			if tc.wantCode == http.StatusOK {
				body := rec.Body.String()
				if strings.Contains(body, w.auditEventA.ID.String()) || strings.Contains(body, w.auditPlatform.ID.String()) {
					t.Fatalf("response leaked foreign or platform audit event: %s", body)
				}
			}
		})
	}
}
