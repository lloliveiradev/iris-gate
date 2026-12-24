package application

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// MaxAPIKeyNameRunes matches CreateApiKeyRequest.name maxLength in
// libs/contracts/http/identity.openapi.yaml.
const MaxAPIKeyNameRunes = 80

// IssueAPIKeyInput is the scoped merchant, key attributes and audit actor of
// the API key to issue. MerchantID must come from the caller's authenticated
// scope, never from an untrusted request body. Kind and Name are required;
// ExpiresAt is optional and must be strictly in the future when set.
type IssueAPIKeyInput struct {
	MerchantID uuid.UUID
	Kind       domain.APIKeyKind
	Name       string
	Scopes     []string
	ExpiresAt  *time.Time
	Actor      actor.Actor
}

// IssueAPIKeyOutput returns the stored API key and its token. For secret
// (`irk_<prefix>.<secret>`) and restricted (`irr_<prefix>.<secret>`) keys the
// secret is visible only once; after this return, only the Argon2id hash
// survives. For a publishable key (`ipk_<prefix>`) there is no secret and no
// hash. String, GoString and LogValue redact the token and leave out the hash.
type IssueAPIKeyOutput struct {
	APIKey domain.APIKey
	Token  string
}

// String describes the issued key without the token or hash.
func (o IssueAPIKeyOutput) String() string {
	return fmt.Sprintf(
		"IssueAPIKeyOutput{id=%s merchant=%s kind=%s name=%q prefix=%s token=%s}",
		o.APIKey.ID, o.APIKey.MerchantID, o.APIKey.Kind, o.APIKey.Name, o.APIKey.Prefix, redacted,
	)
}

// GoString implements fmt.GoStringer without the token or hash.
func (o IssueAPIKeyOutput) GoString() string {
	return fmt.Sprintf(
		"application.IssueAPIKeyOutput{ID:%q, MerchantID:%q, Kind:%q, Name:%q, Prefix:%q, Token:%q}",
		o.APIKey.ID.String(), o.APIKey.MerchantID.String(), o.APIKey.Kind, o.APIKey.Name, o.APIKey.Prefix, redacted,
	)
}

// LogValue implements slog.LogValuer without the token or hash.
func (o IssueAPIKeyOutput) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("id", o.APIKey.ID.String()),
		slog.String("merchant_id", o.APIKey.MerchantID.String()),
		slog.String("kind", string(o.APIKey.Kind)),
		slog.String("name", o.APIKey.Name),
		slog.String("prefix", o.APIKey.Prefix),
		slog.String("token", redacted),
	)
}

// IssueAPIKeyDeps are the collaborators of IssueAPIKeyUseCase.
type IssueAPIKeyDeps struct {
	Tx      IssueAPIKeyTransactor
	Audit   AuditLog
	Hasher  Hasher
	Secrets SecretGen
	Clock   Clock
	IDs     IDGen
}

// IssueAPIKeyUseCase issues an API key for a merchant and records
// api_key.created in the same transaction.
type IssueAPIKeyUseCase struct {
	tx      IssueAPIKeyTransactor
	audit   AuditLog
	hasher  Hasher
	secrets SecretGen
	clock   Clock
	ids     IDGen
}

// NewIssueAPIKeyUseCase wires the use case. Every dependency is required.
func NewIssueAPIKeyUseCase(deps IssueAPIKeyDeps) (*IssueAPIKeyUseCase, error) {
	switch {
	case deps.Tx == nil:
		return nil, fmt.Errorf("%w: transactor required", domain.ErrValidation)
	case deps.Audit == nil:
		return nil, fmt.Errorf("%w: audit log required", domain.ErrValidation)
	case deps.Hasher == nil:
		return nil, fmt.Errorf("%w: hasher required", domain.ErrValidation)
	case deps.Secrets == nil:
		return nil, fmt.Errorf("%w: secret generator required", domain.ErrValidation)
	case deps.Clock == nil:
		return nil, fmt.Errorf("%w: clock required", domain.ErrValidation)
	case deps.IDs == nil:
		return nil, fmt.Errorf("%w: id source required", domain.ErrValidation)
	}
	return &IssueAPIKeyUseCase{
		tx:      deps.Tx,
		audit:   deps.Audit,
		hasher:  deps.Hasher,
		secrets: deps.Secrets,
		clock:   deps.Clock,
		ids:     deps.IDs,
	}, nil
}

// Execute validates the input, hashes any generated secret before opening a
// database transaction, and inserts the key and its api_key.created audit
// event in one transaction. Publishable keys persist no hash and keep no
// secret; secret and restricted keys hash the generated secret via Hasher.
func (uc *IssueAPIKeyUseCase) Execute(ctx context.Context, in IssueAPIKeyInput) (IssueAPIKeyOutput, error) {
	now := uc.clock.Now()
	validated, err := validateIssueAPIKey(in, now)
	if err != nil {
		return IssueAPIKeyOutput{}, err
	}

	prefix, hash, token, err := uc.issueMaterial(validated.kind)
	if err != nil {
		return IssueAPIKeyOutput{}, err
	}
	if err := validateKindHash(validated.kind, hash); err != nil {
		return IssueAPIKeyOutput{}, err
	}

	key := domain.APIKey{
		ID:             uc.ids.NewUUID(),
		MerchantID:     validated.merchantID,
		Kind:           validated.kind,
		Name:           validated.name,
		Prefix:         prefix,
		Hash:           hash,
		Status:         domain.APIKeyActive,
		Scopes:         validated.scopes,
		CreatedByActor: formatAuditActor(validated.actor),
		CreatedAt:      now,
		ExpiresAt:      validated.expiresAt,
	}

	err = uc.tx.InIssueAPIKeyTx(ctx, func(ctx context.Context, tx IssueAPIKeyTx) error {
		merchant, err := tx.Merchants.GetByID(ctx, validated.merchantID)
		if err != nil {
			return err
		}
		if merchant.ID != validated.merchantID {
			return domain.ErrMerchantNotFound
		}
		if err := tx.Keys.Create(ctx, key); err != nil {
			return fmt.Errorf("save api key: %w", err)
		}
		return uc.appendCreated(ctx, tx.Raw, key, validated.actor, now)
	})
	if err != nil {
		return IssueAPIKeyOutput{}, err
	}

	return IssueAPIKeyOutput{
		APIKey: key,
		Token:  token,
	}, nil
}

type validatedIssueAPIKey struct {
	merchantID uuid.UUID
	kind       domain.APIKeyKind
	name       string
	scopes     []string
	expiresAt  *time.Time
	actor      actor.Actor
}

func validateIssueAPIKey(in IssueAPIKeyInput, now time.Time) (validatedIssueAPIKey, error) {
	if in.MerchantID == uuid.Nil {
		return validatedIssueAPIKey{}, fmt.Errorf("%w: merchant_id required", domain.ErrValidation)
	}
	kind, err := validateAPIKeyKind(in.Kind)
	if err != nil {
		return validatedIssueAPIKey{}, err
	}
	name, err := validateAPIKeyName(in.Name)
	if err != nil {
		return validatedIssueAPIKey{}, err
	}
	scopes, err := resolveAPIKeyScopes(kind, in.Scopes)
	if err != nil {
		return validatedIssueAPIKey{}, err
	}
	acted, err := actor.New(in.Actor.Type, in.Actor.ID, in.Actor.RequestID)
	if err != nil {
		return validatedIssueAPIKey{}, fmt.Errorf("%w: actor: %w", domain.ErrValidation, err)
	}
	if err := domain.ValidateAPIKeyExpiry(in.ExpiresAt, now); err != nil {
		return validatedIssueAPIKey{}, err
	}
	var expiresAt *time.Time
	if in.ExpiresAt != nil {
		utc := in.ExpiresAt.UTC()
		expiresAt = &utc
	}
	return validatedIssueAPIKey{
		merchantID: in.MerchantID,
		kind:       kind,
		name:       name,
		scopes:     scopes,
		expiresAt:  expiresAt,
		actor:      acted,
	}, nil
}

func validateAPIKeyKind(kind domain.APIKeyKind) (domain.APIKeyKind, error) {
	switch kind {
	case domain.APIKeySecret, domain.APIKeyRestricted, domain.APIKeyPublishable:
		return kind, nil
	default:
		return "", fmt.Errorf("%w: api key kind %q", domain.ErrValidation, kind)
	}
}

func validateAPIKeyName(raw string) (string, error) {
	if hasControlChar(raw) {
		return "", fmt.Errorf("%w: api key name contains control characters", domain.ErrValidation)
	}
	name := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(name)
	if n < 1 || n > MaxAPIKeyNameRunes {
		return "", fmt.Errorf("%w: api key name length %d", domain.ErrValidation, n)
	}
	return name, nil
}

func resolveAPIKeyScopes(kind domain.APIKeyKind, requested []string) ([]string, error) {
	switch kind {
	case domain.APIKeySecret:
		if len(requested) > 0 {
			return nil, fmt.Errorf("%w: secret api keys do not accept scopes", domain.ErrValidation)
		}
		return []string{}, nil
	case domain.APIKeyPublishable:
		if len(requested) > 0 {
			return nil, fmt.Errorf("%w: publishable api keys do not accept scopes", domain.ErrValidation)
		}
		return []string{}, nil
	case domain.APIKeyRestricted:
		if len(requested) == 0 {
			return nil, fmt.Errorf("%w: restricted api keys require at least one scope", domain.ErrValidation)
		}
		allowed := domain.SecretKeyPermissions()
		seen := make(map[string]struct{}, len(requested))
		for _, scope := range requested {
			if !slices.Contains(allowed, domain.Permission(scope)) {
				return nil, fmt.Errorf("%w: api key scope %q is not allowed", domain.ErrValidation, scope)
			}
			if _, dup := seen[scope]; dup {
				return nil, fmt.Errorf("%w: duplicate api key scope %q", domain.ErrValidation, scope)
			}
			seen[scope] = struct{}{}
		}
		return slices.Clone(requested), nil
	default:
		return nil, fmt.Errorf("%w: api key kind %q", domain.ErrValidation, kind)
	}
}

// validateKindHash enforces the same invariant as domain.requireKindHash before
// persisting: publishable keys carry no hash, while secret and restricted keys
// must carry one.
func validateKindHash(kind domain.APIKeyKind, hash string) error {
	switch kind {
	case domain.APIKeyPublishable:
		if hash != "" {
			return fmt.Errorf("%w: a publishable key has no hash", domain.ErrAPIKeyInvalid)
		}
	case domain.APIKeySecret, domain.APIKeyRestricted:
		if hash == "" {
			return fmt.Errorf("%w: a %s key needs a hash", domain.ErrAPIKeyInvalid, kind)
		}
	default:
		return fmt.Errorf("%w: kind %q", domain.ErrAPIKeyInvalid, kind)
	}
	return nil
}

func (uc *IssueAPIKeyUseCase) issueMaterial(kind domain.APIKeyKind) (prefix, hash, token string, err error) {
	prefix, secret, err := uc.secrets.NewToken()
	if err != nil {
		return "", "", "", err
	}
	switch kind {
	case domain.APIKeyPublishable:
		// Publishable keys are public: keep no secret and store a NULL hash.
		return prefix, "", domain.PublishableTokenScheme + "_" + prefix, nil
	case domain.APIKeySecret:
		hash, err = uc.hasher.Hash(secret)
		if err != nil {
			return "", "", "", err
		}
		return prefix, hash, domain.FormatToken(prefix, secret), nil
	case domain.APIKeyRestricted:
		hash, err = uc.hasher.Hash(secret)
		if err != nil {
			return "", "", "", err
		}
		return prefix, hash, domain.RestrictedTokenScheme + "_" + prefix + "." + secret, nil
	default:
		return "", "", "", fmt.Errorf("%w: api key kind %q", domain.ErrValidation, kind)
	}
}

func (uc *IssueAPIKeyUseCase) appendCreated(
	ctx context.Context,
	rawTx Tx,
	key domain.APIKey,
	acted actor.Actor,
	now time.Time,
) error {
	var expiresAt any
	if key.ExpiresAt != nil {
		expiresAt = key.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	merchantID := key.MerchantID
	data := map[string]any{
		"id":         key.ID.String(),
		"kind":       string(key.Kind),
		"name":       key.Name,
		"prefix":     key.Prefix,
		"scopes":     slices.Clone(key.Scopes),
		"expires_at": expiresAt,
	}
	event, err := domain.NewAuditEvent(
		uc.ids.NewUUID(), &merchantID, ActionAPIKeyCreated, APIKeyEntityType, key.ID.String(),
		acted, data, now,
	)
	if err != nil {
		return err
	}
	if _, err := uc.audit.Append(ctx, rawTx, event); err != nil {
		return fmt.Errorf("audit api key created: %w", err)
	}
	return nil
}

func formatAuditActor(acted actor.Actor) string {
	return string(acted.Type) + ":" + acted.ID
}
