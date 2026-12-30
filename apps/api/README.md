# apps/api

Go HTTP process for Identity and Payments. chi and `log/slog` live here. Merchants, API keys, payment intents, the acquirer call, and the outbox live in `libs/identity` and `libs/payments`. `cmd/api/main.go` is the composition root: it opens Postgres, wires the use cases, and mounts the routers. `cmd/migrate` applies the migrations; the API process never does.

The module is Go 1.27 (`toolchain go1.27.4`), resolved through the repo `go.work`. This process does not read a `.env` file. Set variables in the shell or accept the defaults.

Postgres and Kafka come from `make up`. Then, from the repo root:

```bash
make migrate         # once, and after each new migration
make -C apps/api dev
```

The process listens on `http://localhost:8080` and logs JSON to stdout. `SIGINT` and `SIGTERM` stop the server with a 10 second shutdown timeout.

> [!IMPORTANT]
> Defaults are for localhost. The database roles are `iris_app`, `iris_worker`, `iris_platform` and `iris_migrator`, with the placeholder passwords of `infra/docker/.env.example`. An empty `ACQUIRER_URL` selects the in-memory fake acquirer. The API accepts an opaque `card_token`. It does not accept a PAN, CVV, or expiry.

## What main wires

1. One `pgxpool` from `IRIS_APP_DATABASE_URL`, as `iris_app`: DML only, no DDL. Identity and payments share the `iris` database. The fraud worker uses a different database. A second pool from `IRIS_PLATFORM_DATABASE_URL`, as the `SELECT`-only `iris_platform`, serves `GET /v1/platform/merchants`.
2. No migrations. `make migrate` (repo root) runs `cmd/migrate`, which applies the embedded identity, then payments, SQL as `iris_migrator` from `IRIS_MIGRATOR_DATABASE_URL`.
3. Identity use cases: create merchant, issue API key (Argon2id, secret returned once), revoke, authenticate.
4. Payments use cases: create, authorize, capture. Authorize calls the acquirer port.
5. One access middleware (`identityhttp.Authenticator`) on payment routes and on `GET /v1/me`, built per route from its `RouteSpec`. The credential is `Authorization: Bearer` with an API key (`irk_<prefix>.<secret>` secret, `irr_<prefix>.<secret>` restricted, `ipk_<prefix>` publishable) or, when `JWT_SIGNING_KEYS` and `JWT_ACTIVE_KID` are set, an EdDSA access token. Missing or invalid is 401. A revoked key is 403. A credential without the route's permission is 403 `insufficient_scope`, and a token of the other audience is 403 `wrong_audience`.
6. Idempotency middleware only on `POST /v1/payment-intents`.
7. The payments outbox relay, unless `RELAY_ENABLED=false`, on its own pool from `IRIS_WORKER_DATABASE_URL` (`iris_worker`). It polls every 250 ms, batches of 100, and publishes whatever topic is stored on the outbox row: `payments.payment_intent.created.v1`, `authorized.v1`, `captured.v1`, and `failed.v1`. It does not publish `fraud.assessment.requested.v1`.

chi adds request id, recover, and a 30 second timeout. `ReadHeaderTimeout` on the server is 5 seconds.

Signup, verification resend, login, password reset (request and confirm), invitation accept, password change and re-authentication are rate limited per client IP and, when the request names an account, per email, invitation or user. Password change and re-authentication share one limit. An exceeded limit answers 429 `rate_limited` with `Retry-After`. Counters live in process memory, so each replica counts on its own. The client IP is the connection's peer address; `X-Forwarded-For` is read only when that peer is in `TRUSTED_PROXIES`. Behind a proxy that is not listed there, every client shares one allowance.

`/healthz` returns `{"status":"ok"}`. `/readyz` returns `{"status":"ready"}`. Readiness does not check Postgres or Kafka.

## Routes

Errors use `application/problem+json`. Contracts are `libs/contracts/http/identity.openapi.yaml` and `payments.openapi.yaml`. Handlers live in the libs, not in this app.

| Method        | Path                                                             | Access                                 |
| ------------- | ---------------------------------------------------------------- | -------------------------------------- |
| `GET`         | `/healthz`, `/readyz`                                            | public                                 |
| `GET`         | `/v1/me` (principal, merchant and permissions)                   | any merchant principal                 |
| `PATCH`       | `/v1/me` (the caller's display name)                             | any signed-in user, own account        |
| `GET`         | `/v1/me/memberships` (the caller's active memberships)           | dashboard user, own account            |
| `GET`         | `/v1/payment-intents`, `/v1/payment-intents/{id}`                | `payments.read`                        |
| `POST`        | `/v1/payment-intents`                                            | `payments.write` and `Idempotency-Key` |
| `POST`        | `/v1/payment-intents/{id}/authorize`                             | `payments.write`                       |
| `POST`        | `/v1/payment-intents/{id}/capture`                               | `payments.capture`                     |
| `GET`, `POST` | `/v1/platform/merchants`                                         | platform staff, `merchants.manage`     |
| `POST`        | `/v1/platform/merchants/{id}/approve`, `/suspend`, `/reactivate` | platform staff, `merchants.manage`     |

The table mirrors the route registry (`internal/httpapi/route_registry.go`), which collects the `RouteSpec` of every context. `NewRouter` refuses to start when the mounted routes and the registry differ. A publishable key is refused on every protected route above.

Payment routes need an `active` merchant: a `pending` or `suspended` one answers 403 `merchant_not_active`. `GET /v1/me` stays open to a `pending` merchant. `irisctl create-merchant` and signup create a `pending` merchant, which platform staff approve with `POST /v1/platform/merchants/{id}/approve`. `POST /v1/platform/merchants` creates an `active` one.

A merchant manages its own API keys over HTTP: `GET /v1/api-keys`, `POST /v1/api-keys`, `POST /v1/api-keys/{id}/roll` and `POST /v1/api-keys/{id}/revoke`. All four need `api_keys.manage` and stay open to a `pending` merchant. Create and roll also need step-up, so an API key cannot call them, and their answer is the only one that shows the new secret. Platform staff create merchants over HTTP (`POST /v1/platform/merchants`), and an operator can also create merchants and issue or revoke any merchant's keys with `irisctl`. From the repo root:

```bash
make irisctl ARGS="create-merchant --legal-name <name> --document <14 digits> --contact-email <email>"
make irisctl ARGS="issue-api-key --merchant-id <uuid> [--kind restricted --scopes a,b]"
make irisctl ARGS="revoke-api-key --merchant-id <uuid> --id <uuid>"
```

Each command prints one JSON object on stdout. `issue-api-key` is the only one that prints a secret (field `secret`, the bearer token); it appears once and is not stored. A repeated document fails with `document already exists`. `irisctl` connects as `iris_app` through `IRIS_APP_DATABASE_URL` (default: local Compose Postgres) and expects `make migrate` to have run at least once.

`POST /v1/payment-intents` without `Idempotency-Key` returns 400. The same key and body replay the stored response and set `Idempotent-Replay`. The same key with a different body returns 409. Authorize and capture are idempotent in the domain: repeating the current status is a no-op. `pending → authorized → captured`, and `pending → failed`; any other transition is 409. An acquirer decline is persisted: the intent is saved `failed` with its `failure_code` and `payments.payment_intent.failed.v1` goes to the outbox in the same transaction; the authorize route still answers 200 with the `failed` intent. Get, authorize, and capture load by `(merchant_id, id)` and return 404 `payment_intent_not_found` for an intent owned by another merchant.

REST Client files in `tests/` exercise this surface. Before running them, create a merchant and issue an API key from the repo root with `make irisctl` (`create-merchant`, then `issue-api-key`), paste the returned `secret` into `@api_key_token` in `tests/identity.http` and `tests/payment-intents.http` (and optionally a revoked key's secret into `@revoked_token` in `tests/identity.http`), then run the requests. `tests/identity.http` validates `GET /v1/me` (active, invalid, and revoked credentials) and confirms that nothing can be bootstrapped anonymously: `POST /v1/merchants` and `GET /v1/merchants` return 404, `POST /v1/api-keys` and `POST /v1/api-keys/{id}/revoke` return 401.

## Environment

| Variable                     | Default                                                                                                   |
| ---------------------------- | --------------------------------------------------------------------------------------------------------- |
| `HTTP_ADDR`                  | `:8080`                                                                                                   |
| `IRIS_APP_DATABASE_URL`      | `postgres://iris_app:iris_app@localhost:15432/iris?sslmode=disable`                                       |
| `IRIS_WORKER_DATABASE_URL`   | `postgres://iris_worker:iris_worker@localhost:15432/iris?sslmode=disable`                                 |
| `IRIS_PLATFORM_DATABASE_URL` | `postgres://iris_platform:iris_platform@localhost:15432/iris?sslmode=disable`                             |
| `IRIS_MIGRATOR_DATABASE_URL` | `postgres://iris_migrator:iris_migrator@localhost:15432/iris?sslmode=disable`; read only by `cmd/migrate` |
| `KAFKA_BROKER`               | `localhost:19092` (comma-separated)                                                                       |
| `ENV`                        | `dev` (log field only)                                                                                    |
| `ACQUIRER_URL`               | empty, which selects the fake acquirer                                                                    |
| `ACQUIRER_TOKEN`             | empty, sent only with the HTTP acquirer                                                                   |
| `RELAY_ENABLED`              | `true`                                                                                                    |
| `TRUSTED_PROXIES`            | empty: forwarding headers are ignored                                                                     |
| `RATE_LIMIT_LOGIN_PER_MIN`   | `10` per client IP; twice as many per email                                                               |
| `RATE_LIMIT_SIGNUP_PER_MIN`  | `5` per client IP; twice as many per email                                                                |

A database URL variable that is set but empty stops the process: pgx would otherwise connect with libpq defaults as another role.

## Layout

```text
cmd/api/main.go          composition root and process lifecycle
cmd/migrate/             applies the embedded migrations as iris_migrator; role integration tests
internal/config/         environment
internal/httpapi/        chi router plus /healthz and /readyz
tests/                   identity.http, payment-intents.http, health.http
Dockerfile               distroless nonroot image, port 8080
```

A behavior change belongs in `libs/identity` or `libs/payments`. This directory changes when a use case is constructed, a middleware is attached, or a process setting is added.

## Commands

From the repo root. `make -C apps/api <target>` matches a Make run inside this directory.

| Target         | Effect                                                                                            |
| -------------- | ------------------------------------------------------------------------------------------------- |
| `dev`          | `go run ./cmd/api`                                                                                |
| `migrate`      | `go run ./cmd/migrate` (as `iris_migrator`)                                                       |
| `test`         | `go test -race -count=1 ./...`                                                                    |
| `test-int`     | adds `-tags=integration`: role tests against the migrated stack; export `infra/docker/.env` first |
| `cover`        | race test plus a function coverage summary                                                        |
| `build`        | static `bin/api` (`CGO_ENABLED=0`)                                                                |
| `vet`          | `go vet`                                                                                          |
| `lint`         | `golangci-lint` (installed into `.tools/bin` via `make tools`; `PATH` preferred if present)       |
| `fmt`          | `gofumpt` (installed into `.tools/bin` via `make tools`; `PATH` preferred if present)             |
| `tidy`         | `go mod tidy`                                                                                     |
| `clean`        | removes `bin/` and `coverage.out`                                                                 |
| `docker-build` | `docker build -f Dockerfile -t iris-gate/api:dev ../..` (repo-root context)                       |
