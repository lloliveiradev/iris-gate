package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

const (
	testSecret     = "irk_pfx123.supersecretvalue" // gitleaks:allow fixture: not a real API key
	testMerchantID = "11111111-1111-1111-1111-111111111111"
	testKeyID      = "22222222-2222-2222-2222-222222222222"
	testAdminID    = "33333333-3333-3333-3333-333333333333"
	testAdminEmail = "admin@example.com"
	testSetupToken = "fixture-password-setup-token-plaintext"
)

// testSetupExpiry is when testSetupToken expires.
var testSetupExpiry = time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)

type fakeBootstrapper struct {
	got identityapp.BootstrapAdminInput
	err error
	n   int
}

func (f *fakeBootstrapper) Execute(_ context.Context, in identityapp.BootstrapAdminInput) (identityapp.BootstrapAdminOutput, error) {
	f.n++
	f.got = in
	if f.err != nil {
		return identityapp.BootstrapAdminOutput{}, f.err
	}
	return identityapp.BootstrapAdminOutput{
		UserID:     uuid.MustParse(testAdminID),
		SetupToken: testSetupToken,
		ExpiresAt:  testSetupExpiry,
	}, nil
}

type fakeCreator struct {
	got identityapp.CreateMerchantInput
	err error
	n   int
}

func (f *fakeCreator) Execute(_ context.Context, in identityapp.CreateMerchantInput) (domain.Merchant, error) {
	f.n++
	f.got = in
	if f.err != nil {
		return domain.Merchant{}, f.err
	}
	status := domain.MerchantPending
	if in.Active {
		status = domain.MerchantActive
	}
	return domain.Merchant{
		ID:        uuid.MustParse(testMerchantID),
		LegalName: in.LegalName,
		Status:    status,
	}, nil
}

type fakeIssuer struct {
	got identityapp.IssueAPIKeyInput
	err error
	n   int
}

func (f *fakeIssuer) Execute(_ context.Context, in identityapp.IssueAPIKeyInput) (identityapp.IssueAPIKeyOutput, error) {
	f.n++
	f.got = in
	if f.err != nil {
		return identityapp.IssueAPIKeyOutput{}, f.err
	}
	return identityapp.IssueAPIKeyOutput{
		APIKey: domain.APIKey{
			ID:         uuid.MustParse(testKeyID),
			MerchantID: in.MerchantID,
			Kind:       in.Kind,
			Name:       in.Name,
			Prefix:     "pfx123",
			Scopes:     in.Scopes,
			ExpiresAt:  in.ExpiresAt,
		},
		Token: testSecret,
	}, nil
}

type fakeRevoker struct {
	gotMerchantID uuid.UUID
	gotID         uuid.UUID
	err           error
	n             int
}

func (f *fakeRevoker) Execute(_ context.Context, merchantID, id uuid.UUID) (domain.APIKey, error) {
	f.n++
	f.gotMerchantID = merchantID
	f.gotID = id
	if f.err != nil {
		return domain.APIKey{}, f.err
	}
	return domain.APIKey{ID: id, MerchantID: merchantID, Status: domain.APIKeyRevoked}, nil
}

type rig struct {
	cli          cli
	creator      *fakeCreator
	issuer       *fakeIssuer
	revoker      *fakeRevoker
	bootstrapper *fakeBootstrapper
	stdout       *bytes.Buffer
	stderr       *bytes.Buffer
}

func newRig() *rig {
	r := &rig{
		creator:      &fakeCreator{},
		issuer:       &fakeIssuer{},
		revoker:      &fakeRevoker{},
		bootstrapper: &fakeBootstrapper{},
		stdout:       &bytes.Buffer{},
		stderr:       &bytes.Buffer{},
	}
	r.cli = cli{
		createMerchant: r.creator,
		issueAPIKey:    r.issuer,
		revokeAPIKey:   r.revoker,
		bootstrapAdmin: r.bootstrapper,
		stdout:         r.stdout,
		stderr:         r.stderr,
	}
	return r
}

func (r *rig) run(args ...string) int {
	return r.cli.run(context.Background(), args)
}

func TestCreateMerchant_PassesFlagsAndPrintsMerchant(t *testing.T) {
	t.Parallel()
	r := newRig()

	code := r.run("create-merchant", "--legal-name", "ACME", "--document", "12345678000199", "--contact-email", "ops@acme.test")
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, r.stderr)
	}
	want := identityapp.CreateMerchantInput{LegalName: "ACME", Document: "12345678000199", ContactEmail: "ops@acme.test"}
	if r.creator.got != want {
		t.Fatalf("input = %+v, want %+v", r.creator.got, want)
	}
	var out merchantOutput
	if err := json.Unmarshal(r.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", r.stdout)
	}
	if out.ID != testMerchantID || out.Status != "pending" {
		t.Fatalf("output = %+v", out)
	}
}

func TestCreateMerchant_ActiveFlagActivatesMerchant(t *testing.T) {
	t.Parallel()
	r := newRig()

	code := r.run("create-merchant", "--legal-name", "ACME", "--document", "12345678000199", "--contact-email", "ops@acme.test", "--active")
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, r.stderr)
	}
	want := identityapp.CreateMerchantInput{
		LegalName:    "ACME",
		Document:     "12345678000199",
		ContactEmail: "ops@acme.test",
		Active:       true,
	}
	if r.creator.got != want {
		t.Fatalf("input = %+v, want %+v", r.creator.got, want)
	}
	var out merchantOutput
	if err := json.Unmarshal(r.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", r.stdout)
	}
	if out.ID != testMerchantID || out.Status != "active" {
		t.Fatalf("output = %+v", out)
	}
}

func TestIssueAPIKey_PrintsSecretExactlyOnceAndNothingElseSecret(t *testing.T) {
	t.Parallel()
	r := newRig()

	code := r.run("issue-api-key", "--merchant-id", testMerchantID, "--kind", "restricted", "--scopes", "payments:read, payments:write,")
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, r.stderr)
	}
	if n := strings.Count(r.stdout.String(), testSecret); n != 1 {
		t.Fatalf("secret printed %d times on stdout, want 1", n)
	}
	if strings.Contains(r.stderr.String(), testSecret) {
		t.Fatalf("secret leaked to stderr: %q", r.stderr)
	}
	if r.stderr.Len() != 0 {
		t.Fatalf("stderr should be empty on success, got %q", r.stderr)
	}
	if r.issuer.got.Kind != domain.APIKeyRestricted {
		t.Fatalf("kind = %q, want %q", r.issuer.got.Kind, domain.APIKeyRestricted)
	}
	if got := strings.Join(r.issuer.got.Scopes, "|"); got != "payments:read|payments:write" {
		t.Fatalf("scopes = %q", got)
	}
	if r.issuer.got.MerchantID.String() != testMerchantID {
		t.Fatalf("merchant id = %s", r.issuer.got.MerchantID)
	}
	if r.issuer.got.Name != domain.LegacyAPIKeyName {
		t.Fatalf("name = %q, want %q", r.issuer.got.Name, domain.LegacyAPIKeyName)
	}
	if r.issuer.got.ExpiresAt != nil {
		t.Fatalf("expires_at = %v, want nil", r.issuer.got.ExpiresAt)
	}
	wantActor := actor.Actor{Type: actor.TypeSystem, ID: irisctlActorID}
	if r.issuer.got.Actor != wantActor {
		t.Fatalf("actor = %+v, want %+v", r.issuer.got.Actor, wantActor)
	}
	var out issuedKeyOutput
	if err := json.Unmarshal(r.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", r.stdout)
	}
	if out.Secret != testSecret || out.Prefix != "pfx123" || out.ID != testKeyID || out.Kind != string(domain.APIKeyRestricted) || out.Name != domain.LegacyAPIKeyName || out.ExpiresAt != nil {
		t.Fatalf("output = %+v", out)
	}
}

func TestIssueAPIKey_NameAndExpiresAtFlags(t *testing.T) {
	t.Parallel()
	r := newRig()

	const (
		issueKeyNameFlag    = "ci-deploy"
		issueKeyExpiresFlag = "2027-06-15T10:30:00-03:00"
		issueKeyExpiresUTC  = "2027-06-15T13:30:00Z"
	)

	code := r.run(
		"issue-api-key",
		"--merchant-id", testMerchantID,
		"--name", issueKeyNameFlag,
		"--expires-at", issueKeyExpiresFlag,
	)
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, r.stderr)
	}
	if r.issuer.got.Name != issueKeyNameFlag {
		t.Fatalf("name = %q, want %q", r.issuer.got.Name, issueKeyNameFlag)
	}
	wantExpiry := time.Date(2027, 6, 15, 13, 30, 0, 0, time.UTC)
	if r.issuer.got.ExpiresAt == nil || !r.issuer.got.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("expires_at = %v, want %v", r.issuer.got.ExpiresAt, wantExpiry)
	}
	wantActor := actor.Actor{Type: actor.TypeSystem, ID: irisctlActorID}
	if r.issuer.got.Actor != wantActor {
		t.Fatalf("actor = %+v, want %+v", r.issuer.got.Actor, wantActor)
	}
	var out issuedKeyOutput
	if err := json.Unmarshal(r.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", r.stdout)
	}
	if out.Name != issueKeyNameFlag || out.ExpiresAt == nil || *out.ExpiresAt != issueKeyExpiresUTC || out.Secret != testSecret {
		t.Fatalf("output = %+v", out)
	}
}

func TestIssueAPIKey_NoKindAndNoScopesDefaultsToSecret(t *testing.T) {
	t.Parallel()
	r := newRig()

	if code := r.run("issue-api-key", "--merchant-id", testMerchantID); code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, r.stderr)
	}
	if r.issuer.got.Kind != domain.APIKeySecret {
		t.Fatalf("kind = %q, want %q", r.issuer.got.Kind, domain.APIKeySecret)
	}
	if r.issuer.got.Scopes == nil || len(r.issuer.got.Scopes) != 0 {
		t.Fatalf("scopes = %#v, want empty non-nil", r.issuer.got.Scopes)
	}
	var out issuedKeyOutput
	if err := json.Unmarshal(r.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", r.stdout)
	}
	if out.Kind != string(domain.APIKeySecret) {
		t.Fatalf("output kind = %q, want %q", out.Kind, domain.APIKeySecret)
	}
}

func TestIssueAPIKey_ExplicitKindsWithoutScopes(t *testing.T) {
	t.Parallel()

	for _, kind := range []domain.APIKeyKind{domain.APIKeySecret, domain.APIKeyRestricted, domain.APIKeyPublishable} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			r := newRig()
			if code := r.run("issue-api-key", "--merchant-id", testMerchantID, "--kind", string(kind)); code != exitOK {
				t.Fatalf("exit = %d, stderr=%s", code, r.stderr)
			}
			if r.issuer.got.Kind != kind {
				t.Fatalf("kind = %q, want %q", r.issuer.got.Kind, kind)
			}
			var out issuedKeyOutput
			if err := json.Unmarshal(r.stdout.Bytes(), &out); err != nil {
				t.Fatalf("stdout is not JSON: %q", r.stdout)
			}
			if out.Kind != string(kind) {
				t.Fatalf("output kind = %q, want %q", out.Kind, kind)
			}
		})
	}
}

func TestRevokeAPIKey_PrintsStatusWithoutSecret(t *testing.T) {
	t.Parallel()
	r := newRig()

	code := r.run("revoke-api-key", "--merchant-id", testMerchantID, "--id", testKeyID)
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, r.stderr)
	}
	if r.revoker.gotMerchantID.String() != testMerchantID {
		t.Fatalf("merchant id = %s, want %s", r.revoker.gotMerchantID, testMerchantID)
	}
	if r.revoker.gotID.String() != testKeyID {
		t.Fatalf("id = %s, want %s", r.revoker.gotID, testKeyID)
	}
	var out revokedKeyOutput
	if err := json.Unmarshal(r.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", r.stdout)
	}
	if out.ID != testKeyID || out.Status != "revoked" {
		t.Fatalf("output = %+v", out)
	}
}

func TestUsageErrors_ExitTwoAndRunNoUseCase(t *testing.T) {
	t.Parallel()

	cases := map[string][]string{
		"no command":                  {},
		"unknown command":             {"delete-everything"},
		"create missing flags":        {"create-merchant", "--legal-name", "ACME"},
		"create unknown flag":         {"create-merchant", "--nope", "x"},
		"create stray argument":       {"create-merchant", "--legal-name", "A", "--document", "1", "--contact-email", "e", "extra"},
		"issue missing merchant":      {"issue-api-key"},
		"issue malformed merchant":    {"issue-api-key", "--merchant-id", "not-a-uuid"},
		"issue scopes without kind":   {"issue-api-key", "--merchant-id", testMerchantID, "--scopes", "payments.read"},
		"issue secret with scopes":    {"issue-api-key", "--merchant-id", testMerchantID, "--kind", "secret", "--scopes", "payments.read"},
		"issue publishable scopes":    {"issue-api-key", "--merchant-id", testMerchantID, "--kind", "publishable", "--scopes", "payments.read"},
		"issue unknown kind":          {"issue-api-key", "--merchant-id", testMerchantID, "--kind", "admin"},
		"issue malformed expires-at":  {"issue-api-key", "--merchant-id", testMerchantID, "--expires-at", "2027-06-15"},
		"revoke missing merchant":     {"revoke-api-key", "--id", testKeyID},
		"revoke malformed merchant":   {"revoke-api-key", "--merchant-id", "not-a-uuid", "--id", testKeyID},
		"revoke missing id":           {"revoke-api-key", "--merchant-id", testMerchantID},
		"revoke malformed id":         {"revoke-api-key", "--merchant-id", testMerchantID, "--id", "not-a-uuid"},
		"secret flag is not accepted": {"issue-api-key", "--merchant-id", testMerchantID, "--secret", "x"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig()
			if code := r.run(args...); code != exitUsage {
				t.Fatalf("exit = %d, want %d; stderr=%s", code, exitUsage, r.stderr)
			}
			if r.creator.n+r.issuer.n+r.revoker.n != 0 {
				t.Fatalf("a use case ran on a usage error")
			}
			if r.stdout.Len() != 0 {
				t.Fatalf("stdout must stay empty on usage errors, got %q", r.stdout)
			}
		})
	}
}

func TestHelp_ExitsZero(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"help"}, {"--help"}, {"create-merchant", "-h"}} {
		r := newRig()
		if code := r.run(args...); code != exitOK {
			t.Fatalf("%v: exit = %d", args, code)
		}
	}
}

func TestUseCaseError_ExitOneWithoutOutputOnStdout(t *testing.T) {
	t.Parallel()
	r := newRig()
	r.issuer.err = domain.ErrMerchantNotFound

	code := r.run("issue-api-key", "--merchant-id", testMerchantID)
	if code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	if r.stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", r.stdout)
	}
	if !strings.Contains(r.stderr.String(), domain.ErrMerchantNotFound.Error()) {
		t.Fatalf("stderr = %q", r.stderr)
	}
}

func TestErrors_DoNotEchoMerchantData(t *testing.T) {
	t.Parallel()
	r := newRig()
	r.creator.err = errors.Join(domain.ErrValidation)

	code := r.run("create-merchant", "--legal-name", "ACME", "--document", "99999999999999", "--contact-email", "private@acme.test")
	if code != exitError {
		t.Fatalf("exit = %d", code)
	}
	for _, leaked := range []string{"99999999999999", "private@acme.test"} {
		if strings.Contains(r.stderr.String(), leaked) {
			t.Fatalf("stderr echoes %q", leaked)
		}
	}
}

func TestNeedsDatabase(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"help"}, false},
		{[]string{"bogus"}, false},
		{[]string{"create-merchant"}, true},
		{[]string{"issue-api-key"}, true},
		{[]string{"revoke-api-key"}, true},
		{[]string{"bootstrap-admin"}, true},
	}
	for _, c := range cases {
		if got := needsDatabase(c.args); got != c.want {
			t.Errorf("needsDatabase(%v) = %v, want %v", c.args, got, c.want)
		}
	}
}

// captureLogs sends the default slog logger and the standard log package to
// one buffer until the test ends. Tests that call it must not be parallel.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevSlog, prevWriter, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		slog.SetDefault(prevSlog)
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	})
	return &buf
}

// Not parallel: it swaps the process-wide loggers.
func TestBootstrapAdmin_PrintsTheTokenOnceOnStdoutAndNeverInLogs(t *testing.T) {
	logs := captureLogs(t)
	r := newRig()

	code := r.run("bootstrap-admin", "--email", testAdminEmail)
	if code != exitOK {
		t.Fatalf("exit = %d, stderr=%s", code, r.stderr)
	}
	if n := strings.Count(r.stdout.String(), testSetupToken); n != 1 {
		t.Fatalf("token printed %d times on stdout, want 1", n)
	}
	if r.stderr.Len() != 0 {
		t.Fatalf("stderr should be empty on success, got %q", r.stderr)
	}
	for name, sink := range map[string]string{"logs": logs.String(), "stderr": r.stderr.String()} {
		if strings.Contains(sink, testSetupToken) || strings.Contains(sink, testAdminEmail) {
			t.Fatalf("%s carry the token or the email", name)
		}
	}
	if strings.Contains(r.stdout.String(), testAdminEmail) {
		t.Fatal("stdout echoes the email")
	}
	if r.bootstrapper.n != 1 || r.bootstrapper.got.Email != testAdminEmail {
		t.Fatalf("use case calls = %d, input = %+v", r.bootstrapper.n, r.bootstrapper.got)
	}
	var out bootstrapAdminOutput
	if err := json.Unmarshal(r.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", r.stdout)
	}
	want := bootstrapAdminOutput{
		UserID:      testAdminID,
		ConfirmPath: passwordSetupConfirmPath,
		SetupToken:  testSetupToken,
		ExpiresAt:   testSetupExpiry.Format(time.RFC3339),
	}
	if out != want {
		t.Fatalf("output = %+v, want %+v", out, want)
	}
}

func TestBootstrapAdmin_RefusedRunPrintsNoToken(t *testing.T) {
	t.Parallel()
	r := newRig()
	r.bootstrapper.err = identityapp.ErrPlatformAdminExists

	code := r.run("bootstrap-admin", "--email", testAdminEmail)
	if code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	if r.stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", r.stdout)
	}
	if !strings.Contains(r.stderr.String(), identityapp.ErrPlatformAdminExists.Error()) {
		t.Fatalf("stderr = %q, want the refusal", r.stderr)
	}
	if strings.Contains(r.stderr.String(), testSetupToken) || strings.Contains(r.stderr.String(), testAdminEmail) {
		t.Fatal("stderr carries the token or the email")
	}
}

func TestBootstrapAdmin_RequiresEmail(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"bootstrap-admin"},
		{"bootstrap-admin", "--email", ""},
		{"bootstrap-admin", "--email", testAdminEmail, "extra"},
	} {
		r := newRig()
		if code := r.run(args...); code != exitUsage {
			t.Fatalf("%v: exit = %d, want %d", args, code, exitUsage)
		}
		if r.bootstrapper.n != 0 || r.stdout.Len() != 0 {
			t.Fatalf("%v: use case ran or stdout written", args)
		}
	}
}
