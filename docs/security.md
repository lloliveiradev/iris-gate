# Security baseline

This is the security baseline of Iris Gate: the controls a payment gateway needs, how Iris Gate implements each one, and its status. A pull request that weakens an implemented control is rejected in review.

Iris Gate never runs in production and accepts only test card numbers. The controls are still built as a real gateway would need them, because demonstrating them is the point of the project.

**Status values:** `implemented` (in the code today), `phase NN` (specified in [`specs/`](specs/README.md), not built yet), `later` (in [`roadmap.md`](roadmap.md) without a spec). Do not describe a control as present before its status says so. Status as of 2026-12-29 (phase 08 close-out PR).

## 1. Principles

1. **Defense in depth.** No layer trusts another blindly: handlers check permissions, repositories scope by merchant, and the database enforces row-level security.
2. **Least privilege.** Every service, database role, API key and key-manager policy has only the access it needs.
3. **Fail closed.** When the system cannot decide safely, it holds (`REVIEW`) or rejects, never approves.
4. **Auditable by design.** Every sensitive action records who did it (`actor_type`, `actor_id`), when, and the request id.
5. **No secrets in code.** Real values live in `.env` (gitignored) locally and in a secrets manager in a cloud deployment.

## 2. Status overview

| Area             | Control                                                            | Status                                                                                                                                        |
| ---------------- | ------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------- |
| Card data        | PAN never reaches apps/api or apps/web                             | phase 14 (today the dashboard sends an opaque `card_token` typed by hand)                                                                     |
| Card data        | Own vault with envelope encryption under a key manager             | phase 14                                                                                                                                      |
| API keys         | Argon2id hashing, secret shown once, prefix lookup                 | implemented                                                                                                                                   |
| API keys         | Key kinds (secret, restricted, publishable), roll with overlap     | implemented                                                                                                                                   |
| API keys         | Key management over HTTP needs `api_keys.manage`, step-up to issue | implemented (`/v1/api-keys`; create and roll need step-up; HTTP bootstrap routes removed)                                                     |
| Users            | Accounts, Argon2id passwords, JWT with rotating refresh tokens     | implemented (EdDSA JWT + JWKS, Postgres opaque refresh tokens + grace cache per ADR-0005, step-up via `POST /v1/auth/reauthenticate`)         |
| Users            | Dashboard stops using the merchant API key                         | phase 9 (defect D9 today)                                                                                                                     |
| Users            | MFA                                                                | later                                                                                                                                         |
| Authorization    | Role-based permissions, route registry test                        | implemented (`libs/identity/domain/rbac.go`, `RequireAccess(spec)`, `RouteRegistry()` and `route_registry_test.go`)                           |
| Tenant isolation | Merchant check on every by-id route                                | implemented                                                                                                                                   |
| Tenant isolation | Postgres row-level security on payments tables                     | implemented (migrations `0005` and `0012`, `pgtenant.WithMerchant`)                                                                           |
| Tenant isolation | Cross-tenant test suite                                            | implemented (`apps/api/internal/httpapi/cross_tenant_test.go` and `route_registry_test.go`)                                                   |
| Database         | Separate migrator, app and worker roles per database               | implemented (Postgres init scripts in `infra/docker`)                                                                                         |
| Database         | TLS to Postgres                                                    | later (phase 21)                                                                                                                              |
| Idempotency      | `Idempotency-Key` on intent creation with body hash                | implemented (keyed by `(merchant_id, scope, key)`)                                                                                            |
| Messaging        | Outbox on produce, inbox on consume                                | implemented (outbox); phase 13 (consumer inbox)                                                                                               |
| Messaging        | Retry topics and DLQ for every consumer                            | phase 13 (`fraud.assessment.failed.dlq` retired in phase 10)                                                                                  |
| Messaging        | Kafka TLS, SASL and per-topic ACLs                                 | later                                                                                                                                         |
| Service auth     | Service token on the risk endpoint                                 | implemented (anti-fraud internal listener and Go `riskclient`; confirm wiring in phase 11)                                                    |
| Fraud            | Deterministic test hooks gated off by default (`FRAUD_TEST_HOOKS`) | implemented (code default `false`; enabled in local `.env.example` and Compose)                                                               |
| Service auth     | mTLS between apps/api and the vault                                | phase 14                                                                                                                                      |
| Audit            | Append-only, hash-chained audit log                                | implemented (migration `0009`, advisory-lock hash chain, `UPDATE`/`DELETE` revoked from `iris_app` and `iris_worker`, `GET /v1/audit-events`) |
| Webhooks         | HMAC signatures, SSRF protection                                   | phase 16                                                                                                                                      |
| Logging          | Denylist enforced by a log-scan test                               | phase 14 (today the rule exists only in `AGENTS.md`)                                                                                          |
| Rate limiting    | Login, sign-up and tokenization endpoints                          | implemented (limiter and middleware in PR #113, credential routes wired in PR #114); phase 14 (vault tokenization)                            |
| Rate limiting    | Per API key on the whole API                                       | later (phase 20)                                                                                                                              |
| HTTP             | Security headers and strict CSP                                    | later (phase 20); hosted checkout CSP in phase 15                                                                                             |
| Supply chain     | gitleaks in pre-commit and CI                                      | implemented                                                                                                                                   |
| Supply chain     | govulncheck and `yarn npm audit` blocking in CI                    | phase 17                                                                                                                                      |

## 3. Card data

**Rule:** apps/api and apps/web never receive, process or log a card number (PAN) or CVV.

- The hosted checkout page posts the card from the **browser directly to the vault** with the merchant's publishable key, and sends only the returned `card_token` to the server.
- The vault accepts only documented test card numbers. Anything else is rejected before any encryption or storage, without echoing the number.
- **Envelope encryption:** each PAN is encrypted with AES-256-GCM under its own data key; the data key is wrapped by a master key that never leaves the key manager (OpenBao Transit locally, AWS KMS later). Additional authenticated data binds each ciphertext to its token and merchant.
- **Fingerprints** are keyed HMACs computed by the key manager: one per merchant (returned to the merchant), one platform-wide (sent only to anti-fraud).
- **CVV** is validated and discarded. It is never stored, not even encrypted.
- **Detokenization** happens only in the acquirer adapter, over mTLS, once per single-use token, and each call is audited.
- **Key rotation** rewraps data keys without decrypting any PAN.
- In Go, the PAN is a `[]byte` zeroed after use; it never becomes a `string`, a log field, an error message, a metric label or a span attribute.
- Contracts: no OpenAPI or event schema outside the vault's tokenization request may contain `pan`, `card_number` or `cvv`.

Details: [`design/to-be.md`](design/to-be.md) section 10 and [phase 14](specs/phase-14-card-vault.md).

## 4. API keys

- **Format (implemented):** `irk_<prefix>.<secret>`; prefix 16 hex characters (8 bytes), secret 32 base64url characters (24 bytes), from `crypto/rand`.
- **Storage (implemented):** Argon2id PHC string (`m=64 MiB, t=1, p=4`); only the hash is stored; the secret is returned once. Lookup by prefix, then constant-time verification.
- **Responses (implemented):** missing or invalid key 401, revoked key 403.
- **Kinds (implemented):** `irk_` secret, `irr_` restricted (subset of permissions), `ipk_` publishable (public, browser side, tokenization and checkout only).
- **Lifecycle (implemented):** named keys, `last_used_at`, roll with an overlap window (default 24 h, max 7 days), revoke; creating and rolling require re-authentication; every change goes to the audit log.

## 5. Users, sessions and authorization

Phase 8 API controls are implemented; the Next.js BFF cookie session is phase 9. Details in [`design/to-be.md`](design/to-be.md) section 4.

- **Passwords (implemented):** Argon2id (`m=64 MiB, t=1, p=4`), 12 to 128 characters. Login returns one generic 401 `invalid_credentials` for unknown email, wrong password and ineligible accounts, in about the same time, and is rate limited per IP and per HMAC-SHA256 email subject.
- **Tokens (implemented):** access JWT signed with Ed25519 (`EdDSA`, ADR-0006), 15 minutes, audience `iris-dashboard` or `iris-platform`, public keys at `GET /.well-known/jwks.json` (never exposing `d`). Refresh tokens are opaque, SHA-256 hashed, stored in Postgres (`refresh_tokens`), and rotated on every use with a process-local grace cache (`REFRESH_TOKEN_TTL` default `168h`, `REFRESH_GRACE_WINDOW` default `10s`, ADR-0005); reuse outside the grace window revokes the family.
- **Backend for frontend (phase 9):** Next.js keeps the tokens in the encrypted `httpOnly` iron-session cookie (`SameSite=Lax`, `Secure` outside local development). Browser JavaScript never sees a token or an API key.
- **Step-up (implemented):** creating or rolling API keys and changing member roles require a password re-check within 5 minutes (`auth_time`). `POST /v1/auth/reauthenticate` re-checks the current user's password and issues a fresh access token with `auth_time = now`; API keys never satisfy step-up.
- **One-time links (implemented):** email verification, invitation (72 h), password reset and password setup are single-use, SHA-256 hashed and short-lived.
- **Permissions (implemented):** roles map to permissions in code (`libs/identity/domain/rbac.go`), resolved per request rather than stored in JWT claims; `RequireAccess(spec)` enforces them; `apps/api/internal/httpapi/route_registry_test.go` fails if any mounted route is missing from `RouteRegistry()`. The UI only hides controls (phase 9); the API enforces.
- **Platform staff (implemented):** their tokens work on `/v1/platform/*` and never on a merchant route; merchant tokens never work on `/v1/platform/*` (403 `wrong_audience` both ways).
- **Rate limiting (implemented; credential routes wired in PR #114):** an in-memory token-bucket `RateLimiter` (`libs/identity/infra/ratelimit`, PR #113 / `08.13a`) guards credential routes: `login`, `signup`, `resend-verification`, and `password-reset` request (per IP, then per email HMAC-SHA256 under a random per-process salt), `password-reset` confirm (per IP only), `accept-invitation` (per IP, then per invitation token hash), and `reauthenticate` and `password-change` (shared limit, per IP, then per authenticated user). `refresh` is not rate limited. Client IPs come from `r.RemoteAddr` unless `TRUSTED_PROXIES` is configured (IPv6 grouped by `/64`); rejections answer `429 rate_limited` with `Retry-After`.

## 6. Tenant isolation

Phases 6 and 7. Details in [`design/to-be.md`](design/to-be.md) section 9.

- **Principal-only merchant id (implemented):** the merchant id comes only from the authenticated principal.
- **Merchant-scoped repositories (implemented):** repository methods take the merchant id as a parameter.
- **404 policy (implemented):** a resource of another merchant answers 404.
- **Row-level security (implemented for payments):** Postgres RLS (`ENABLE` and `FORCE ROW LEVEL SECURITY`) on the merchant-scoped payments tables (`payment_intents`, `idempotency_records`, `payment_settings`, `payment_attempts`, `refunds`, `reviews`, `payment_intent_events`), with the merchant set per transaction through `set_config('app.merchant_id', ..., true)` (`pgtenant.WithMerchant`). Every policy uses `merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid` in both `USING` and `WITH CHECK`: a pooled connection keeps an empty string after a transaction-local `set_config`, and `''::uuid` would raise instead of matching no row. Identity tables are not under RLS ([`design/to-be.md`](design/to-be.md) section 8.1); explicit merchant scoping and the cross-tenant suite cover them. The RLS integration tests run as `iris_app` in the CI `api-int` job.
- **Cross-tenant test suite (implemented):** covers every merchant-scoped route (`apps/api/internal/httpapi/cross_tenant_test.go`), and the route registry meta-test (`apps/api/internal/httpapi/route_registry_test.go`) fails when a mounted route is neither classified nor covered.

## 7. Service-to-service authentication

| Path                                | Control                                                                                           | Status                                                                                                               |
| ----------------------------------- | ------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------- |
| apps/api → anti-fraud risk endpoint | internal listener, service token, 300 ms timeout, fail closed                                     | implemented (anti-fraud internal listener, `ServiceTokenGuard`, and Go `riskclient`; wired into confirm in phase 11) |
| acquirer adapter → vault detokenize | internal listener, mTLS with a local dev CA, client identity checked                              | phase 14                                                                                                             |
| vault → OpenBao                     | AppRole (or token) with a policy limited to its Transit keys and operations; never the root token | phase 14                                                                                                             |
| services → Kafka                    | TLS, SASL/SCRAM and per-topic ACLs                                                                | later                                                                                                                |

## 8. Idempotency

| Layer           | Mechanism                                                                                                                    | Status                                                                                |
| --------------- | ---------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------- |
| HTTP            | `Idempotency-Key` on routes that create resources; records keyed by `(merchant_id, scope, key)`, body hash checked on replay | implemented for intent creation (per-merchant scope); more routes in phases 11 and 15 |
| Acquirer        | attempt id as the acquirer idempotency key                                                                                   | phase 11 (intent id implemented in phase 6; attempt id in phase 11)                   |
| Kafka consumers | inbox keyed by event id before any side effect                                                                               | phase 13 (`InboxMessage` schema present; outcome consumer in phase 13)                |
| Webhooks        | every delivery carries the event id; receivers must dedupe                                                                   | phase 16                                                                              |

## 9. Input validation

- Request and response types are generated from OpenAPI; handlers decode into them and reject invalid input before any use case runs.
- Kafka messages are validated against their schema; invalid messages go to the DLQ with a reason.
- SQL is parameterized only (pgx placeholders, Prisma); no string concatenation.
- URLs supplied by merchants (checkout redirects, webhook endpoints) are validated: absolute `https` (local exceptions behind a dev flag), allowed redirect domains, and no private or link-local addresses for webhooks, re-checked at send time.

## 10. Logging and personal data

| Class              | Fields                                                                                                                     |
| ------------------ | -------------------------------------------------------------------------------------------------------------------------- |
| Safe               | `request_id`, `trace_id`, `merchant_id`, `payment_intent_id`, status, latency, error code, HTTP status                     |
| Never              | PAN, CVV, `card_token`, API key secrets, passwords, JWTs, refresh tokens, webhook secrets, raw email, raw document, raw IP |
| Hashed when needed | email and IP (SHA-256 with a salt)                                                                                         |

- Go uses `slog`; Nest uses its logger. A redacting handler and a log-scan test that runs the payment flows with every test card and fails on any card number in the logs arrive in phase 14.
- Request logs and webhook delivery logs store metadata only, never bodies (phase 16).

## 11. Secrets

| Environment   | Where                                                                               |
| ------------- | ----------------------------------------------------------------------------------- |
| Local         | `.env` files, gitignored; `.env.example` documents each variable with a placeholder |
| CI            | GitHub Actions secrets                                                              |
| Cloud (later) | AWS Secrets Manager and IAM database authentication; KMS for key material           |

The vault's master key and the webhook-secret wrapping key live only in the key manager. JWT signing keys come from env locally and support rotation by `kid`. gitleaks runs in pre-commit and CI.

## 12. HTTP hardening

Later (phase 20), except where noted.

| Header                      | Value                                                                                                           |
| --------------------------- | --------------------------------------------------------------------------------------------------------------- |
| `Strict-Transport-Security` | `max-age=63072000; includeSubDomains` (when served over TLS)                                                    |
| `X-Content-Type-Options`    | `nosniff`                                                                                                       |
| `X-Frame-Options`           | `DENY`                                                                                                          |
| `Referrer-Policy`           | `strict-origin-when-cross-origin`                                                                               |
| `Permissions-Policy`        | `geolocation=(), microphone=(), camera=()`                                                                      |
| `Content-Security-Policy`   | strict, no `unsafe-inline`; the hosted checkout gets its own policy with the vault in `connect-src` in phase 15 |

CORS uses an explicit allowlist; `*` is never allowed. The vault's tokenization endpoint allows only the web origin.

## 13. Database

- One database per service: `iris`, `antifraud`, `vault`. App roles cannot connect to another service's database (implemented by `REVOKE CONNECT ... FROM PUBLIC` and per-role `GRANT CONNECT`; vault in phase 14).
- Migrator roles own the schema and are the only ones that run DDL, through `make migrate`; app roles have DML only (default privileges on the migrator's tables) and no `BYPASSRLS`, `TRUNCATE` or `TEMPORARY`; worker and platform roles are separate, with `BYPASSRLS` for the row-level security of phase 7 (implemented).
- No service role can write the migration bookkeeping tables (`schema_migrations`, `_prisma_migrations`), so none can mark a migration as applied (implemented).
- Append-only tables (`audit_events`, `payment_intent_events`) grant `INSERT` and `SELECT` only (implemented in migrations `0009` and `0012`; `UPDATE` and `DELETE` revoked from `iris_app` and `iris_worker`).
- TLS, backups, point-in-time recovery and encryption at rest belong to the cloud deployment (later).

## 14. Supply chain

- Lockfiles committed; CI installs with `--immutable`.
- New dependencies and Docker images pinned to exact versions.
- gitleaks (implemented); govulncheck and `yarn npm audit` blocking on high severity (phase 17).
- Distroless runtime image for apps/api (implemented).

### Advisory baseline (2026-11-12)

`yarn npm audit` at the repo root only inspects the root workspace's direct dependencies and reports no suggestions. `yarn npm audit --all --recursive` reports the three advisories below. Re-checked on 2026-11-12. Each patched release sits outside the range declared by the current Jest 30.5.2 and ESLint 10.14.0 (the latest releases of those majors), so no compatible fix was applied. Both tools are devDependencies. This baseline is the input for the blocking audit in phase 17. It does not change the status of the controls above.

| Package     | Advisory                                                                                                     | Severity | Installed      | Why it stays                                                                                                                                                                                                                               |
| ----------- | ------------------------------------------------------------------------------------------------------------ | -------- | -------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `deepmerge` | [GHSA-gcqx-w48m-w2h4](https://github.com/advisories/GHSA-gcqx-w48m-w2h4) (`mergeObject` prototype poisoning) | low      | 4.3.1          | `jest-config@30.5.2` requires `^4.3.1`. 4.3.1 is the latest 4.x release and is still inside `>=4.2.0 <=4.3.1`.                                                                                                                             |
| `glob`      | [GHSA-3g3m-2fjr-6pw4](https://github.com/advisories/GHSA-3g3m-2fjr-6pw4) (AbortSignal cancellation bypass)   | moderate | 10.5.0, 13.0.7 | The patched line starts at 14.0.2. Jest 30.5.2 requires `^13.0.6` (latest in range: 13.0.7, via `jest-config` and `@jest/reporters`). `test-exclude@7.0.2` requires `^10.4.1` (latest in range: 10.5.0).                                   |
| `minimatch` | [GHSA-g3hv-75wg-m249](https://github.com/advisories/GHSA-g3hv-75wg-m249) (globparts denial of service)       | moderate | 9.0.9, 10.2.6  | The patched line starts at 11.0.1. ESLint 10.14.0 and `typescript-eslint` require `^10.2.x` (installed 10.2.6). `glob@10.5.0` requires `^9.0.4` (installed 9.0.9). `@nestjs/cli` already depends on 11.0.5, which is outside the advisory. |

## 15. Threat model (STRIDE)

| Threat                 | Example                                                                  | Mitigations                                                                                                        |
| ---------------------- | ------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------ |
| Spoofing               | stolen API key or session                                                | Argon2id hashes, scopes, roll and revoke, short-lived JWTs, refresh reuse detection, step-up for sensitive actions |
| Tampering              | altered amount at checkout, altered card ciphertext, forged webhook      | amounts from the server-side session, AAD-bound AES-GCM, HMAC webhook signatures with timestamps                   |
| Repudiation            | a merchant denies approving a review or issuing a refund                 | actor on every event, hash-chained audit log                                                                       |
| Information disclosure | another merchant's data, PAN in logs                                     | merchant from the principal, RLS, 404 policy, vault isolation, log denylist and log-scan test                      |
| Denial of service      | login brute force, request bursts, slow webhook endpoints                | rate limits, timeouts, bounded webhook concurrency, risk-call budget                                               |
| Elevation of privilege | a `viewer` calling a capture route, a dashboard token on platform routes | permission checks on every route, registry test, token audiences, cross-tenant suite                               |

## 16. Pull request checklist

- [ ] No new log line or error message contains a field from the "never" list.
- [ ] New routes declare a permission (or are listed as public with a reason) and are in the cross-tenant suite.
- [ ] New merchant-scoped tables have `merchant_id` and an RLS policy.
- [ ] Routes that create resources accept `Idempotency-Key`.
- [ ] Mutations record their actor.
- [ ] Request and response types come from `libs/contracts`.
- [ ] New consumers use the inbox and the retry/DLQ topics; new producers use the outbox.
- [ ] Migrations grant only what the role needs.
- [ ] New dependencies are pinned and pass the vulnerability checks.
