package config_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"
	"github.com/iris-gate/iris-gate/libs/identity/infra/tokens"
)

// Shared fake, non-secret values used across configuration tests.
const (
	overrideURL            = "postgres://override@db.test:5432/iris?sslmode=disable"
	testAppDBPassword      = "app-db-test-secret"
	testWorkerDBPassword   = "worker-db-test-secret"
	testPlatformDBPassword = "platform-db-test-secret"
	testMigratorDBPassword = "migrator-db-test-secret"
	testAppDBURL           = "postgres://iris_app:" + testAppDBPassword + "@db.test:5432/iris?sslmode=disable"
	testWorkerDBURL        = "postgres://iris_worker:" + testWorkerDBPassword + "@db.test:5432/iris?sslmode=disable"
	testPlatformDBURL      = "postgres://iris_platform:" + testPlatformDBPassword + "@db.test:5432/iris?sslmode=disable"
	testMigratorDBURL      = "postgres://iris_migrator:" + testMigratorDBPassword + "@db.test:5432/iris?sslmode=disable"
	testAcquirerToken      = "acq-test-bearer-secret"
	expectedMailerHost     = "localhost"
	expectedMailerPort     = 11025
	expectedMailerFrom     = "no-reply@iris-gate.local"
	overrideMailerHost     = "smtp.example.test"
	overrideMailerPort     = "587"
	overrideMailerFrom     = "Iris Gate <mail@example.test>"
	overrideMailerUser     = "smtp-test-user"
	overrideMailerSecret   = "smtp-test-secret-credential"
	testJWTKID             = "test-kid"
	testJWTOtherKID        = "test-other-kid"
	testJWTMalformedKeys   = "not json"
	redactedMarker         = "[REDACTED]"

	sessionDurationTenSeconds = "10s"
	sessionGraceNineSeconds   = "9s"
	sessionGraceOneHour       = "1h"
)

func TestLoad_DatabaseURLs(t *testing.T) {
	tests := []struct {
		name         string
		env          map[string]string
		wantApp      string
		wantWorker   string
		wantPlatform string
		wantErr      error
	}{
		{
			name:         "defaults use the local app, worker and platform roles",
			wantApp:      "postgres://iris_app:iris_app@localhost:15432/iris?sslmode=disable",
			wantWorker:   "postgres://iris_worker:iris_worker@localhost:15432/iris?sslmode=disable",
			wantPlatform: "postgres://iris_platform:iris_platform@localhost:15432/iris?sslmode=disable",
		},
		{
			name: "environment overrides each role",
			env: map[string]string{
				config.EnvAppDatabaseURL:      testAppDBURL,
				config.EnvWorkerDatabaseURL:   testWorkerDBURL,
				config.EnvPlatformDatabaseURL: testPlatformDBURL,
			},
			wantApp:      testAppDBURL,
			wantWorker:   testWorkerDBURL,
			wantPlatform: testPlatformDBURL,
		},
		{
			name:    "empty app URL fails",
			env:     map[string]string{config.EnvAppDatabaseURL: ""},
			wantErr: config.ErrEmptyDatabaseURL,
		},
		{
			name:    "empty worker URL fails",
			env:     map[string]string{config.EnvWorkerDatabaseURL: ""},
			wantErr: config.ErrEmptyDatabaseURL,
		},
		{
			name:    "empty platform URL fails",
			env:     map[string]string{config.EnvPlatformDatabaseURL: ""},
			wantErr: config.ErrEmptyDatabaseURL,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.env)

			cfg, err := config.Load()

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if string(cfg.AppDatabaseURL) != tt.wantApp {
				t.Errorf("AppDatabaseURL = %q, want %q", string(cfg.AppDatabaseURL), tt.wantApp)
			}
			if string(cfg.WorkerDatabaseURL) != tt.wantWorker {
				t.Errorf("WorkerDatabaseURL = %q, want %q", string(cfg.WorkerDatabaseURL), tt.wantWorker)
			}
			if string(cfg.PlatformDatabaseURL) != tt.wantPlatform {
				t.Errorf("PlatformDatabaseURL = %q, want %q", string(cfg.PlatformDatabaseURL), tt.wantPlatform)
			}
		})
	}
}

func TestLoad_Mailer(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    config.MailerConfig
		wantErr error
	}{
		{
			name: "defaults point at local Mailpit",
			want: config.MailerConfig{
				Host:     expectedMailerHost,
				Port:     expectedMailerPort,
				From:     expectedMailerFrom,
				Username: "",
				Password: "",
				TLSMode:  config.MailerTLSNone,
			},
		},
		{
			name: "environment overrides all mailer fields",
			env: map[string]string{
				config.EnvMailerHost:     overrideMailerHost,
				config.EnvMailerPort:     overrideMailerPort,
				config.EnvMailerFrom:     overrideMailerFrom,
				config.EnvMailerUsername: overrideMailerUser,
				config.EnvMailerPassword: overrideMailerSecret,
				config.EnvMailerTLSMode:  string(config.MailerTLSStartTLS),
			},
			want: config.MailerConfig{
				Host:     overrideMailerHost,
				Port:     587,
				From:     overrideMailerFrom,
				Username: overrideMailerUser,
				Password: overrideMailerSecret,
				TLSMode:  config.MailerTLSStartTLS,
			},
		},
		{
			name:    "empty host fails",
			env:     map[string]string{config.EnvMailerHost: "   ", config.EnvMailerPassword: overrideMailerSecret},
			wantErr: config.ErrInvalidMailerHost,
		},
		{
			name:    "host with control character fails",
			env:     map[string]string{config.EnvMailerHost: "localhost\r\n"},
			wantErr: config.ErrInvalidMailerHost,
		},
		{
			name:    "port zero fails",
			env:     map[string]string{config.EnvMailerPort: "0", config.EnvMailerPassword: overrideMailerSecret},
			wantErr: config.ErrInvalidMailerPort,
		},
		{
			name:    "port above 65535 fails",
			env:     map[string]string{config.EnvMailerPort: "65536", config.EnvMailerPassword: overrideMailerSecret},
			wantErr: config.ErrInvalidMailerPort,
		},
		{
			name:    "non-numeric port fails",
			env:     map[string]string{config.EnvMailerPort: "smtp", config.EnvMailerPassword: overrideMailerSecret},
			wantErr: config.ErrInvalidMailerPort,
		},
		{
			name:    "empty from fails",
			env:     map[string]string{config.EnvMailerFrom: "", config.EnvMailerPassword: overrideMailerSecret},
			wantErr: config.ErrInvalidMailerFrom,
		},
		{
			name:    "unparseable from fails",
			env:     map[string]string{config.EnvMailerFrom: "not-an-address", config.EnvMailerPassword: overrideMailerSecret},
			wantErr: config.ErrInvalidMailerFrom,
		},
		{
			name:    "crlf in from fails",
			env:     map[string]string{config.EnvMailerFrom: expectedMailerFrom + "\r\nBcc: evil@example.test"},
			wantErr: config.ErrInvalidMailerFrom,
		},
		{
			name:    "password without username fails without echoing password",
			env:     map[string]string{config.EnvMailerPassword: overrideMailerSecret},
			wantErr: config.ErrInvalidMailerAuth,
		},
		{
			name: "control char in password fails without echoing password",
			env: map[string]string{
				config.EnvMailerUsername: overrideMailerUser,
				config.EnvMailerPassword: overrideMailerSecret + "\n",
			},
			wantErr: config.ErrInvalidMailerAuth,
		},
		{
			name: "invalid TLS mode fails without echoing password",
			env: map[string]string{
				config.EnvMailerUsername: overrideMailerUser,
				config.EnvMailerPassword: overrideMailerSecret,
				config.EnvMailerTLSMode:  "invalid",
			},
			wantErr: config.ErrInvalidMailerTLSMode,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.env)

			cfg, err := config.Load()

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				if strings.Contains(err.Error(), overrideMailerSecret) {
					t.Fatalf("error echoed secret password: %q", err.Error())
				}
				return
			}
			if cfg.Mailer != tt.want {
				t.Errorf("Mailer = %+v, want %+v", cfg.Mailer, tt.want)
			}
		})
	}
}

func TestMailerConfig_RedactsPasswordInStringAndLogs(t *testing.T) {
	cfg := config.MailerConfig{
		Host:     overrideMailerHost,
		Port:     587,
		From:     overrideMailerFrom,
		Username: overrideMailerUser,
		Password: overrideMailerSecret,
		TLSMode:  config.MailerTLSStartTLS,
	}

	if strings.Contains(cfg.String(), overrideMailerSecret) {
		t.Fatalf("String() leaked password: %s", cfg.String())
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.Info("loaded mailer config", "mailer", cfg)
	if strings.Contains(logBuf.String(), overrideMailerSecret) {
		t.Fatalf("LogValue() leaked password: %s", logBuf.String())
	}
}

func TestLoadMigrator_DatabaseURL(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    string
		wantErr error
	}{
		{
			name: "default uses the local migrator role",
			want: "postgres://iris_migrator:iris_migrator@localhost:15432/iris?sslmode=disable",
		},
		{
			name: "environment overrides it",
			env:  map[string]string{config.EnvMigratorDatabaseURL: overrideURL},
			want: overrideURL,
		},
		{
			name:    "empty URL fails",
			env:     map[string]string{config.EnvMigratorDatabaseURL: ""},
			wantErr: config.ErrEmptyDatabaseURL,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.env)

			cfg, err := config.LoadMigrator()

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && string(cfg.DatabaseURL) != tt.want {
				t.Errorf("DatabaseURL = %q, want %q", string(cfg.DatabaseURL), tt.want)
			}
		})
	}
}

// TestLoad_IgnoresMigratorURL guards the split: the API process must not pick
// up the migrator role even when its variable is set.
func TestLoad_IgnoresMigratorURL(t *testing.T) {
	setEnv(t, map[string]string{config.EnvMigratorDatabaseURL: overrideURL})

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.AppDatabaseURL) == overrideURL || string(cfg.WorkerDatabaseURL) == overrideURL ||
		string(cfg.PlatformDatabaseURL) == overrideURL {
		t.Fatalf("API config uses the migrator URL: %+v", cfg)
	}
}

// setEnv unsets the database URL, acquirer, mailer, JWT, session and trusted proxy variables, then sets env, for this test only.
func setEnv(t *testing.T, env map[string]string) {
	t.Helper()
	vars := []string{
		config.EnvAppDatabaseURL,
		config.EnvWorkerDatabaseURL,
		config.EnvPlatformDatabaseURL,
		config.EnvMigratorDatabaseURL,
		config.EnvAcquirerToken,
		config.EnvMailerHost,
		config.EnvMailerPort,
		config.EnvMailerFrom,
		config.EnvMailerUsername,
		config.EnvMailerPassword,
		config.EnvMailerTLSMode,
		config.EnvJWTSigningKeys,
		config.EnvJWTActiveKID,
		config.EnvRefreshTokenTTL,
		config.EnvRefreshGraceWindow,
		config.EnvTrustedProxies,
		config.EnvRateLimitLoginPerMin,
		config.EnvRateLimitSignUpPerMin,
	}
	for _, name := range vars {
		t.Setenv(name, "") // registers the restore of the original value
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range env {
		t.Setenv(name, value)
	}
}

// jwtKeysJSON generates one fake Ed25519 key set at test time.
func jwtKeysJSON(t *testing.T, kid string, notAfter *time.Time) (string, string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	entry := map[string]any{"kid": kid, "private_key_b64": base64.RawURLEncoding.EncodeToString(private)}
	if notAfter != nil {
		entry["not_after"] = notAfter.Format(time.RFC3339)
	}
	raw, err := json.Marshal([]any{entry})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw), base64.RawURLEncoding.EncodeToString(private)
}

func TestLoad_JWTKeys(t *testing.T) {
	valid, _ := jwtKeysJSON(t, testJWTKID, nil)
	past := time.Now().Add(-time.Hour)
	expired, _ := jwtKeysJSON(t, testJWTKID, &past)

	tests := []struct {
		name    string
		env     map[string]string
		wantErr error
		wantSet bool
	}{
		{name: "auth not enabled when both are unset"},
		{
			name:    "valid keys and active kid",
			env:     map[string]string{config.EnvJWTSigningKeys: valid, config.EnvJWTActiveKID: testJWTKID},
			wantSet: true,
		},
		{
			name:    "keys without active kid fail",
			env:     map[string]string{config.EnvJWTSigningKeys: valid},
			wantErr: tokens.ErrNoActiveKeyID,
		},
		{
			name:    "active kid without keys fail",
			env:     map[string]string{config.EnvJWTActiveKID: testJWTKID},
			wantErr: tokens.ErrNoSigningKeys,
		},
		{
			name:    "unknown active kid fails",
			env:     map[string]string{config.EnvJWTSigningKeys: valid, config.EnvJWTActiveKID: testJWTOtherKID},
			wantErr: tokens.ErrUnknownActiveKeyID,
		},
		{
			name:    "malformed keys fail",
			env:     map[string]string{config.EnvJWTSigningKeys: testJWTMalformedKeys, config.EnvJWTActiveKID: testJWTKID},
			wantErr: tokens.ErrMalformedSigningKeys,
		},
		{
			name:    "expired active key fails",
			env:     map[string]string{config.EnvJWTSigningKeys: expired, config.EnvJWTActiveKID: testJWTKID},
			wantErr: tokens.ErrActiveKeyExpired,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.env)

			cfg, err := config.Load()

			if tt.wantErr != nil {
				if !errors.Is(err, config.ErrInvalidJWTKeys) || !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want ErrInvalidJWTKeys wrapping %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if tt.wantSet && (string(cfg.JWTSigningKeys) != valid || cfg.JWTActiveKID != testJWTKID) {
				t.Fatalf("JWT settings were not loaded")
			}
		})
	}
}

func TestLoad_JWTKeysNeverAppearInFormattedConfigOrErrors(t *testing.T) {
	valid, secret := jwtKeysJSON(t, testJWTKID, nil)
	setEnv(t, map[string]string{config.EnvJWTSigningKeys: valid, config.EnvJWTActiveKID: testJWTKID})
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("cfg", "keys", cfg.JWTSigningKeys)
	for _, out := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), logs.String()} {
		if strings.Contains(out, secret) {
			t.Fatal("signing key leaked through formatting or logs")
		}
	}

	setEnv(t, map[string]string{config.EnvJWTSigningKeys: valid, config.EnvJWTActiveKID: testJWTOtherKID})
	_, err = config.Load()
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("error must exist and not echo the key: %v", err)
	}
}

// slog resolves LogValue only for a top-level attribute, so logging the whole
// Config, or marshaling it, reaches the nested SecretString through
// encoding/json or encoding.TextMarshaler instead.
func TestLoad_JWTKeysNeverAppearInJSONOrStructLogs(t *testing.T) {
	valid, secret := jwtKeysJSON(t, testJWTKID, nil)
	setEnv(t, map[string]string{config.EnvJWTSigningKeys: valid, config.EnvJWTActiveKID: testJWTKID})
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Control: the base64url key is found verbatim in an unredacted JSON
	// encoding (JSON escapes none of its characters), so the checks below can fail.
	if unredacted, _ := json.Marshal(string(cfg.JWTSigningKeys)); !strings.Contains(string(unredacted), secret) {
		t.Fatal("control: the raw key must be visible in an unredacted encoding")
	}

	byValue, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	byPointer, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("marshal config pointer: %v", err)
	}
	text, err := cfg.JWTSigningKeys.MarshalText()
	if err != nil {
		t.Fatalf("marshal text: %v", err)
	}
	var jsonLogs, textLogs bytes.Buffer
	slog.New(slog.NewJSONHandler(&jsonLogs, nil)).Info("startup", "cfg", cfg)
	slog.New(slog.NewTextHandler(&textLogs, nil)).Info("startup", "cfg", cfg)

	for name, out := range map[string]string{
		"json.Marshal(cfg)":  string(byValue),
		"json.Marshal(&cfg)": string(byPointer),
		"MarshalText":        string(text),
		"slog JSON handler":  jsonLogs.String(),
		"slog text handler":  textLogs.String(),
	} {
		if strings.Contains(out, secret) || strings.Contains(out, valid) {
			t.Errorf("%s leaked the signing key", name)
		}
		if !strings.Contains(out, redactedMarker) {
			t.Errorf("%s does not carry the redacted marker: %s", name, out)
		}
	}
}

func TestConfig_RedactsAllSecrets(t *testing.T) {
	validJWT, jwtSecret := jwtKeysJSON(t, testJWTKID, nil)
	setEnv(t, map[string]string{
		config.EnvAppDatabaseURL:      testAppDBURL,
		config.EnvWorkerDatabaseURL:   testWorkerDBURL,
		config.EnvPlatformDatabaseURL: testPlatformDBURL,
		config.EnvAcquirerToken:       testAcquirerToken,
		config.EnvMailerUsername:      overrideMailerUser,
		config.EnvMailerPassword:      overrideMailerSecret,
		config.EnvJWTSigningKeys:      validJWT,
		config.EnvJWTActiveKID:        testJWTKID,
	})

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// Control: explicit string(...) conversions preserve the raw values.
	if string(cfg.AppDatabaseURL) != testAppDBURL {
		t.Fatalf("AppDatabaseURL did not load expected value")
	}
	if string(cfg.WorkerDatabaseURL) != testWorkerDBURL {
		t.Fatalf("WorkerDatabaseURL did not load expected value")
	}
	if string(cfg.PlatformDatabaseURL) != testPlatformDBURL {
		t.Fatalf("PlatformDatabaseURL did not load expected value")
	}
	if string(cfg.AcquirerToken) != testAcquirerToken {
		t.Fatalf("AcquirerToken did not load expected value")
	}
	if string(cfg.Mailer.Password) != overrideMailerSecret {
		t.Fatalf("Mailer.Password did not load expected value")
	}
	if string(cfg.JWTSigningKeys) != validJWT {
		t.Fatalf("JWTSigningKeys did not load expected value")
	}

	secrets := []struct {
		name  string
		value string
	}{
		{"AppDatabaseURL", testAppDBURL},
		{"AppDatabaseURL password", testAppDBPassword},
		{"WorkerDatabaseURL", testWorkerDBURL},
		{"WorkerDatabaseURL password", testWorkerDBPassword},
		{"PlatformDatabaseURL", testPlatformDBURL},
		{"PlatformDatabaseURL password", testPlatformDBPassword},
		{"AcquirerToken", testAcquirerToken},
		{"Mailer.Password", overrideMailerSecret},
		{"JWTSigningKeys", validJWT},
		{"JWTSigningKeys private key", jwtSecret},
	}

	byValue, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal(cfg): %v", err)
	}
	byPointer, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("json.Marshal(&cfg): %v", err)
	}
	mailerByValue, err := json.Marshal(cfg.Mailer)
	if err != nil {
		t.Fatalf("json.Marshal(cfg.Mailer): %v", err)
	}
	mailerByPointer, err := json.Marshal(&cfg.Mailer)
	if err != nil {
		t.Fatalf("json.Marshal(&cfg.Mailer): %v", err)
	}

	// Verify each secret JSON field is explicitly replaced with [REDACTED].
	type configJSONShape struct {
		AppDatabaseURL      string
		WorkerDatabaseURL   string
		PlatformDatabaseURL string
		AcquirerToken       string
		JWTSigningKeys      string
		Mailer              struct {
			Password string
		}
	}
	for label, raw := range map[string][]byte{
		"json.Marshal(cfg)":  byValue,
		"json.Marshal(&cfg)": byPointer,
	} {
		var decoded configJSONShape
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal %s: %v", label, err)
		}
		for field, got := range map[string]string{
			"AppDatabaseURL":      decoded.AppDatabaseURL,
			"WorkerDatabaseURL":   decoded.WorkerDatabaseURL,
			"PlatformDatabaseURL": decoded.PlatformDatabaseURL,
			"AcquirerToken":       decoded.AcquirerToken,
			"JWTSigningKeys":      decoded.JWTSigningKeys,
			"Mailer.Password":     decoded.Mailer.Password,
		} {
			if got != redactedMarker {
				t.Errorf("%s field %s = %q, want %q", label, field, got, redactedMarker)
			}
		}
	}

	for name, field := range map[string]config.SecretString{
		"AppDatabaseURL":      cfg.AppDatabaseURL,
		"WorkerDatabaseURL":   cfg.WorkerDatabaseURL,
		"PlatformDatabaseURL": cfg.PlatformDatabaseURL,
		"AcquirerToken":       cfg.AcquirerToken,
		"Mailer.Password":     cfg.Mailer.Password,
		"JWTSigningKeys":      cfg.JWTSigningKeys,
	} {
		text, err := field.MarshalText()
		if err != nil {
			t.Fatalf("%s.MarshalText(): %v", name, err)
		}
		if string(text) != redactedMarker {
			t.Errorf("%s.MarshalText() = %q, want %q", name, string(text), redactedMarker)
		}
		if got := field.String(); got != redactedMarker {
			t.Errorf("%s.String() = %q, want %q", name, got, redactedMarker)
		}
		if got := fmt.Sprintf("%#v", field); got != redactedMarker {
			t.Errorf("fmt %%#v %s = %q, want %q", name, got, redactedMarker)
		}
	}

	var jsonCfgVal, jsonCfgPtr, jsonFields, textCfgVal, textCfgPtr, textFields bytes.Buffer
	slog.New(slog.NewJSONHandler(&jsonCfgVal, nil)).Info("startup", "cfg", cfg)
	slog.New(slog.NewJSONHandler(&jsonCfgPtr, nil)).Info("startup", "cfg", &cfg)
	slog.New(slog.NewJSONHandler(&jsonFields, nil)).Info("startup",
		"app_db", cfg.AppDatabaseURL,
		"worker_db", cfg.WorkerDatabaseURL,
		"platform_db", cfg.PlatformDatabaseURL,
		"acquirer_token", cfg.AcquirerToken,
		"mailer_password", cfg.Mailer.Password,
		"jwt_keys", cfg.JWTSigningKeys,
		"mailer", cfg.Mailer,
	)
	slog.New(slog.NewTextHandler(&textCfgVal, nil)).Info("startup", "cfg", cfg)
	slog.New(slog.NewTextHandler(&textCfgPtr, nil)).Info("startup", "cfg", &cfg)
	slog.New(slog.NewTextHandler(&textFields, nil)).Info("startup",
		"app_db", cfg.AppDatabaseURL,
		"worker_db", cfg.WorkerDatabaseURL,
		"platform_db", cfg.PlatformDatabaseURL,
		"acquirer_token", cfg.AcquirerToken,
		"mailer_password", cfg.Mailer.Password,
		"jwt_keys", cfg.JWTSigningKeys,
		"mailer", cfg.Mailer,
	)

	outputs := map[string]string{
		"json.Marshal(cfg)":         string(byValue),
		"json.Marshal(&cfg)":        string(byPointer),
		"json.Marshal(cfg.Mailer)":  string(mailerByValue),
		"json.Marshal(&cfg.Mailer)": string(mailerByPointer),
		"fmt %v cfg":                fmt.Sprintf("%v", cfg),
		"fmt %+v cfg":               fmt.Sprintf("%+v", cfg),
		"fmt %#v cfg":               fmt.Sprintf("%#v", cfg),
		"fmt %v &cfg":               fmt.Sprintf("%v", &cfg),
		"fmt %+v &cfg":              fmt.Sprintf("%+v", &cfg),
		"fmt %#v &cfg":              fmt.Sprintf("%#v", &cfg),
		"fmt %v cfg.Mailer":         fmt.Sprintf("%v", cfg.Mailer),
		"fmt %+v cfg.Mailer":        fmt.Sprintf("%+v", cfg.Mailer),
		"fmt %#v cfg.Mailer":        fmt.Sprintf("%#v", cfg.Mailer),
		"slog JSON cfg":             jsonCfgVal.String(),
		"slog JSON &cfg":            jsonCfgPtr.String(),
		"slog JSON fields":          jsonFields.String(),
		"slog text cfg":             textCfgVal.String(),
		"slog text &cfg":            textCfgPtr.String(),
		"slog text fields":          textFields.String(),
	}

	for channel, out := range outputs {
		for _, secret := range secrets {
			if strings.Contains(out, secret.value) {
				t.Errorf("%s leaked %s", channel, secret.name)
			}
		}
		if !strings.Contains(out, redactedMarker) {
			t.Errorf("%s does not carry the redacted marker: %s", channel, out)
		}
	}
}

func TestMigratorConfig_RedactsDatabaseURL(t *testing.T) {
	setEnv(t, map[string]string{config.EnvMigratorDatabaseURL: testMigratorDBURL})

	cfg, err := config.LoadMigrator()
	if err != nil {
		t.Fatalf("LoadMigrator: %v", err)
	}
	if string(cfg.DatabaseURL) != testMigratorDBURL {
		t.Fatalf("DatabaseURL did not load expected value")
	}

	byValue, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal(cfg): %v", err)
	}
	byPointer, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatalf("json.Marshal(&cfg): %v", err)
	}
	for label, raw := range map[string][]byte{
		"json.Marshal(cfg)":  byValue,
		"json.Marshal(&cfg)": byPointer,
	} {
		var decoded struct {
			DatabaseURL string
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal %s: %v", label, err)
		}
		if decoded.DatabaseURL != redactedMarker {
			t.Errorf("%s DatabaseURL = %q, want %q", label, decoded.DatabaseURL, redactedMarker)
		}
	}

	text, err := cfg.DatabaseURL.MarshalText()
	if err != nil {
		t.Fatalf("DatabaseURL.MarshalText(): %v", err)
	}
	if string(text) != redactedMarker {
		t.Errorf("DatabaseURL.MarshalText() = %q, want %q", string(text), redactedMarker)
	}

	var jsonVal, jsonPtr, jsonField, textVal, textPtr, textField bytes.Buffer
	slog.New(slog.NewJSONHandler(&jsonVal, nil)).Info("migrate", "cfg", cfg)
	slog.New(slog.NewJSONHandler(&jsonPtr, nil)).Info("migrate", "cfg", &cfg)
	slog.New(slog.NewJSONHandler(&jsonField, nil)).Info("migrate", "database_url", cfg.DatabaseURL)
	slog.New(slog.NewTextHandler(&textVal, nil)).Info("migrate", "cfg", cfg)
	slog.New(slog.NewTextHandler(&textPtr, nil)).Info("migrate", "cfg", &cfg)
	slog.New(slog.NewTextHandler(&textField, nil)).Info("migrate", "database_url", cfg.DatabaseURL)

	outputs := map[string]string{
		"json.Marshal(cfg)":      string(byValue),
		"json.Marshal(&cfg)":     string(byPointer),
		"fmt %v cfg":             fmt.Sprintf("%v", cfg),
		"fmt %+v cfg":            fmt.Sprintf("%+v", cfg),
		"fmt %#v cfg":            fmt.Sprintf("%#v", cfg),
		"fmt %v &cfg":            fmt.Sprintf("%v", &cfg),
		"fmt %+v &cfg":           fmt.Sprintf("%+v", &cfg),
		"fmt %#v &cfg":           fmt.Sprintf("%#v", &cfg),
		"slog JSON cfg":          jsonVal.String(),
		"slog JSON &cfg":         jsonPtr.String(),
		"slog JSON database_url": jsonField.String(),
		"slog text cfg":          textVal.String(),
		"slog text &cfg":         textPtr.String(),
		"slog text database_url": textField.String(),
	}

	for channel, out := range outputs {
		if strings.Contains(out, testMigratorDBURL) || strings.Contains(out, testMigratorDBPassword) {
			t.Errorf("%s leaked MigratorConfig.DatabaseURL", channel)
		}
		if !strings.Contains(out, redactedMarker) {
			t.Errorf("%s does not carry the redacted marker: %s", channel, out)
		}
	}
}

func TestLoad_ValidationErrorsNeverEchoSecrets(t *testing.T) {
	validJWT, jwtSecret := jwtKeysJSON(t, testJWTKID, nil)
	baseEnv := func(overrides map[string]string) map[string]string {
		env := map[string]string{
			config.EnvAppDatabaseURL:      testAppDBURL,
			config.EnvWorkerDatabaseURL:   testWorkerDBURL,
			config.EnvPlatformDatabaseURL: testPlatformDBURL,
			config.EnvAcquirerToken:       testAcquirerToken,
			config.EnvMailerUsername:      overrideMailerUser,
			config.EnvMailerPassword:      overrideMailerSecret,
			config.EnvJWTSigningKeys:      validJWT,
			config.EnvJWTActiveKID:        testJWTKID,
		}
		for k, v := range overrides {
			env[k] = v
		}
		return env
	}

	secrets := []string{
		testAppDBURL,
		testAppDBPassword,
		testWorkerDBURL,
		testWorkerDBPassword,
		testPlatformDBURL,
		testPlatformDBPassword,
		testAcquirerToken,
		overrideMailerSecret,
		validJWT,
		jwtSecret,
	}

	tests := []struct {
		name      string
		overrides map[string]string
		wantErr   error
	}{
		{
			name:      "empty app database URL",
			overrides: map[string]string{config.EnvAppDatabaseURL: ""},
			wantErr:   config.ErrEmptyDatabaseURL,
		},
		{
			name:      "empty worker database URL",
			overrides: map[string]string{config.EnvWorkerDatabaseURL: ""},
			wantErr:   config.ErrEmptyDatabaseURL,
		},
		{
			name:      "empty platform database URL",
			overrides: map[string]string{config.EnvPlatformDatabaseURL: ""},
			wantErr:   config.ErrEmptyDatabaseURL,
		},
		{
			name:      "mailer password without username",
			overrides: map[string]string{config.EnvMailerUsername: ""},
			wantErr:   config.ErrInvalidMailerAuth,
		},
		{
			name:      "unknown JWT active kid",
			overrides: map[string]string{config.EnvJWTActiveKID: testJWTOtherKID},
			wantErr:   config.ErrInvalidJWTKeys,
		},
		{
			name:      "invalid refresh token TTL",
			overrides: map[string]string{config.EnvRefreshTokenTTL: "0s"},
			wantErr:   config.ErrInvalidRefreshTokenTTL,
		},
		{
			name:      "invalid refresh grace window",
			overrides: map[string]string{config.EnvRefreshGraceWindow: "-1s"},
			wantErr:   config.ErrInvalidRefreshGraceWindow,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, baseEnv(tt.overrides))

			_, err := config.Load()
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			for _, secret := range secrets {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("validation error echoed secret: %q", err.Error())
				}
			}
		})
	}
}

func TestLoad_SessionDurations(t *testing.T) {
	tests := []struct {
		name      string
		env       map[string]string
		wantTTL   time.Duration
		wantGrace time.Duration
		wantErr   error
	}{
		{
			name:      "defaults use 168h TTL and 10s grace window",
			wantTTL:   7 * 24 * time.Hour,
			wantGrace: 10 * time.Second,
		},
		{
			name: "environment overrides both durations",
			env: map[string]string{
				config.EnvRefreshTokenTTL:    "24h",
				config.EnvRefreshGraceWindow: "5s",
			},
			wantTTL:   24 * time.Hour,
			wantGrace: 5 * time.Second,
		},
		{
			name: "surrounding whitespace is trimmed",
			env: map[string]string{
				config.EnvRefreshTokenTTL:    " 48h ",
				config.EnvRefreshGraceWindow: " 15s ",
			},
			wantTTL:   48 * time.Hour,
			wantGrace: 15 * time.Second,
		},
		{
			name:    "empty refresh token TTL fails",
			env:     map[string]string{config.EnvRefreshTokenTTL: ""},
			wantErr: config.ErrInvalidRefreshTokenTTL,
		},
		{
			name:    "zero refresh token TTL fails",
			env:     map[string]string{config.EnvRefreshTokenTTL: "0s"},
			wantErr: config.ErrInvalidRefreshTokenTTL,
		},
		{
			name:    "negative refresh token TTL fails",
			env:     map[string]string{config.EnvRefreshTokenTTL: "-1h"},
			wantErr: config.ErrInvalidRefreshTokenTTL,
		},
		{
			name:    "malformed refresh token TTL fails",
			env:     map[string]string{config.EnvRefreshTokenTTL: "7d"},
			wantErr: config.ErrInvalidRefreshTokenTTL,
		},
		{
			name:    "empty refresh grace window fails",
			env:     map[string]string{config.EnvRefreshGraceWindow: ""},
			wantErr: config.ErrInvalidRefreshGraceWindow,
		},
		{
			name:    "zero refresh grace window fails",
			env:     map[string]string{config.EnvRefreshGraceWindow: "0s"},
			wantErr: config.ErrInvalidRefreshGraceWindow,
		},
		{
			name:    "negative refresh grace window fails",
			env:     map[string]string{config.EnvRefreshGraceWindow: "-5s"},
			wantErr: config.ErrInvalidRefreshGraceWindow,
		},
		{
			name:    "malformed refresh grace window fails",
			env:     map[string]string{config.EnvRefreshGraceWindow: "soon"},
			wantErr: config.ErrInvalidRefreshGraceWindow,
		},
		{
			name: "grace window equal to the TTL fails",
			env: map[string]string{
				config.EnvRefreshTokenTTL:    sessionDurationTenSeconds,
				config.EnvRefreshGraceWindow: sessionDurationTenSeconds,
			},
			wantErr: config.ErrRefreshGraceWindowTooLong,
		},
		{
			name: "grace window longer than the TTL fails",
			env: map[string]string{
				config.EnvRefreshTokenTTL:    sessionDurationTenSeconds,
				config.EnvRefreshGraceWindow: sessionGraceOneHour,
			},
			wantErr: config.ErrRefreshGraceWindowTooLong,
		},
		{
			name: "grace window shorter than a short TTL succeeds",
			env: map[string]string{
				config.EnvRefreshTokenTTL:    sessionDurationTenSeconds,
				config.EnvRefreshGraceWindow: sessionGraceNineSeconds,
			},
			wantTTL:   10 * time.Second,
			wantGrace: 9 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.env)

			cfg, err := config.Load()

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				for _, value := range tt.env {
					if value != "" && strings.Contains(err.Error(), value) {
						t.Errorf("validation error echoed environment value %q in %q", value, err.Error())
					}
				}
				return
			}
			if cfg.RefreshTokenTTL != tt.wantTTL {
				t.Errorf("RefreshTokenTTL = %v, want %v", cfg.RefreshTokenTTL, tt.wantTTL)
			}
			if cfg.RefreshGraceWindow != tt.wantGrace {
				t.Errorf("RefreshGraceWindow = %v, want %v", cfg.RefreshGraceWindow, tt.wantGrace)
			}
		})
	}
}
