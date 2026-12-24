package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Exit codes of irisctl.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

const (
	cmdCreateMerchant = "create-merchant"
	cmdIssueAPIKey    = "issue-api-key"
	cmdRevokeAPIKey   = "revoke-api-key"
	cmdBootstrapAdmin = "bootstrap-admin"
)

// irisctlActorID identifies irisctl in the audit log when it runs an audited
// command such as issue-api-key or revoke-api-key.
const irisctlActorID = "irisctl"

// passwordSetupConfirmPath is the route that spends the password_setup token
// bootstrap-admin prints (owner decision 16: the path and the token, not a
// page URL).
const passwordSetupConfirmPath = "/v1/auth/password-reset/confirm"

const usageText = `irisctl: operator CLI for merchants, API keys and the first platform admin.

Usage:
  irisctl create-merchant --legal-name <name> --document <14 digits> --contact-email <email> [--active]
  irisctl issue-api-key   --merchant-id <uuid> [--kind secret|restricted|publishable] [--name <name>] [--scopes <a,b>] [--expires-at <rfc3339>]
  irisctl revoke-api-key  --merchant-id <uuid> --id <uuid>
  irisctl bootstrap-admin --email <email>

Pass --active on create-merchant for local/dev onboarding so the merchant starts
active and can call payment routes immediately; without it, new merchants start
pending. For issue-api-key, --kind defaults to secret when --scopes is empty;
--scopes requires --kind restricted and is disallowed for other kinds; --name
defaults to "legacy"; --expires-at is an optional RFC 3339 timestamp in the
future.

bootstrap-admin creates the first platform admin, without a password, and fails
when a platform admin already exists. It prints a single-use setup token that
expires in one hour: POST {"token", "new_password"} to confirm_path to set the
password.

Output is one JSON object on stdout. The API key secret (issue-api-key) and the
setup token (bootstrap-admin) are printed once and are never stored in clear or
logged. Environment: IRIS_APP_DATABASE_URL.
`

// Ports consumed by the CLI, shaped by the commands that need them. The
// identity use cases satisfy them.
type (
	merchantCreator interface {
		Execute(ctx context.Context, in identityapp.CreateMerchantInput) (domain.Merchant, error)
	}
	apiKeyIssuer interface {
		Execute(ctx context.Context, in identityapp.IssueAPIKeyInput) (identityapp.IssueAPIKeyOutput, error)
	}
	apiKeyRevoker interface {
		Execute(ctx context.Context, in identityapp.RevokeAPIKeyInput) (domain.APIKey, error)
	}
	adminBootstrapper interface {
		Execute(ctx context.Context, in identityapp.BootstrapAdminInput) (identityapp.BootstrapAdminOutput, error)
	}
)

// cli dispatches the subcommands to the identity use cases.
type cli struct {
	createMerchant merchantCreator
	issueAPIKey    apiKeyIssuer
	revokeAPIKey   apiKeyRevoker
	bootstrapAdmin adminBootstrapper
	stdout         io.Writer
	stderr         io.Writer
}

// run executes one command and returns the process exit code.
func (c cli) run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(c.stderr, usageText)
		return exitUsage
	}
	name, rest := args[0], args[1:]

	var (
		out any
		err error
	)
	switch name {
	case cmdCreateMerchant:
		out, err = c.runCreateMerchant(ctx, rest)
	case cmdIssueAPIKey:
		out, err = c.runIssueAPIKey(ctx, rest)
	case cmdRevokeAPIKey:
		out, err = c.runRevokeAPIKey(ctx, rest)
	case cmdBootstrapAdmin:
		out, err = c.runBootstrapAdmin(ctx, rest)
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(c.stdout, usageText)
		return exitOK
	default:
		_, _ = fmt.Fprintf(c.stderr, "irisctl: unknown command %q\n\n%s", name, usageText)
		return exitUsage
	}

	var usageErr usageError
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.As(err, &usageErr):
		_, _ = fmt.Fprintf(c.stderr, "irisctl %s: %v\n", name, err)
		return exitUsage
	case err != nil:
		_, _ = fmt.Fprintf(c.stderr, "irisctl %s: %v\n", name, err)
		return exitError
	}
	if err := json.NewEncoder(c.stdout).Encode(out); err != nil {
		_, _ = fmt.Fprintf(c.stderr, "irisctl %s: write output: %v\n", name, err)
		return exitError
	}
	return exitOK
}

// usageError marks a mistake in the arguments, as opposed to a failed command.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func (c cli) newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	return fs
}

// parse parses args and rejects stray positional arguments.
func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{msg: fmt.Sprintf("unexpected argument %q", fs.Arg(0))}
	}
	return nil
}

type merchantOutput struct {
	ID        string `json:"id"`
	LegalName string `json:"legal_name"`
	Status    string `json:"status"`
}

func (c cli) runCreateMerchant(ctx context.Context, args []string) (any, error) {
	fs := c.newFlagSet(cmdCreateMerchant)
	legalName := fs.String("legal-name", "", "merchant legal name (required)")
	document := fs.String("document", "", "14-digit document (required)")
	contactEmail := fs.String("contact-email", "", "contact email (required)")
	active := fs.Bool("active", false, "activate merchant on creation (local/dev onboarding; default starts pending)")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	if *legalName == "" || *document == "" || *contactEmail == "" {
		return nil, usageError{msg: "--legal-name, --document and --contact-email are required"}
	}

	m, err := c.createMerchant.Execute(ctx, identityapp.CreateMerchantInput{
		LegalName:    *legalName,
		Document:     *document,
		ContactEmail: *contactEmail,
		Active:       *active,
	})
	if err != nil {
		return nil, fmt.Errorf("create merchant: %w", err)
	}
	return merchantOutput{ID: m.ID.String(), LegalName: m.LegalName, Status: string(m.Status)}, nil
}

// issuedKeyOutput carries the API key token once, produced by issue-api-key
// (bootstrap-admin carries a setup token in bootstrapAdminOutput).
type issuedKeyOutput struct {
	ID         string   `json:"id"`
	MerchantID string   `json:"merchant_id"`
	Kind       string   `json:"kind"`
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  *string  `json:"expires_at,omitempty"`
	Secret     string   `json:"secret"`
}

func (c cli) runIssueAPIKey(ctx context.Context, args []string) (any, error) {
	fs := c.newFlagSet(cmdIssueAPIKey)
	merchantID := fs.String("merchant-id", "", "merchant UUID (required)")
	kindFlag := fs.String("kind", "", "API key kind: secret, restricted, or publishable (default: secret when --scopes is empty)")
	nameFlag := fs.String("name", domain.LegacyAPIKeyName, "API key name (default: legacy)")
	scopesFlag := fs.String("scopes", "", "comma-separated scopes (only with --kind restricted)")
	expiresAtFlag := fs.String("expires-at", "", "optional expiry timestamp in RFC 3339 format")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	id, err := parseUUIDFlag("--merchant-id", *merchantID)
	if err != nil {
		return nil, err
	}
	scopes := splitScopes(*scopesFlag)
	kind, err := resolveIssueKeyKind(*kindFlag, scopes)
	if err != nil {
		return nil, err
	}
	expiresAt, err := parseOptionalRFC3339Flag("--expires-at", *expiresAtFlag)
	if err != nil {
		return nil, err
	}

	issued, err := c.issueAPIKey.Execute(ctx, identityapp.IssueAPIKeyInput{
		MerchantID: id,
		Kind:       kind,
		Name:       *nameFlag,
		Scopes:     scopes,
		ExpiresAt:  expiresAt,
		Actor:      actor.Actor{Type: actor.TypeSystem, ID: irisctlActorID},
	})
	if err != nil {
		return nil, fmt.Errorf("issue api key: %w", err)
	}
	var outExpiresAt *string
	if issued.APIKey.ExpiresAt != nil {
		formatted := issued.APIKey.ExpiresAt.UTC().Format(time.RFC3339Nano)
		outExpiresAt = &formatted
	}
	return issuedKeyOutput{
		ID:         issued.APIKey.ID.String(),
		MerchantID: issued.APIKey.MerchantID.String(),
		Kind:       string(issued.APIKey.Kind),
		Name:       issued.APIKey.Name,
		Prefix:     issued.APIKey.Prefix,
		Scopes:     issued.APIKey.Scopes,
		ExpiresAt:  outExpiresAt,
		Secret:     issued.Token,
	}, nil
}

func parseOptionalRFC3339Flag(flagName, raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, usageError{msg: flagName + " must be an RFC 3339 timestamp"}
	}
	utc := parsed.UTC()
	return &utc, nil
}

func resolveIssueKeyKind(rawKind string, scopes []string) (domain.APIKeyKind, error) {
	if rawKind == "" {
		if len(scopes) > 0 {
			return "", usageError{msg: "--scopes requires --kind restricted"}
		}
		return domain.APIKeySecret, nil
	}
	switch kind := domain.APIKeyKind(rawKind); kind {
	case domain.APIKeySecret, domain.APIKeyPublishable:
		if len(scopes) > 0 {
			return "", usageError{msg: fmt.Sprintf("--scopes cannot be used with --kind %s; use --kind restricted", kind)}
		}
		return kind, nil
	case domain.APIKeyRestricted:
		return kind, nil
	default:
		return "", usageError{msg: fmt.Sprintf("unknown --kind %q: must be secret, restricted, or publishable", rawKind)}
	}
}

type revokedKeyOutput struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func (c cli) runRevokeAPIKey(ctx context.Context, args []string) (any, error) {
	fs := c.newFlagSet(cmdRevokeAPIKey)
	merchantIDFlag := fs.String("merchant-id", "", "merchant UUID (required)")
	keyID := fs.String("id", "", "API key UUID (required)")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	merchantID, err := parseUUIDFlag("--merchant-id", *merchantIDFlag)
	if err != nil {
		return nil, err
	}
	id, err := parseUUIDFlag("--id", *keyID)
	if err != nil {
		return nil, err
	}

	k, err := c.revokeAPIKey.Execute(ctx, identityapp.RevokeAPIKeyInput{
		MerchantID: merchantID,
		KeyID:      id,
		Actor:      actor.Actor{Type: actor.TypeSystem, ID: irisctlActorID},
	})
	if err != nil {
		return nil, fmt.Errorf("revoke api key: %w", err)
	}
	return revokedKeyOutput{ID: k.ID.String(), Status: string(k.Status)}, nil
}

// bootstrapAdminOutput carries the setup token. It is produced once, by
// bootstrap-admin, and holds neither the email nor the token hash.
type bootstrapAdminOutput struct {
	UserID      string `json:"user_id"`
	ConfirmPath string `json:"confirm_path"`
	SetupToken  string `json:"setup_token"`
	ExpiresAt   string `json:"expires_at"`
}

func (c cli) runBootstrapAdmin(ctx context.Context, args []string) (any, error) {
	fs := c.newFlagSet(cmdBootstrapAdmin)
	email := fs.String("email", "", "email of the first platform admin (required)")
	if err := parse(fs, args); err != nil {
		return nil, err
	}
	if *email == "" {
		return nil, usageError{msg: "--email is required"}
	}

	admin, err := c.bootstrapAdmin.Execute(ctx, identityapp.BootstrapAdminInput{Email: *email})
	if err != nil {
		return nil, fmt.Errorf("bootstrap admin: %w", err)
	}
	return bootstrapAdminOutput{
		UserID:      admin.UserID.String(),
		ConfirmPath: passwordSetupConfirmPath,
		SetupToken:  admin.SetupToken,
		ExpiresAt:   admin.ExpiresAt.UTC().Format(time.RFC3339),
	}, nil
}

func parseUUIDFlag(flagName, value string) (uuid.UUID, error) {
	if value == "" {
		return uuid.UUID{}, usageError{msg: flagName + " is required"}
	}
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.UUID{}, usageError{msg: flagName + " must be a UUID"}
	}
	return id, nil
}

// splitScopes turns "a, b" into ["a" "b"]; an empty input yields no scopes.
func splitScopes(raw string) []string {
	scopes := []string{}
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s != "" {
			scopes = append(scopes, s)
		}
	}
	return scopes
}
