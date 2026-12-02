package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Password bounds duplicated here so the tests pin the numbers the domain
// enforces. fake values live in fixtures_test.go.
const (
	testPasswordMinRunes = 12
	testPasswordMaxRunes = 128
	testRedactedPassword = "[REDACTED]"
)

func TestNewPassword(t *testing.T) {
	t.Parallel()

	if utf8.RuneCountInString(fixtureMultibyteUnit) != 1 || len(fixtureMultibyteUnit) <= 1 {
		t.Fatal("fixtureMultibyteUnit must be one multibyte rune")
	}
	if utf8.RuneCountInString(fixtureShortPassword) != testPasswordMinRunes-1 {
		t.Fatal("fixtureShortPassword must be 11 runes")
	}

	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "11 runes", raw: strings.Repeat(fixturePasswordUnit, testPasswordMinRunes-1), wantErr: true},
		{name: "named 11 runes", raw: fixtureShortPassword, wantErr: true},
		{name: "12 runes", raw: strings.Repeat(fixturePasswordUnit, testPasswordMinRunes)},
		{name: "128 runes", raw: strings.Repeat(fixturePasswordUnit, testPasswordMaxRunes)},
		{name: "129 runes", raw: strings.Repeat(fixturePasswordUnit, testPasswordMaxRunes+1), wantErr: true},
		{name: "11 multibyte runes", raw: strings.Repeat(fixtureMultibyteUnit, testPasswordMinRunes-1), wantErr: true},
		{name: "12 multibyte runes", raw: strings.Repeat(fixtureMultibyteUnit, testPasswordMinRunes)},
		{name: "empty", raw: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := domain.NewPassword(tt.raw)
			if tt.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("err = %v, want ErrValidation", err)
				}
				if tt.raw != "" && strings.Contains(err.Error(), tt.raw) {
					t.Error("validation error contains the password")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewPassword err = %v", err)
			}
			if got.Plaintext() != tt.raw {
				t.Fatal("plaintext was not preserved")
			}
		})
	}
}

func TestPassword_Redacted(t *testing.T) {
	t.Parallel()

	raw := strings.Repeat(fixturePasswordUnit, testPasswordMinRunes)
	p, err := domain.NewPassword(raw)
	if err != nil {
		t.Fatalf("NewPassword err = %v", err)
	}

	outputs := []struct {
		name string
		out  string
	}{
		{name: "String", out: p.String()},
		{name: "GoString", out: p.GoString()},
		{name: "%v", out: fmt.Sprintf("%v", p)},
		{name: "%+v", out: fmt.Sprintf("%+v", p)},
		{name: "%#v", out: fmt.Sprintf("%#v", p)},
		{name: "%s", out: fmt.Sprintf("%s", p)},
		{name: "%q", out: fmt.Sprintf("%q", p)},
		{name: "%d", out: fmt.Sprintf("%d", p)},
		{name: "%x", out: fmt.Sprintf("%x", p)},
		{name: "%p", out: fmt.Sprintf("%p", p)},
		{name: "%w", out: errorfVerb("%w", p)},
		{name: "nested", out: fmt.Sprintf("%#v", struct{ P domain.Password }{P: p})},
		{name: "holder %d", out: fmt.Sprintf("%d", struct{ Secret domain.Password }{Secret: p})},
		{name: "holder %w", out: errorfVerb("%w", struct{ Secret domain.Password }{Secret: p})},
	}
	for _, tt := range outputs {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(tt.out, raw) {
				t.Errorf("%s printed the password", tt.name)
			}
		})
	}
	if p.String() != testRedactedPassword {
		t.Errorf("String() = %q, want %s", p.String(), testRedactedPassword)
	}
	if got := p.LogValue(); got.Kind() != slog.KindString || got.String() != testRedactedPassword || strings.Contains(got.String(), raw) {
		t.Errorf("LogValue = %s", got)
	}

	encoded, err := json.Marshal(struct {
		Secret domain.Password `json:"secret"`
	}{Secret: p})
	if err != nil {
		t.Fatalf("json.Marshal err = %v", err)
	}
	if strings.Contains(string(encoded), raw) {
		t.Error("JSON contains the password")
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	logger.Info("check", "password", p)
	logger = slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("check", "password", p)
	if strings.Contains(buf.String(), raw) {
		t.Error("log contains the password")
	}
}

// errorfVerb builds an Errorf call whose format is not a constant, so the
// printf checker allows %w on a value that is not an error. That is the fmt
// path that dumps a struct with reflection.
func errorfVerb(verb string, arg any) string {
	return fmt.Errorf(verb, arg).Error()
}

func TestPassword_ZeroValue(t *testing.T) {
	t.Parallel()

	var p domain.Password
	if p.Plaintext() != "" {
		t.Fatal("zero Password has a plaintext")
	}
	if p.String() != testRedactedPassword {
		t.Fatalf("String() = %q, want %s", p.String(), testRedactedPassword)
	}
	_ = fmt.Sprintf("%#v %v", p, p)
}
