package httpapi_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
)

const (
	accessMerchantName = "Fixture Store"
	accessContactEmail = "store@example.test"
	accessUserName     = "Fixture User"
	accessUserEmail    = "user@example.test"
	accessKeyName      = "Fixture key"
)

type meBody struct {
	Principal map[string]any `json:"principal"`
	Merchant  map[string]any `json:"merchant"`
	// Permissions stays nil for both a missing member and null.
	Permissions *[]string `json:"permissions"`
	members     []string
}

func (w *accessWorld) getMe(t *testing.T, principal string) meBody {
	t.Helper()
	bearer, known := w.bearer[principal]
	if !known {
		t.Fatalf("principal %q is not in the world", principal)
	}
	req := httptest.NewRequest(http.MethodGet, httpapi.RouteMe.Pattern, nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me as %s = %d %s, want 200", principal, rec.Code, rec.Body)
	}
	var body meBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &members); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	body.members = slices.Sorted(maps.Keys(members))
	return body
}

func permissionNames(permissions []domain.Permission) []string {
	names := make([]string, 0, len(permissions))
	for _, p := range permissions {
		names = append(names, string(p))
	}
	return names
}

// RL3: GET /v1/me answers the principal, its merchant and the exact
// permissions of its role or key kind.
func TestMe_RL3_ReturnsPrincipalMerchantAndPermissions(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	apiKey := map[string]any{"type": "api_key", "name": accessKeyName}
	user := map[string]any{
		"type": "user", "name": accessUserName, "email": accessUserEmail, "audience": "iris-dashboard",
	}
	cases := map[string]struct {
		principal   map[string]any
		status      domain.MerchantStatus
		permissions []domain.Permission
	}{
		"secret":         {apiKey, domain.MerchantActive, domain.SecretKeyPermissions()},
		"restricted":     {apiKey, domain.MerchantActive, []domain.Permission{domain.PermPaymentsRead}},
		"secret pending": {apiKey, domain.MerchantPending, domain.SecretKeyPermissions()},
		"owner":          {user, domain.MerchantActive, domain.RolePermissions(domain.RoleOwner)},
		"admin":          {user, domain.MerchantActive, domain.RolePermissions(domain.RoleAdmin)},
		"developer":      {user, domain.MerchantActive, domain.RolePermissions(domain.RoleDeveloper)},
		"operations":     {user, domain.MerchantActive, domain.RolePermissions(domain.RoleOperations)},
		"risk_analyst":   {user, domain.MerchantActive, domain.RolePermissions(domain.RoleRiskAnalyst)},
		"viewer":         {user, domain.MerchantActive, []domain.Permission{domain.PermPaymentsRead}},
		"owner pending":  {user, domain.MerchantPending, domain.RolePermissions(domain.RoleOwner)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := world.getMe(t, name)

			wantPrincipal := maps.Clone(tc.principal)
			wantPrincipal["id"] = world.principalID(t, name).String()
			if !maps.Equal(body.Principal, wantPrincipal) {
				t.Errorf("principal = %v, want %v", body.Principal, wantPrincipal)
			}
			if body.Merchant["legal_name"] != accessMerchantName || body.Merchant["contact_email"] != accessContactEmail ||
				body.Merchant["status"] != string(tc.status) {
				t.Errorf("merchant = %v, want %s with status %s", body.Merchant, accessMerchantName, tc.status)
			}
			if body.Permissions == nil || !slices.Equal(*body.Permissions, permissionNames(tc.permissions)) {
				t.Errorf("permissions = %v, want %v", body.Permissions, tc.permissions)
			}
			if want := []string{"merchant", "permissions", "principal"}; !slices.Equal(body.members, want) {
				t.Errorf("members = %v, want %v", body.members, want)
			}
		})
	}
}

// principalID reads the id behind a credential of the world.
func (w *accessWorld) principalID(t *testing.T, principal string) uuid.UUID {
	t.Helper()
	bearer := w.bearer[principal]
	if !domain.HasAPIKeyScheme(bearer) {
		return uuid.MustParse(bearer[strings.LastIndexByte(bearer, '.')+1:])
	}
	token, err := domain.ParseToken(bearer)
	if err != nil {
		t.Fatalf("ParseToken: %v", err)
	}
	key, err := w.keys.GetByPrefix(t.Context(), token.Prefix)
	if err != nil {
		t.Fatalf("GetByPrefix: %v", err)
	}
	return key.ID
}

// A client that iterates permissions must never meet null, and a user created
// by bootstrap-admin has no name yet.
func TestMe_EmptyValues(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	merchantID := world.addMerchant("10000000000009", domain.MerchantActive)
	world.bearer["restricted without scopes"] = world.addKey(merchantID, domain.APIKeyRestricted, "pfxnoscopes00000")
	world.bearer["nameless viewer"] = world.addMember(merchantID, domain.RoleViewer, freshAuthAge)
	userID := world.principalID(t, "nameless viewer")
	user := world.users.byID[userID]
	user.Name = ""
	world.users.byID[userID] = user

	if body := world.getMe(t, "restricted without scopes"); body.Permissions == nil || len(*body.Permissions) != 0 {
		t.Errorf("permissions of a key without scopes = %v, want []", body.Permissions)
	}
	principal := world.getMe(t, "nameless viewer").Principal
	if name, present := principal["name"]; present || principal["email"] != accessUserEmail {
		t.Errorf("principal = %v, want the email and no name, got name %v", principal, name)
	}
}
