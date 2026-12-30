package httpapi_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
)

const emptyMembershipList = `{"data":[]}`

var errUserMembershipStoreDown = errors.New("membership store unavailable")

// fakeUserMemberships joins the memberships and merchants of an accessWorld the
// way the Postgres query does.
type fakeUserMemberships struct {
	members   fakeMembershipRepo
	merchants *fakeMerchantRepo
	// override replaces the answer for one user.
	override map[uuid.UUID]userMembershipsAnswer
}

type userMembershipsAnswer struct {
	list []application.UserMembership
	err  error
}

func (f fakeUserMemberships) ListActiveWithMerchantByUser(ctx context.Context, userID uuid.UUID) ([]application.UserMembership, error) {
	if answer, ok := f.override[userID]; ok {
		return answer.list, answer.err
	}
	var active []domain.Membership
	for _, m := range f.members.byKey {
		if m.UserID == userID && m.Status == domain.MembershipActive {
			active = append(active, m)
		}
	}
	slices.SortFunc(active, func(a, b domain.Membership) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), slices.Compare(a.MerchantID[:], b.MerchantID[:]))
	})
	var out []application.UserMembership
	for _, m := range active {
		merchant, err := f.merchants.GetByID(ctx, m.MerchantID)
		if err != nil {
			return nil, err
		}
		out = append(out, application.UserMembership{
			MerchantID: merchant.ID, LegalName: merchant.LegalName, MerchantStatus: merchant.Status, Role: m.Role,
		})
	}
	return out, nil
}

// join stores the user's membership in the merchant, created at joinedAt.
func (w *accessWorld) join(userID, merchantID uuid.UUID, role domain.Role, status domain.MembershipStatus, joinedAt time.Time) {
	w.members.byKey[membershipKey{merchantID, userID}] = domain.Membership{
		MerchantID: merchantID, UserID: userID, Role: role, Status: status, CreatedAt: joinedAt,
	}
}

func (w *accessWorld) getMemberships(principal string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, httpapi.RouteListMyMemberships.Pattern, nil)
	req.Header.Set("Authorization", "Bearer "+w.bearer[principal])
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

// decodeMemberships reads every item as a map, so a field the contract does not
// declare fails the comparison.
func decodeMemberships(t *testing.T, rec *httptest.ResponseRecorder) []map[string]string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/memberships = %d %s, want 200", rec.Code, rec.Body)
	}
	var body struct {
		Data []map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return body.Data
}

func membershipItem(merchantID uuid.UUID, status domain.MerchantStatus, role domain.Role) map[string]string {
	return map[string]string{
		"merchant_id": merchantID.String(), "legal_name": accessMerchantName,
		"merchant_status": string(status), "role": string(role),
	}
}

// MSH1 and MSH2: the caller's active memberships come oldest first; removed
// ones and those of other users in the same merchants stay out.
func TestListMyMemberships_MSH1_MSH2_OwnActiveMembershipsOldestFirst(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	current := world.addMerchant("10000000000011", domain.MerchantActive)
	older := world.addMerchant("10000000000012", domain.MerchantPending)
	left := world.addMerchant("10000000000013", domain.MerchantActive)
	foreign := world.addMerchant("10000000000014", domain.MerchantActive)

	world.bearer["caller"] = world.addMember(current, domain.RoleAdmin, freshAuthAge)
	world.bearer["other"] = world.addMember(foreign, domain.RoleOwner, freshAuthAge)
	callerID, otherID := world.principalID(t, "caller"), world.principalID(t, "other")
	world.join(callerID, current, domain.RoleAdmin, domain.MembershipActive, accessTestNow)
	world.join(callerID, older, domain.RoleOwner, domain.MembershipActive, accessTestNow.Add(-time.Hour))
	world.join(callerID, left, domain.RoleViewer, domain.MembershipRemoved, accessTestNow.Add(-2*time.Hour))
	world.join(otherID, current, domain.RoleViewer, domain.MembershipActive, accessTestNow.Add(-3*time.Hour))

	got := decodeMemberships(t, world.getMemberships("caller"))
	want := []map[string]string{
		membershipItem(older, domain.MerchantPending, domain.RoleOwner),
		membershipItem(current, domain.MerchantActive, domain.RoleAdmin),
	}
	if !slices.EqualFunc(got, want, maps.Equal) {
		t.Errorf("memberships = %v, want %v", got, want)
	}
}

// MSH3: the list stays open whatever the status of the active merchant, where
// GET /v1/me answers 403 for a suspended one.
func TestListMyMemberships_MSH3_OpenWhateverTheActiveMerchantStatus(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	if got := world.call(httpapi.RouteMe, world.bearer["owner suspended"]); got.status != http.StatusForbidden || got.code != "merchant_not_active" {
		t.Fatalf("GET /v1/me with a suspended merchant = %d %q, want 403 merchant_not_active", got.status, got.code)
	}

	for principal, status := range map[string]domain.MerchantStatus{
		"owner":           domain.MerchantActive,
		"owner pending":   domain.MerchantPending,
		"owner suspended": domain.MerchantSuspended,
	} {
		items := decodeMemberships(t, world.getMemberships(principal))
		if len(items) != 1 || items[0]["merchant_status"] != string(status) || items[0]["role"] != string(domain.RoleOwner) {
			t.Errorf("memberships as %s = %v, want one %s merchant with role owner", principal, items, status)
		}
	}
}

// MSH4: only a dashboard user has memberships to list.
func TestListMyMemberships_MSH4_RefusesOtherCallers(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	world.bearer["unknown token"] = fakeUnknownAccessJWT
	for principal, want := range map[string]struct {
		status int
		code   string
	}{
		"anonymous":        {http.StatusUnauthorized, codeMissingCredentials},
		"unknown token":    {http.StatusUnauthorized, codeInvalidToken},
		"secret":           {http.StatusForbidden, codeInsufficientScope},
		"restricted":       {http.StatusForbidden, codeInsufficientScope},
		"publishable":      {http.StatusForbidden, codeInsufficientScope},
		"secret suspended": {http.StatusForbidden, codeInsufficientScope},
		"platform_admin":   {http.StatusForbidden, "wrong_audience"},
		"platform_support": {http.StatusForbidden, "wrong_audience"},
	} {
		got := world.call(httpapi.RouteListMyMemberships, world.bearer[principal])
		if got.status != want.status || got.code != want.code {
			t.Errorf("%s = %d %q, want %d %q", principal, got.status, got.code, want.status, want.code)
		}
	}
}

// A client that iterates the list must never meet null, and a storage failure
// must not look like a user without memberships.
func TestListMyMemberships_EmptyListAndStoreFailure(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	world.userMemberships.override[world.principalID(t, "viewer")] = userMembershipsAnswer{}
	world.userMemberships.override[world.principalID(t, "admin")] = userMembershipsAnswer{err: errUserMembershipStoreDown}

	rec := world.getMemberships("viewer")
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || body != emptyMembershipList {
		t.Errorf("no membership = %d %s, want 200 %s", rec.Code, body, emptyMembershipList)
	}
	got := world.call(httpapi.RouteListMyMemberships, world.bearer["admin"])
	if got.status != http.StatusInternalServerError || got.code != codeInternalError {
		t.Errorf("store failure = %d %q, want 500 %s", got.status, got.code, codeInternalError)
	}
}
