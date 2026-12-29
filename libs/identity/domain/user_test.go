package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

func TestNewUser(t *testing.T) {
	t.Parallel()

	id := uuid.New()
	u, err := domain.NewUser(id, fixtureEmail, fixtureNow)
	if err != nil {
		t.Fatalf("NewUser err = %v", err)
	}
	if u.ID != id || u.Email != fixtureEmail || u.Status != domain.UserActive || !u.CreatedAt.Equal(fixtureNow) {
		t.Errorf("user = %+v", u)
	}
	if u.Name != "" || u.PasswordHash != "" || u.EmailVerifiedAt != nil {
		t.Errorf("new user has name %q, password hash %q, verified at %v; want none", u.Name, u.PasswordHash, u.EmailVerifiedAt)
	}
}

func TestNewUser_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		id    uuid.UUID
		email string
	}{
		{"nil id", uuid.Nil, fixtureEmail},
		{"bad email", uuid.New(), fixtureBadEmail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := domain.NewUser(tt.id, tt.email, fixtureNow); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
		})
	}
}

func TestUser_SetName(t *testing.T) {
	t.Parallel()

	const secretName = "name-must-not-leak"

	u := newTestUser(t)
	if err := u.ChangePassword(fixturePasswordHash, fixtureNow); err != nil {
		t.Fatalf("ChangePassword err = %v", err)
	}
	if err := u.SetName("  Ada Lovelace  "); err != nil {
		t.Fatalf("SetName err = %v", err)
	}
	if u.Name != "Ada Lovelace" || u.Email != fixtureEmail || u.PasswordHash != fixturePasswordHash {
		t.Fatalf("name = %q, email = %q, hash = %q", u.Name, u.Email, u.PasswordHash)
	}

	if err := u.SetName(strings.Repeat("é", 120)); err != nil {
		t.Fatalf("120 runes err = %v", err)
	}
	if utf8.RuneCountInString(u.Name) != 120 {
		t.Fatalf("name runes = %d", utf8.RuneCountInString(u.Name))
	}

	rejected := secretName + strings.Repeat("n", 120)
	err := u.SetName(rejected)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if strings.Contains(err.Error(), secretName) || strings.Contains(err.Error(), rejected) {
		t.Fatalf("error contains the name: %v", err)
	}
	if utf8.RuneCountInString(u.Name) != 120 {
		t.Fatal("rejected name replaced the stored one")
	}

	for _, raw := range []string{"Ada\u200cLovelace", "Ada\u200dLovelace"} {
		if err := u.SetName(raw); err != nil {
			t.Fatalf("SetName(%q) err = %v, want nil", raw, err)
		}
		if u.Name != raw {
			t.Fatalf("SetName(%q) = %q, want %q", raw, u.Name, raw)
		}
	}

	for _, raw := range []string{"", "   ", strings.Repeat("a", 121)} {
		if err := u.SetName(raw); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("SetName(%q) err = %v, want ErrValidation", raw, err)
		}
	}
}

func TestUser_SetName_RejectsControlCharsAndInvalidUTF8(t *testing.T) {
	t.Parallel()

	const marker = "secret-user-name-marker"
	tests := []struct {
		name string
		raw  string
	}{
		{"nul", marker + "\x00"},
		{"newline", marker + "\nline2"},
		{"trailing newline", marker + "\n"},
		{"leading tab", "\t" + marker},
		{"del", marker + "\x7f"},
		{"c1 control", marker + "\u0085"},
		{"line separator", marker + "\u2028"},
		{"paragraph separator", marker + "\u2029"},
		{"bidi lre", marker + "\u202a"},
		{"bidi rle", marker + "\u202b"},
		{"bidi pdf", marker + "\u202c"},
		{"bidi lro", marker + "\u202d"},
		{"bidi rlo", marker + "\u202e"},
		{"bidi lri", marker + "\u2066"},
		{"bidi rli", marker + "\u2067"},
		{"bidi fsi", marker + "\u2068"},
		{"bidi pdi", marker + "\u2069"},
		{"invalid utf8", marker + "\xff"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			u := newTestUser(t)
			if err := u.SetName("Ada Lovelace"); err != nil {
				t.Fatalf("seed SetName err = %v", err)
			}
			err := u.SetName(tt.raw)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), tt.raw) {
				t.Fatalf("error echoed name: %v", err)
			}
			if u.Name != "Ada Lovelace" {
				t.Fatalf("rejected name mutated user.Name to %q", u.Name)
			}
		})
	}
}

func TestUser_VerifyEmail(t *testing.T) {
	t.Parallel()

	u := newTestUser(t)
	id := u.ID
	if err := u.VerifyEmail(fixtureNow); err != nil {
		t.Fatalf("VerifyEmail err = %v", err)
	}
	if u.EmailVerifiedAt == nil || !u.EmailVerifiedAt.Equal(fixtureNow) {
		t.Fatalf("EmailVerifiedAt = %v, want %v", u.EmailVerifiedAt, fixtureNow)
	}
	if u.ID != id || u.Email != fixtureEmail || u.Status != domain.UserActive || u.PasswordHash != "" {
		t.Fatalf("VerifyEmail changed unrelated fields: id %s email %s status %s", u.ID, u.Email, u.Status)
	}

	later := fixtureNow.Add(time.Hour)
	if err := u.VerifyEmail(later); err != nil {
		t.Fatalf("second VerifyEmail err = %v", err)
	}
	if u.EmailVerifiedAt == nil || !u.EmailVerifiedAt.Equal(fixtureNow) {
		t.Fatalf("EmailVerifiedAt = %v, want original %v", u.EmailVerifiedAt, fixtureNow)
	}
}

func TestUser_ChangePassword(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		hash    string
		wantErr bool
	}{
		{name: "empty hash", hash: "", wantErr: true},
		{name: "whitespace", hash: fixtureWhitespaceHash, wantErr: true},
		{name: "plaintext", hash: fixturePlaintextPassword, wantErr: true},
		{name: "leading space", hash: " " + fixturePasswordHash, wantErr: true},
		{name: "stores hash and password_changed_at", hash: fixturePasswordHash},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			u := newTestUser(t)
			err := u.ChangePassword(tt.hash, fixtureNow)
			if tt.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if tt.hash != "" && strings.Contains(err.Error(), tt.hash) {
					t.Error("validation error contains the hash")
				}
				if u.PasswordHash != "" || u.PasswordChangedAt != nil {
					t.Fatalf("rejected hash changed the user: changed %v", u.PasswordChangedAt)
				}
				return
			}
			if err != nil {
				t.Fatalf("ChangePassword err = %v", err)
			}
			if u.PasswordHash != tt.hash || u.PasswordChangedAt == nil || !u.PasswordChangedAt.Equal(fixtureNow) {
				t.Fatalf("hash = %q, changed = %v", u.PasswordHash, u.PasswordChangedAt)
			}

			replacedAt := fixtureNow.Add(time.Minute)
			if err := u.ChangePassword(fixturePasswordHashNext, replacedAt); err != nil {
				t.Fatalf("second ChangePassword err = %v", err)
			}
			if u.PasswordHash != fixturePasswordHashNext || u.PasswordChangedAt == nil || !u.PasswordChangedAt.Equal(replacedAt) {
				t.Fatalf("after replace hash = %q, changed = %v", u.PasswordHash, u.PasswordChangedAt)
			}
			if err := u.ChangePassword("", replacedAt.Add(time.Minute)); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("empty hash err = %v, want ErrValidation", err)
			}
			if u.PasswordHash != fixturePasswordHashNext || u.PasswordChangedAt == nil || !u.PasswordChangedAt.Equal(replacedAt) {
				t.Fatalf("rejected change mutated the user: hash %q changed %v", u.PasswordHash, u.PasswordChangedAt)
			}
		})
	}
}

func TestUser_ZeroNow(t *testing.T) {
	t.Parallel()

	u := newTestUser(t)
	if err := u.VerifyEmail(time.Time{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("VerifyEmail err = %v, want ErrValidation", err)
	}
	if u.EmailVerifiedAt != nil {
		t.Fatal("zero VerifyEmail set EmailVerifiedAt")
	}
	if err := u.ChangePassword(fixturePasswordHash, time.Time{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("ChangePassword err = %v, want ErrValidation", err)
	}
	if u.PasswordHash != "" || u.PasswordChangedAt != nil {
		t.Fatal("zero ChangePassword changed the user")
	}

	if err := u.VerifyEmail(fixtureNow); err != nil {
		t.Fatalf("VerifyEmail err = %v", err)
	}
	if err := u.ChangePassword(fixturePasswordHash, fixtureNow); err != nil {
		t.Fatalf("ChangePassword err = %v", err)
	}
	if err := u.VerifyEmail(time.Time{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("second VerifyEmail err = %v, want ErrValidation", err)
	}
	if u.EmailVerifiedAt == nil || !u.EmailVerifiedAt.Equal(fixtureNow) {
		t.Fatalf("EmailVerifiedAt = %v, want %v", u.EmailVerifiedAt, fixtureNow)
	}
	if err := u.ChangePassword(fixturePasswordHashNext, time.Time{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("second ChangePassword err = %v, want ErrValidation", err)
	}
	if u.PasswordHash != fixturePasswordHash || u.PasswordChangedAt == nil || !u.PasswordChangedAt.Equal(fixtureNow) {
		t.Fatalf("zero now replaced the password: hash %q changed %v", u.PasswordHash, u.PasswordChangedAt)
	}
}

func newTestUser(t *testing.T) domain.User {
	t.Helper()

	u, err := domain.NewUser(uuid.New(), fixtureEmail, fixtureNow)
	if err != nil {
		t.Fatalf("NewUser err = %v", err)
	}
	return u
}
