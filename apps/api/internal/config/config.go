// Package config reads the apps/api commands' settings from the environment.
//
// Each database role has its own connection URL (to-be section 9.2): request
// handlers use iris_app, the platform merchant listing uses the read-only
// iris_platform, the outbox relay uses iris_worker and cmd/migrate uses
// iris_migrator. The API process never reads the migrator URL.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
)

// Environment variable names of the per-role connection URLs.
const (
	EnvAppDatabaseURL      = "IRIS_APP_DATABASE_URL"
	EnvWorkerDatabaseURL   = "IRIS_WORKER_DATABASE_URL"
	EnvPlatformDatabaseURL = "IRIS_PLATFORM_DATABASE_URL"
	EnvMigratorDatabaseURL = "IRIS_MIGRATOR_DATABASE_URL"
)

// Environment variable names for the outbound SMTP mailer.
const (
	EnvMailerHost     = "MAILER_HOST"
	EnvMailerPort     = "MAILER_PORT"
	EnvMailerFrom     = "MAILER_FROM"
	EnvMailerUsername = "MAILER_USERNAME"
	EnvMailerPassword = "MAILER_PASSWORD"
	EnvMailerTLSMode  = "MAILER_TLS_MODE"
)

// Environment variable name of the acquirer bearer token.
const EnvAcquirerToken = "ACQUIRER_TOKEN"

// Environment variable names of the access-token signing keys (ADR-0006).
const (
	EnvJWTSigningKeys = "JWT_SIGNING_KEYS"
	EnvJWTActiveKID   = "JWT_ACTIVE_KID"
)

// Environment variable names of the refresh-token session settings (ADR-0005).
const (
	EnvRefreshTokenTTL    = "REFRESH_TOKEN_TTL"
	EnvRefreshGraceWindow = "REFRESH_GRACE_WINDOW"
)

// Environment variable name of the public web origin used to build links in
// outbound emails (verification and password reset).
const EnvPublicWebURL = "PUBLIC_WEB_URL"

// EnvTrustedProxies names the comma-separated IP addresses and CIDR networks of
// the reverse proxies whose X-Forwarded-For is believed.
const EnvTrustedProxies = "TRUSTED_PROXIES"

// Environment variable names of the rate limits.
const (
	EnvRateLimitLoginPerMin  = "RATE_LIMIT_LOGIN_PER_MIN"
	EnvRateLimitSignUpPerMin = "RATE_LIMIT_SIGNUP_PER_MIN"
)

// redactedValue replaces a secret wherever a Config is formatted.
const redactedValue = "[REDACTED]"

// Defaults point at the local Compose Postgres with the role passwords of
// infra/docker/.env.example, and at the local Mailpit SMTP container.
// Any other environment sets the variables above.
const (
	defaultAppDatabaseURL      = "postgres://iris_app:iris_app@localhost:15432/iris?sslmode=disable"
	defaultWorkerDatabaseURL   = "postgres://iris_worker:iris_worker@localhost:15432/iris?sslmode=disable"
	defaultPlatformDatabaseURL = "postgres://iris_platform:iris_platform@localhost:15432/iris?sslmode=disable"
	defaultMigratorDatabaseURL = "postgres://iris_migrator:iris_migrator@localhost:15432/iris?sslmode=disable"

	defaultMailerHost    = "localhost"
	defaultMailerPort    = 11025
	defaultMailerFrom    = "no-reply@iris-gate.local"
	defaultMailerTLSMode = MailerTLSNone

	minMailerPort = 1
	maxMailerPort = 65535

	defaultRefreshTokenTTL    = 7 * 24 * time.Hour
	defaultRefreshGraceWindow = 10 * time.Second
	defaultPublicWebURL       = "http://localhost:3000"

	defaultLoginPerMinute  = 10
	defaultSignUpPerMinute = 5
	// maxRateLimitPerMinute rejects a value that would switch the limit off in
	// practice.
	maxRateLimitPerMinute = 10_000
)

// MailerTLSMode controls how the SMTP mailer negotiates transport encryption.
type MailerTLSMode string

const (
	// MailerTLSNone uses plaintext SMTP (local Mailpit).
	MailerTLSNone MailerTLSMode = "none"
	// MailerTLSStartTLS upgrades the SMTP connection with STARTTLS.
	MailerTLSStartTLS MailerTLSMode = "starttls"
)

// Configuration validation errors. None of them echo secret values.
var (
	// ErrEmptyDatabaseURL is returned when a connection URL variable is set but
	// empty: pgx would otherwise fall back to libpq defaults and connect as
	// someone else.
	ErrEmptyDatabaseURL = errors.New("database URL is empty")
	// ErrInvalidMailerHost is returned when MAILER_HOST is empty or contains control characters.
	ErrInvalidMailerHost = errors.New("mailer host is invalid")
	// ErrInvalidMailerPort is returned when MAILER_PORT is not an integer in 1..65535.
	ErrInvalidMailerPort = errors.New("mailer port must be between 1 and 65535")
	// ErrInvalidMailerFrom is returned when MAILER_FROM is empty, contains control characters, or fails RFC 5322 parsing.
	ErrInvalidMailerFrom = errors.New("mailer from address is invalid")
	// ErrInvalidMailerTLSMode is returned when MAILER_TLS_MODE is neither "none" nor "starttls".
	ErrInvalidMailerTLSMode = errors.New("mailer TLS mode must be none or starttls")
	// ErrInvalidMailerAuth is returned when MAILER_PASSWORD is set without MAILER_USERNAME or credentials contain control characters.
	ErrInvalidMailerAuth = errors.New("mailer authentication settings are invalid")
	// ErrInvalidPublicWebURL is returned when PUBLIC_WEB_URL is not an absolute
	// https URL (or http on a loopback host) without userinfo, query or fragment.
	ErrInvalidPublicWebURL = errors.New("public web URL is invalid")
	// ErrInvalidTrustedProxies is returned when an entry of TRUSTED_PROXIES is
	// not an IP address or CIDR network, has a zone, is IPv4-mapped, or covers
	// every address (/0), which would let any client choose its own address.
	ErrInvalidTrustedProxies = errors.New("trusted proxies must be a comma-separated list of IP addresses or CIDR networks narrower than /0")
	// ErrInvalidRateLimit is returned when a RATE_LIMIT_* variable is not an
	// integer in 1..10000. There is no value that disables a limit.
	ErrInvalidRateLimit = errors.New("rate limit must be between 1 and 10000 requests per minute")
)

// ErrInvalidJWTKeys is returned when the access-token signing key settings are
// incomplete or invalid. Auth is enabled as soon as either JWT variable is
// set, and then both must describe a usable key set: there is no fallback key.
var ErrInvalidJWTKeys = errors.New("JWT signing key settings are invalid")

// Session duration validation errors.
var (
	// ErrInvalidRefreshTokenTTL is returned when REFRESH_TOKEN_TTL is not a positive Go duration.
	ErrInvalidRefreshTokenTTL = errors.New("refresh token TTL must be a positive duration")
	// ErrInvalidRefreshGraceWindow is returned when REFRESH_GRACE_WINDOW is not a positive Go duration.
	ErrInvalidRefreshGraceWindow = errors.New("refresh grace window must be a positive duration")
	// ErrRefreshGraceWindowTooLong is returned when REFRESH_GRACE_WINDOW is not
	// shorter than REFRESH_TOKEN_TTL. A window that long would let a rotated
	// token be replayed for the rest of the refresh token's life (ADR-0005).
	ErrRefreshGraceWindowTooLong = errors.New("refresh grace window must be shorter than the refresh token TTL")
)

// SecretString holds a secret and prints as [REDACTED] in fmt, slog, JSON and
// text encodings. Read the value with an explicit string(s) conversion.
type SecretString string

// String redacts the secret.
func (SecretString) String() string { return redactedValue }

// GoString redacts the secret under %#v.
func (SecretString) GoString() string { return redactedValue }

// LogValue implements slog.LogValuer. slog resolves it only for a top-level
// attribute value; a SecretString nested in a struct is covered by MarshalJSON
// and MarshalText instead.
func (SecretString) LogValue() slog.Value { return slog.StringValue(redactedValue) }

// MarshalJSON redacts the secret under encoding/json, so json.Marshal of a
// Config, or slog.JSONHandler logging one, never writes the secret.
func (SecretString) MarshalJSON() ([]byte, error) { return json.Marshal(redactedValue) }

// MarshalText redacts the secret for encoders that use encoding.TextMarshaler
// (slog.TextHandler, encoding/xml, JSON map keys).
func (SecretString) MarshalText() ([]byte, error) { return []byte(redactedValue), nil }

// MailerConfig holds the outbound SMTP settings.
type MailerConfig struct {
	Host     string
	Port     int
	From     string
	Username string
	// Password is optional and must never appear in logs or error text.
	Password SecretString
	TLSMode  MailerTLSMode
}

// String formats MailerConfig with Password redacted so formatting cannot leak credentials.
func (m MailerConfig) String() string {
	password := ""
	if m.Password != "" {
		password = redactedValue
	}
	return fmt.Sprintf("MailerConfig{Host:%q Port:%d From:%q Username:%q Password:%q TLSMode:%q}",
		m.Host, m.Port, m.From, m.Username, password, m.TLSMode)
}

// LogValue implements slog.LogValuer so structured logs never emit Password in clear.
func (m MailerConfig) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("host", m.Host),
		slog.Int("port", m.Port),
		slog.String("from", m.From),
		slog.String("tls_mode", string(m.TLSMode)),
		slog.Bool("auth_configured", m.Username != ""),
	}
	return slog.GroupValue(attrs...)
}

// Config is the API process configuration (cmd/api and cmd/irisctl).
type Config struct {
	HTTPAddr string
	// AppDatabaseURL connects as iris_app: DML only, never DDL.
	AppDatabaseURL SecretString
	// WorkerDatabaseURL connects as iris_worker, for the outbox relay.
	WorkerDatabaseURL SecretString
	// PlatformDatabaseURL connects as iris_platform: SELECT across every
	// tenant, for the platform console reads. Platform writes use iris_app.
	PlatformDatabaseURL SecretString
	KafkaBroker         string
	Env                 string

	// AcquirerURL empty selects FakeAcquirer (dev and CI).
	// Point it at a sandbox when a real acquirer integration lands.
	AcquirerURL   string
	AcquirerToken SecretString

	// Relay worker: turn it off in environments without Kafka (CI unit tests).
	RelayEnabled bool

	// Mailer holds outbound SMTP settings (defaults target local Mailpit).
	Mailer MailerConfig

	// PublicWebURL is the absolute origin of the web dashboard used to build
	// email-verification and password-reset links (default http://localhost:3000).
	// Plain http is accepted only on loopback hosts.
	PublicWebURL string
	// PublicWebURLIsDefault reports whether PublicWebURL fell back to the
	// built-in local default because PUBLIC_WEB_URL was unset.
	PublicWebURLIsDefault bool

	// JWTSigningKeys is the JSON array of Ed25519 private keys and JWTActiveKID
	// the kid that signs new tokens (ADR-0006). Both empty means auth is not
	// enabled; either one set means both are validated at load.
	JWTSigningKeys SecretString
	JWTActiveKID   string

	// RefreshTokenTTL is how long an opaque refresh token lives (default 168h / 7d).
	RefreshTokenTTL time.Duration
	// RefreshGraceWindow is how long after a rotation a parallel request with
	// the rotated token may replay without revoking the family (ADR-0005, default 10s).
	// It must be shorter than RefreshTokenTTL.
	RefreshGraceWindow time.Duration

	// TrustedProxies are the reverse proxies whose X-Forwarded-For names the
	// client. Empty (the default) means forwarding headers are ignored.
	TrustedProxies []netip.Prefix

	// LoginPerMinute (default 10) and SignUpPerMinute (default 5) are the
	// requests one client address may make per minute on each route. One email
	// may receive twice as many.
	LoginPerMinute  int
	SignUpPerMinute int
}

// MigratorConfig is the cmd/migrate configuration.
type MigratorConfig struct {
	// DatabaseURL connects as iris_migrator, the owner of the schema.
	DatabaseURL SecretString
}

// Load reads the API process configuration.
func Load() (Config, error) {
	mailerCfg, err := loadMailer()
	if err != nil {
		return Config{}, err
	}
	publicWebURL, publicWebURLIsDefault, err := loadPublicWebURL()
	if err != nil {
		return Config{}, err
	}
	refreshTTL, err := loadPositiveDuration(EnvRefreshTokenTTL, defaultRefreshTokenTTL, ErrInvalidRefreshTokenTTL)
	if err != nil {
		return Config{}, err
	}
	refreshGrace, err := loadPositiveDuration(EnvRefreshGraceWindow, defaultRefreshGraceWindow, ErrInvalidRefreshGraceWindow)
	if err != nil {
		return Config{}, err
	}
	// A grace window at least as long as the TTL would let a rotated token be
	// replayed for the rest of its life, which defeats ADR-0005's reuse window.
	if refreshGrace >= refreshTTL {
		return Config{}, fmt.Errorf("%s: %w", EnvRefreshGraceWindow, ErrRefreshGraceWindowTooLong)
	}
	trustedProxies, err := parseTrustedProxies(env(EnvTrustedProxies, ""))
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", EnvTrustedProxies, err)
	}
	loginPerMinute, err := loadRateLimit(EnvRateLimitLoginPerMin, defaultLoginPerMinute)
	if err != nil {
		return Config{}, err
	}
	signUpPerMinute, err := loadRateLimit(EnvRateLimitSignUpPerMin, defaultSignUpPerMinute)
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		HTTPAddr:              env("HTTP_ADDR", ":8080"),
		AppDatabaseURL:        SecretString(env(EnvAppDatabaseURL, defaultAppDatabaseURL)),
		WorkerDatabaseURL:     SecretString(env(EnvWorkerDatabaseURL, defaultWorkerDatabaseURL)),
		PlatformDatabaseURL:   SecretString(env(EnvPlatformDatabaseURL, defaultPlatformDatabaseURL)),
		KafkaBroker:           env("KAFKA_BROKER", "localhost:19092"),
		Env:                   env("ENV", "dev"),
		AcquirerURL:           env("ACQUIRER_URL", ""),
		AcquirerToken:         SecretString(env(EnvAcquirerToken, "")),
		RelayEnabled:          env("RELAY_ENABLED", "true") == "true",
		Mailer:                mailerCfg,
		PublicWebURL:          publicWebURL,
		PublicWebURLIsDefault: publicWebURLIsDefault,
		JWTSigningKeys:        SecretString(env(EnvJWTSigningKeys, "")),
		JWTActiveKID:          env(EnvJWTActiveKID, ""),
		RefreshTokenTTL:       refreshTTL,
		RefreshGraceWindow:    refreshGrace,
		TrustedProxies:        trustedProxies,
		LoginPerMinute:        loginPerMinute,
		SignUpPerMinute:       signUpPerMinute,
	}
	if err := validateJWTKeys(cfg.JWTSigningKeys, cfg.JWTActiveKID); err != nil {
		return Config{}, err
	}
	if err := requireURL(EnvAppDatabaseURL, cfg.AppDatabaseURL); err != nil {
		return Config{}, err
	}
	if err := requireURL(EnvWorkerDatabaseURL, cfg.WorkerDatabaseURL); err != nil {
		return Config{}, err
	}
	if err := requireURL(EnvPlatformDatabaseURL, cfg.PlatformDatabaseURL); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// LoadMigrator reads the cmd/migrate configuration.
func LoadMigrator() (MigratorConfig, error) {
	cfg := MigratorConfig{DatabaseURL: SecretString(env(EnvMigratorDatabaseURL, defaultMigratorDatabaseURL))}
	if err := requireURL(EnvMigratorDatabaseURL, cfg.DatabaseURL); err != nil {
		return MigratorConfig{}, err
	}
	return cfg, nil
}

// validateJWTKeys fails closed: when auth is enabled (either variable set) the
// key set must parse and its active key must be usable now. Errors never echo
// key material.
func validateJWTKeys(signingKeys SecretString, activeKID string) error {
	if signingKeys == "" && activeKID == "" {
		return nil
	}
	if _, err := tokens.ParseKeySet(string(signingKeys), activeKID, time.Now()); err != nil {
		return fmt.Errorf("%s/%s: %w: %w", EnvJWTSigningKeys, EnvJWTActiveKID, ErrInvalidJWTKeys, err)
	}
	return nil
}

func loadMailer() (MailerConfig, error) {
	host := env(EnvMailerHost, defaultMailerHost)
	if strings.TrimSpace(host) == "" || hasControlChar(host) {
		return MailerConfig{}, fmt.Errorf("%s: %w", EnvMailerHost, ErrInvalidMailerHost)
	}

	rawPort := env(EnvMailerPort, strconv.Itoa(defaultMailerPort))
	port, err := strconv.Atoi(strings.TrimSpace(rawPort))
	if err != nil || port < minMailerPort || port > maxMailerPort {
		return MailerConfig{}, fmt.Errorf("%s: %w", EnvMailerPort, ErrInvalidMailerPort)
	}

	from := env(EnvMailerFrom, defaultMailerFrom)
	if !isValidMailAddress(from) {
		return MailerConfig{}, fmt.Errorf("%s: %w", EnvMailerFrom, ErrInvalidMailerFrom)
	}

	username := env(EnvMailerUsername, "")
	password := SecretString(env(EnvMailerPassword, ""))
	if (password != "" && username == "") || hasControlChar(username) || hasControlChar(string(password)) {
		return MailerConfig{}, fmt.Errorf("%s: %w", EnvMailerUsername, ErrInvalidMailerAuth)
	}

	tlsMode := MailerTLSMode(env(EnvMailerTLSMode, string(defaultMailerTLSMode)))
	if tlsMode != MailerTLSNone && tlsMode != MailerTLSStartTLS {
		return MailerConfig{}, fmt.Errorf("%s: %w", EnvMailerTLSMode, ErrInvalidMailerTLSMode)
	}

	return MailerConfig{
		Host:     strings.TrimSpace(host),
		Port:     port,
		From:     from,
		Username: username,
		Password: password,
		TLSMode:  tlsMode,
	}, nil
}

func isValidMailAddress(raw string) bool {
	if strings.TrimSpace(raw) == "" || hasControlChar(raw) {
		return false
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || hasControlChar(addr.Address) || hasControlChar(addr.Name) {
		return false
	}
	local, domain, ok := strings.Cut(addr.Address, "@")
	return ok && local != "" && domain != "" && !strings.ContainsAny(addr.Address, " \t")
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func loadPublicWebURL() (string, bool, error) {
	raw, isSet := os.LookupEnv(EnvPublicWebURL)
	if !isSet {
		return defaultPublicWebURL, true, nil
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || hasControlChar(raw) {
		return "", false, fmt.Errorf("%s: %w", EnvPublicWebURL, ErrInvalidPublicWebURL)
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false, fmt.Errorf("%s: %w", EnvPublicWebURL, ErrInvalidPublicWebURL)
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return "", false, fmt.Errorf("%s: %w", EnvPublicWebURL, ErrInvalidPublicWebURL)
	}
	return strings.TrimRight(trimmed, "/"), false, nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" || (strings.HasSuffix(h, ".localhost") && !strings.HasPrefix(h, ".") && !strings.Contains(h, "..")) {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == "" && addr.IsLoopback()
	}
	return false
}

// loadRateLimit reads a number of requests per minute. An unset variable is the
// default; an empty one is an error, as for every other invalid value.
func loadRateLimit(name string, def int) (int, error) {
	limit, err := strconv.Atoi(strings.TrimSpace(env(name, strconv.Itoa(def))))
	if err != nil || limit < 1 || limit > maxRateLimitPerMinute {
		return 0, fmt.Errorf("%s: %w", name, ErrInvalidRateLimit)
	}
	return limit, nil
}

// parseTrustedProxies reads a comma-separated list of addresses and networks.
// A single address becomes a network of one, and host bits are masked. A blank
// list trusts no proxy.
//
// It refuses the whole list, rather than skip an entry, when one entry is:
//   - empty or not an address or network, which is a typo: skipping it would
//     count every client behind that proxy as one
//   - an address with a zone, or an IPv4-mapped one: the resolver compares
//     addresses without either, so the entry would never match
//   - a /0 network, which would let any client choose its own address
func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var proxies []netip.Prefix
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			addr, err := netip.ParseAddr(entry)
			if err != nil || addr.Zone() != "" {
				return nil, ErrInvalidTrustedProxies
			}
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		if prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return nil, ErrInvalidTrustedProxies
		}
		proxies = append(proxies, prefix.Masked())
	}
	return proxies, nil
}

func loadPositiveDuration(name string, def time.Duration, errInvalid error) (time.Duration, error) {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return def, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s: %w", name, errInvalid)
	}
	return d, nil
}

func requireURL(name string, value SecretString) error {
	if value == "" {
		return fmt.Errorf("%s: %w", name, ErrEmptyDatabaseURL)
	}
	return nil
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return def
}
