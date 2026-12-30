package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/httpapi"
)

const (
	renamedUserName  = "Renamed Fixture"
	maxUserNameRunes = 120
)

var errUserNameStoreDown = errors.New("user store unavailable")

// fakeUserNames stores names in the users of an accessWorld, so GET /v1/me
// shows what PATCH /v1/me wrote.
type fakeUserNames struct {
	fakeUserRepo
	// updateErr replaces the write for one user.
	updateErr map[uuid.UUID]error
}

func (f fakeUserNames) UpdateName(_ context.Context, userID uuid.UUID, name string) error {
	if err, ok := f.updateErr[userID]; ok {
		return err
	}
	user := f.byID[userID]
	user.Name = name
	f.byID[userID] = user
	return nil
}

func (w *accessWorld) patchMe(principal, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(httpapi.RouteChangeMyName.Method, httpapi.RouteChangeMyName.Pattern, strings.NewReader(body))
	if bearer := w.bearer[principal]; bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec
}

func nameBody(t *testing.T, name string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return string(raw)
}

func requireNameProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("%s: decode problem: %v", what, err)
	}
	if rec.Code != status || p.Code != code || rec.Header().Get("Content-Type") != problemContentType {
		t.Errorf("%s = %d %q (%s), want %d %q", what, rec.Code, p.Code, rec.Header().Get("Content-Type"), status, code)
	}
}

// NAM1: the new name is trimmed, stored, returned and shown by GET /v1/me, and
// no other user is renamed.
func TestChangeMyName_NAM1_PersistsAndMeShowsIt(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	rec := world.patchMe("viewer", nameBody(t, "  "+renamedUserName+"  "))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /v1/me = %d %s, want 200", rec.Code, rec.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	want := map[string]any{
		"type": "user", "id": world.principalID(t, "viewer").String(), "name": renamedUserName,
		"email": accessUserEmail, "audience": string(domain.AudienceDashboard),
	}
	if !maps.Equal(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
	if me := world.getMe(t, "viewer").Principal; !maps.Equal(me, want) {
		t.Errorf("GET /v1/me principal = %v, want %v", me, want)
	}
	if other := world.getMe(t, "admin").Principal["name"]; other != accessUserName {
		t.Errorf("name of another user = %v, want %q", other, accessUserName)
	}
}

// The route acts on the caller's own account: both audiences may use it, and
// the status of the active merchant does not matter. A platform user has type
// `user` in the contract; the audience tells the two apart.
func TestChangeMyName_OpenToBothAudiencesWhateverTheMerchantStatus(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	for principal, audience := range map[string]domain.Audience{
		"owner pending":    domain.AudienceDashboard,
		"owner suspended":  domain.AudienceDashboard,
		"admin stale":      domain.AudienceDashboard,
		"platform_admin":   domain.AudiencePlatform,
		"platform_support": domain.AudiencePlatform,
	} {
		rec := world.patchMe(principal, nameBody(t, renamedUserName))
		var got struct {
			Type     string `json:"type"`
			Name     string `json:"name"`
			Audience string `json:"audience"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: decode body: %v", principal, err)
		}
		if rec.Code != http.StatusOK || got.Type != "user" || got.Name != renamedUserName || got.Audience != string(audience) {
			t.Errorf("%s = %d %+v, want 200 user %q of %s", principal, rec.Code, got, renamedUserName, audience)
		}
		if stored := world.users.byID[world.principalID(t, principal)].Name; stored != renamedUserName {
			t.Errorf("%s: stored name = %q, want %q", principal, stored, renamedUserName)
		}
	}
}

// NAM2: the name follows the sign-up rules, counted in characters.
func TestChangeMyName_NAM2_RefusesInvalidBodies(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	for label, body := range map[string]string{
		"empty":                   nameBody(t, ""),
		"blank":                   nameBody(t, "   "),
		"121 characters":          nameBody(t, strings.Repeat("é", maxUserNameRunes+1)),
		"control":                 nameBody(t, renamedUserName+"\x07"),
		"trailing newline":        nameBody(t, renamedUserName+"\n"),
		"line separator":          nameBody(t, renamedUserName+"\u2028"),
		"paragraph separator":     nameBody(t, renamedUserName+"\u2029"),
		"bidirectional override":  nameBody(t, "\u202e"+renamedUserName),
		"bidirectional isolate":   nameBody(t, renamedUserName+"\u2066"),
		"missing name":            `{}`,
		"null name":               `{"name":null}`,
		"unknown field":           `{"name":"` + renamedUserName + `","email":"` + accessUserEmail + `"}`,
		"not an object":           `[]`,
		"empty body":              ``,
		"trailing second object":  nameBody(t, renamedUserName) + `{}`,
		"name that is not a text": `{"name":1}`,
	} {
		rec := world.patchMe("viewer", body)
		requireNameProblem(t, label, rec, http.StatusBadRequest, "validation_error")
		if strings.Contains(rec.Body.String(), renamedUserName) {
			t.Errorf("%s: the problem echoes the name: %s", label, rec.Body)
		}
	}
	if name := world.getMe(t, "viewer").Principal["name"]; name != accessUserName {
		t.Errorf("name after refused changes = %v, want %q", name, accessUserName)
	}

	longest := strings.Repeat("é", maxUserNameRunes)
	if rec := world.patchMe("viewer", nameBody(t, longest)); rec.Code != http.StatusOK {
		t.Errorf("%d characters = %d %s, want 200", maxUserNameRunes, rec.Code, rec.Body)
	}
}

// NAM3: only a signed-in user has a name to change.
func TestChangeMyName_NAM3_RefusesOtherCallers(t *testing.T) {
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
	} {
		requireNameProblem(t, principal, world.patchMe(principal, nameBody(t, renamedUserName)), want.status, want.code)
	}
}

// A user disabled between authentication and the write gets the answer the
// next request would get, and a storage failure is not reported as a bad name.
func TestChangeMyName_UserGoneAndStoreFailure(t *testing.T) {
	t.Parallel()

	world := newAccessWorld(t)
	world.userNames.updateErr[world.principalID(t, "viewer")] = domain.ErrUserNotFound
	world.userNames.updateErr[world.principalID(t, "admin")] = errUserNameStoreDown

	requireNameProblem(t, "user gone", world.patchMe("viewer", nameBody(t, renamedUserName)),
		http.StatusUnauthorized, codeInvalidToken)
	requireNameProblem(t, "store failure", world.patchMe("admin", nameBody(t, renamedUserName)),
		http.StatusInternalServerError, codeInternalError)
}
