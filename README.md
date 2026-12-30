<p align="center">
  <img src="apps/web/public/logo_horizontal.png" alt="Iris Gate" width="420" />
</p>

# Iris Gate

[![CI](https://github.com/lloliveiradev/iris-gate/actions/workflows/ci.yml/badge.svg)](https://github.com/lloliveiradev/iris-gate/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

API-first payments gateway for local study. A Go service owns merchants, API keys, and payment intents. A NestJS service scores fraud over an internal HTTP API and publishes results to Kafka. A Next.js app is the merchant dashboard. OpenAPI and AsyncAPI files in `libs/contracts` are the only shared language between them.

> [!IMPORTANT]
> This stack is for localhost. The default database password, the fake acquirer, and the dev session secret are not production settings. The API accepts an opaque `card_token`. It does not accept a PAN, CVV, or expiry.

> [!NOTE]
> This README describes the code as it is today. The approved target design (automatic capture, synchronous fraud scoring, user accounts, card vault, hosted checkout) is in [`docs/design/to-be.md`](docs/design/to-be.md), and the delivery phases are in [`docs/roadmap.md`](docs/roadmap.md).

## Features

- **Identity** — create a merchant, issue an API key (`irk_<prefix>.<secret>`), revoke it. Only the Argon2id hash is stored. `GET /v1/me` requires `Authorization: Bearer`.
- **Payments** — create, authorize, and capture a payment intent. Money is an integer in minor units plus an ISO-4217 currency. `POST /v1/payment-intents` requires `Idempotency-Key`.
- **Fraud** — specification rules (`BLOCKED_CARD` 1.0 mandatory with effective score >= reject, `UNUSUAL_AMOUNT` 0.6 with `thresholdPercent` 50 = 1.5x average captured amount, `VELOCITY` 0.5 for > 5 attempts in 24 h, `DECLINE_BURST` 0.7 for > 3 declines in 24 h) return `APPROVE`, `REVIEW`, or `REJECT` (thresholds review 30 / reject 70). Any `FraudRule` seed must keep `BLOCKED_CARD` enabled with weight >= 0.7.
- **Delivery** — state and the Kafka outbox commit in one transaction. A relay publishes. Synchronous risk scoring deduplicates by `payment_intent_id`.
- **Dashboard** — Next.js App Router, `en` / `pt` / `es`, landing page plus payment-intent screens. People sign in with email and password; the tokens stay in an encrypted httpOnly cookie.
- **Local broker** — Postgres 18, Kafka in KRaft mode, and Karapace (schema registry) via Docker Compose.

## Getting started

### Prerequisites

- Go 1.27 (the `toolchain go1.27.4` line downloads it automatically when your Go is older)
- Node.js 26 LTS (24.11 or newer works), with Corepack (`packageManager` is Yarn 4.18.1; Node 25+ needs `npm install -g corepack` first)
- Docker with Compose

Optional later: `lefthook`, `gitleaks` (`make tools` installs `golangci-lint` v2.15.0 and `gofumpt` v0.12.0 into `.tools/bin`, so no global install is needed for Go linting or formatting).

### Run locally

```bash
make bootstrap     # yarn install, copy infra/docker/.env, start Compose
make tools         # install pinned golangci-lint and gofumpt into .tools/bin
make install-hooks # optional: enable lefthook pre-commit and commit-msg hooks
make migrate       # apply the iris and antifraud migrations as the migrator roles
make dev           # start Compose if needed, then the API (:8080) and the dashboard (:3000); Ctrl-C stops both
```

To run one process alone: `make -C apps/api dev` or `make -C apps/web dev`. Run `make migrate` again after pulling a new migration; the services never migrate on their own.

### Database roles

Each service connects with its own least-privilege Postgres role ([to-be section 9.2](docs/design/to-be.md#92-roles)). The init script `infra/docker/postgres/initdb/10-roles.sh` creates them, and the `antifraud` database, the first time the Postgres volume starts empty:

| Database    | Role                 | Used by                                  | Rights                |
| ----------- | -------------------- | ---------------------------------------- | --------------------- |
| `iris`      | `iris_migrator`      | `make migrate` (`apps/api/cmd/migrate`)  | owns the schema, DDL  |
| `iris`      | `iris_app`           | API request handlers, `irisctl`          | DML only              |
| `iris`      | `iris_worker`        | outbox relay                             | DML, `BYPASSRLS`      |
| `iris`      | `iris_platform`      | `GET /v1/platform/merchants`             | `SELECT`, `BYPASSRLS` |
| `antifraud` | `antifraud_migrator` | `make migrate` (`prisma migrate deploy`) | owns the schema, DDL  |
| `antifraud` | `antifraud_app`      | anti-fraud runtime                       | DML only              |

A role connects only to its own database. The bootstrap superuser (`POSTGRES_USER`) is left to the init scripts and `make psql`. Passwords are local placeholders in `infra/docker/.env`; the services read one URL per role (`IRIS_APP_DATABASE_URL`, `IRIS_WORKER_DATABASE_URL`, `IRIS_PLATFORM_DATABASE_URL`, `IRIS_MIGRATOR_DATABASE_URL` in `apps/api`; `DATABASE_URL` and `ANTIFRAUD_MIGRATOR_DATABASE_URL` in `apps/anti-fraud`), whose defaults match those placeholders.

The roles exist only on a volume created after this script. To recreate the stack from scratch, or after changing a password in `infra/docker/.env`:

```bash
make nuke && make bootstrap && make migrate
```

`make up` already starts the anti-fraud container and publishes it on host port `13001` (the process inside the container still listens on `3001`) and hot-reloads its source, so `make dev` does not start it on the host. Run `make -C apps/anti-fraud dev` only after stopping that container, with `apps/anti-fraud/.env` copied from `.env.example`.

The API listens on `:8080`, connects to Postgres on `localhost:15432` as `iris_app` (the outbox relay as `iris_worker`) and to Kafka on `localhost:19092`. Leave `ACQUIRER_URL` empty to use the fake acquirer. Outbound mail defaults to local Mailpit (`MAILER_HOST=localhost`, `MAILER_PORT=11025`, `MAILER_FROM=no-reply@iris-gate.local`, `MAILER_TLS_MODE=none`, optional `MAILER_USERNAME` and `MAILER_PASSWORD`).

Compose names the project `ig`. Containers are `ig-postgres`, `ig-kafka`, `ig-kafka-init`, `ig-karapace`, `ig-anti-fraud`, and `ig-mailpit`. The network is `ig`. Volumes are `ig-postgres-data` and `ig-kafka-data`. Host ports come from `infra/docker/.env` and stay off the well-known defaults so this stack does not collide with another Postgres or Kafka on the same machine:

| Service      | Host port                                      | Container port                                   |
| ------------ | ---------------------------------------------- | ------------------------------------------------ |
| Postgres     | `15432`                                        | `5432`                                           |
| Kafka        | `19092`                                        | `29092` published; `9092` for in-network clients |
| Karapace     | `18081`                                        | `8081`                                           |
| anti-fraud   | `13001` (public); `127.0.0.1:13002` (internal) | `3001` (public); `13002` (internal)              |
| Mailpit SMTP | `127.0.0.1:11025`                              | `1025` (`MAILPIT_SMTP_PORT`)                     |
| Mailpit UI   | `127.0.0.1:18025`                              | `8025` (`MAILPIT_UI_PORT`)                       |
| API          | `8080`                                         | host process, not Compose                        |
| dashboard    | `3000`                                         | host process, not Compose                        |

### Sign in to the dashboard

The dashboard is at [http://localhost:3000/en](http://localhost:3000/en). People sign in with email and password, which needs two things that a fresh checkout does not have: a signing key and a user.

1. **Signing key.** `JWT_SIGNING_KEYS` and `JWT_ACTIVE_KID` are empty by default, and then nobody can sign in. Generate a local key with the command in [`apps/api/.env.example`](apps/api/.env.example), then start the stack with both variables in the shell (the API does not read a `.env` file):

   ```bash
   export JWT_SIGNING_KEYS='[{"kid":"local-1","private_key_b64":"<generated key>"}]'
   export JWT_ACTIVE_KID=local-1
   make dev
   ```

2. **User.** Sign up, open the message in Mailpit at [http://localhost:18025](http://localhost:18025), and send the token at the end of its link:

   ```bash
   curl -s localhost:8080/v1/auth/signup -H 'Content-Type: application/json' \
     -d '{"name":"Ana","email":"ana@example.com","password":"<12 or more characters>","legal_name":"Acme Pagamentos LTDA","document":"12345678000100"}'
   curl -s localhost:8080/v1/auth/verify-email -H 'Content-Type: application/json' -d '{"token":"<token>"}'
   ```

You can sign in now. The merchant starts `pending`, so payment routes answer `403 merchant_not_active` until a platform admin approves it:

```bash
make bootstrap-admin EMAIL=admin@example.com   # once; prints a setup_token
curl -s localhost:8080/v1/auth/password-reset/confirm -H 'Content-Type: application/json' \
  -d '{"token":"<setup_token>","new_password":"<12 or more characters>"}'
curl -s localhost:8080/v1/auth/login -H 'Content-Type: application/json' \
  -d '{"email":"admin@example.com","password":"<password>","audience":"iris-platform"}'
curl -s -X POST localhost:8080/v1/platform/merchants/<merchant_id>/approve -H 'Authorization: Bearer <access_token>'
```

### API keys for integrations

API keys are for server-to-server calls, never for the dashboard. The operator CLI creates a merchant and a key:

```bash
make irisctl ARGS="create-merchant --legal-name 'Acme Pagamentos LTDA' --document 12345678000100 --contact-email ops@acme.example.com --active"
make irisctl ARGS="issue-api-key --merchant-id <merchant id from the previous output>"
```

`--active` is for local/dev onboarding; without it, new merchants start `pending`. `issue-api-key` prints the secret once, on stdout. Copy it then; it is not stored. `make irisctl ARGS="revoke-api-key --merchant-id <merchant id> --id <key id>"` revokes a key. A signed-in user manages the merchant's keys through `/v1/api-keys`.

### Calls worth trying

| Method | Path                                              | Auth                       |
| ------ | ------------------------------------------------- | -------------------------- |
| `GET`  | `/healthz`, `/readyz`                             | no                         |
| `GET`  | `/v1/me`                                          | bearer                     |
| `GET`  | `/v1/payment-intents`, `/v1/payment-intents/{id}` | bearer                     |
| `POST` | `/v1/payment-intents`                             | bearer + `Idempotency-Key` |
| `POST` | `/v1/payment-intents/{id}/authorize`              | bearer                     |
| `POST` | `/v1/payment-intents/{id}/capture`                | bearer                     |

HTTP examples live in `apps/api/tests/*.http`. The typed browser client is `@iris-gate/sdk-web`.

## How a payment moves

```text
dashboard / SDK
    │  POST /v1/payment-intents   (pending)
    ▼
apps/api  ── one transaction ──►  payment_intents + outbox
    │
    │  relay
    ▼
Kafka topics
    payments.payment_intent.created.v1
    payments.payment_intent.authorized.v1
    payments.payment_intent.captured.v1
    payments.payment_intent.failed.v1

authorize: pending → authorized     (a repeat call is a no-op)
capture:   authorized → captured    (a repeat call is a no-op)
fail:      pending → failed
```

`apps/anti-fraud` runs the rules in `libs/fraud` and publishes `fraud.assessment.completed.v1` through its own outbox. The Kafka assessment request topic was retired in phase 10; synchronous risk scoring is defined in `libs/contracts/http/fraud-internal.openapi.yaml`.

`refunded` and `canceled` are status names only. There is no use case for them yet.

## Repository layout

```text
apps/api            Go HTTP process. Composition root only (chi, slog).
apps/web            Next.js 16 dashboard and landing page.
apps/anti-fraud     NestJS 12 service. Prisma 7, KafkaJS, internal risk API, outbox.
libs/identity       Merchants and API keys. domain → application → infra.
libs/payments       Payment intents, acquirer port, Postgres, outbox relay.
libs/fraud          TypeScript rules consumed by apps/anti-fraud.
libs/contracts      OpenAPI, AsyncAPI, and generated Go/TS types.
libs/sdk-web        Fetch client for the dashboard.
libs/shared         Shared kernel (pgtenant for RLS transactions). Keep domain logic out of it.
infra/docker        Compose stack: Postgres (initdb), Kafka (topic list), Karapace, anti-fraud.
configs             Tool configs shared by several packages: tsconfig bases, ESLint, golangci-lint.
tools               Developer scripts (seed, DLQ replay, e2e runner), added by the delivery phases.
docs                Design (as-is, to-be, design system), specs, plans, roadmap, architecture, security, ADRs.
```

Inside a context the arrow points inward: `infra` implements ports, `application` orchestrates, `domain` stays free of chi, pgx, Nest, Prisma, and Kafka. Apps wire libraries. Libraries do not import apps.

## Development

| Command                                  | What it does                                                                                                                        |
| ---------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `make help`                              | List root targets                                                                                                                   |
| `make tools`                             | Install pinned `golangci-lint` (v2.15.0) and `gofumpt` (v0.12.0) into `.tools/bin`                                                  |
| `make install-hooks`                     | Install git hooks (`lefthook`)                                                                                                      |
| `make dev`                               | Stack up, then the API and the dashboard on the host                                                                                |
| `make migrate`                           | Apply the iris (Go) and antifraud (Prisma) migrations as the migrator roles, then restart anti-fraud                                |
| `make test` / `make lint` / `make build` | Run the target in every package that defines it (Go tests with `-race`, Jest, Vitest; golangci-lint with `configs/go/golangci.yml`) |
| `make -C libs/identity test-int`         | Identity tests that need Postgres (`-tags=integration`)                                                                             |
| `make -C libs/payments test-int`         | Payments integration and RLS tests against Postgres; needs `DATABASE_URL` and `IRIS_APP_DATABASE_URL` on the same database          |
| `make -C apps/api test-int`              | Database role tests against the migrated stack; export `infra/docker/.env` first (`set -a && . infra/docker/.env && set +a`)        |
| `make -C apps/web e2e`                   | Playwright                                                                                                                          |
| `make gen-contracts`                     | Regenerate Go and TypeScript from the OpenAPI specs                                                                                 |
| `make gen-contracts-check`               | Fail if generated files drifted (CI does this)                                                                                      |
| `make psql` / `make kafka-topics`        | Local Postgres shell and topic list                                                                                                 |
| `make down`                              | Stop Compose, keep volumes                                                                                                          |
| `make nuke`                              | Stop Compose and delete volumes                                                                                                     |

Edit `libs/contracts/http/*.openapi.yaml` or `libs/contracts/events/**`, then run `make gen-contracts`. Do not hand-edit `libs/contracts/generated`. JSON fields are `snake_case`. New HTTP routes stay under `/v1`. A breaking event is a new `.vN` topic, not a silent field rename.

Format Go with `gofumpt` and TypeScript, JSON, YAML, and Markdown with Prettier. `make install-hooks` enables lefthook (format plus Conventional Commits). CI runs contracts, `apps/api`, `libs/sdk-web`, `apps/web`, `libs/fraud`, `apps/anti-fraud`, and gitleaks.

Web copy goes in `apps/web/messages/{en,es,pt}.json`. The default locale is `en`, and every route is prefixed (`/en`, `/pt`, `/es`).

## Documentation

| Doc                                                                           | Use it for                                                           |
| ----------------------------------------------------------------------------- | -------------------------------------------------------------------- |
| [`docs/README.md`](docs/README.md)                                            | Index of the documentation and how the documents relate              |
| [`docs/design/as-is.md`](docs/design/as-is.md)                                | What the code does today, with known defects                         |
| [`docs/design/to-be.md`](docs/design/to-be.md)                                | Approved target design                                               |
| [`docs/roadmap.md`](docs/roadmap.md) and [`docs/specs`](docs/specs/README.md) | Phases, order, and the spec of each phase                            |
| [`docs/architecture.md`](docs/architecture.md)                                | Bounded contexts, hexagonal layout, communication rules, conventions |
| [`docs/security.md`](docs/security.md)                                        | Security baseline with the status of each control                    |
| [`docs/adr`](docs/adr)                                                        | Accepted decisions (DDD, outbox, contracts)                          |
| [`AGENTS.md`](AGENTS.md)                                                      | Rules that are easy to break while editing                           |

## Contributing

Setup, branches, commits, and pull requests are in [CONTRIBUTING.md](CONTRIBUTING.md). Community expectations are in [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md). Report a vulnerability privately, as [SECURITY.md](SECURITY.md) describes.

## Troubleshooting

- **Port 13001 is taken.** Compose already publishes anti-fraud there. Stop that container before a host `make -C apps/anti-fraud dev`.
- **A host port is still taken.** Change `POSTGRES_PORT`, `KAFKA_PORT`, `KARAPACE_PORT`, or `ANTI_FRAUD_PORT` in `infra/docker/.env`, then point the API's `IRIS_*_DATABASE_URL` and `KAFKA_BROKER`, and the anti-fraud `DATABASE_URL` and `ANTIFRAUD_MIGRATOR_DATABASE_URL`, at the Postgres and Kafka ports you chose. `KAFKA_ADVERTISED_LISTENERS` follows `KAFKA_PORT`.
- **Contract check fails.** Run `make gen-contracts` and commit the generated files together with the spec.
- **API cannot reach Postgres or Kafka.** `make ps` should show healthy `ig-postgres` and `ig-kafka`. Defaults assume `localhost:15432` and `localhost:19092`. An `infra/docker/.env` created before those defaults still has the old ports; update it or delete it and run `make up` again. `make down` and `make nuke` affect only the `ig` project.
- **`password authentication failed for user "iris_migrator"` (or another role).** The Postgres volume predates the roles, or a password in `infra/docker/.env` changed after the volume was created. Init scripts run only on an empty volume: `make nuke && make bootstrap && make migrate`.
- **`permission denied` on a new table.** It was created by a role other than the migrator (for example the superuser in `make psql`), so the default privileges did not apply. Create tables only through migrations and `make migrate`.
