# AGENTS.md

Rules for anyone editing this repo, human or agent. This file is the single source of agent instructions: Cursor and Codex read it directly, and `CLAUDE.md` imports it. Do not duplicate these rules elsewhere; change them here.

Product overview, ports and the quickstart are in `README.md`. Design intent is in `docs/` (start at `docs/README.md`). When a doc and the code disagree, follow the code and `libs/contracts`, then fix the doc if the task is about that behavior.

## How to work

1. Don't assume. Don't hide confusion. Surface tradeoffs.
2. Minimum code that solves the problem. Nothing speculative.
3. Touch only what the task needs. Clean up only your own mess, plus the conventions pass below.
4. Define success criteria. Loop until verified.
5. Keep tasks and pull requests small and focused: one objective, a few files.

### Delivery phases

Planned work is spec-driven. Before implementing a phase, read `docs/specs/README.md` (workflow, branch and reporting rules) and the phase spec. Plans go in `docs/plans/<YYYY-MM-DD>-phase-<NN>-<slug>.md`. Specs, plans and design docs live directly under `docs/`, never in folders named after a tool or framework.

### Track the work on Trello

Coding agents do not touch Trello. The orchestrator owns the board **IrisGate** and is the only agent that creates, moves, comments on, assigns, or closes cards. It does that in autonomous mode, through the `pm-tasks-trello` skill (the Trello adapter) and the `pm-tasks-core` skill (the vocabulary and the autonomous-mode contract). The notes below are for the orchestrator. Read both skills before the first Trello call.

- **Identity.** Agents act as the Trello member **Enki** (username `enki1`, alias `me`); its token lives in the Trello MCP server configuration. The project owner is **Leonardo** (alias `owner`). Never ask for, print or commit the token.
- **Config.** `.trello.json` at the repo root (local and gitignored; never commit it) holds the board, list, label and member ids, `defaults.escalateToAlias: owner`, and the `autonomous` block (enabled, allowlist, scope, audit-log path). Refer to lists, labels and members by alias, never by hard-coded id.
- **Autonomous mode.** Invoke the skill with the `[autonomous]` sentinel (or `LLODEV_PM_TASKS_AUTONOMOUS=1`). Allowed verbs: `task.create`, `task.move`, `checklist.check`, `task.close`, `task.comment.add`, `task.assignee.add`. Deleting, archiving or renaming cards, replacing descriptions and removing members are forbidden.

Board flow: **Backlog → WIP → Review → Done**. A coding agent never moves a card to Done.

| List    | A card goes there when                                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| ------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Backlog | it is created from the phase plan: one card per plan task, named `Phase NN · <task>` with no `[area]` prefix (the area goes in labels), with the task's steps as a checklist, labels for the area (`api`, `web`, `antifraud`, `core`, `messaging`, `infra`, `ci`, `security`, `identity`, `payments`, `contracts`, `docs`), plus `blocker`, plus one agent label per card (`agent:cursor`, `agent:claude`, `agent:agy`), and links to the plan and the spec in the description |
| WIP     | work on that task starts; the orchestrator moves the card here                                                                                                                                                                                                                                                                                                                                                                                                                 |
| Review  | the pull request is open and CI is green: the orchestrator moves the card here, comments the pull request link, and assigns `owner`. A decision the spec does not cover, a conflict between documents, a visual change, or an owner gate also stays here                                                                                                                                                                                                                       |
| Done    | the owner has merged the pull request. Only the orchestrator moves the card here and closes it. A coding agent never does                                                                                                                                                                                                                                                                                                                                                      |

- Mirror every transition as it happens, never in a sweep at the end. Check each checklist item as soon as that step is verified.
- **Blocked:** comment the blocker, add the `blocker` label and assign `owner`. The card stays in WIP; do not move it to Done or close it.
- **Work only a human can do** (a credential, a decision, a merge, a design session, an approval): create a card in Backlog assigned to `owner`, saying what is needed and why, and mention it on the card it blocks.
- Card titles, descriptions and comments follow the `locale` in `.trello.json` (pt-BR). That is board narration, not repository content. Code, comments, docs, commit messages and pull requests are in English.
- If `.trello.json` lacks a list the flow needs (for example `review`), do not guess an id: refresh the config with the skill's init or doctor flow, or open an owner card.

**Audit log.** The skills append one JSON line per Trello write to `.logs/pm-tasks/trello/audit.log` (the path set in `.trello.json`; `.logs/` is gitignored). Each line carries the timestamp, verb, result, card id, URL or name, list ids, comment id and session. That file is the agent's record of task ids and of what each MCP call did; the board is the owner's view, and both must stay in sync.

- Use one `session` id per phase run (for example `phase-06-2026-11-11`) so the entries of a phase can be filtered.
- Nothing else goes in `.logs/`: no debug dumps, test output or copies of MCP payloads.
- Rotate the file when it passes 1 MB and keep 3 archives, with the core skill's `rotate-audit.mjs --tool trello --max-size 1048576 --keep 3 --log-path .logs/pm-tasks/trello/audit.log`.

### Push and pull requests

- Git over SSH is blocked; never push through an ssh remote.
- Push with HTTPS through the GitHub CLI's credential helper, e.g. `git push https://github.com/lloliveiradev/iris-gate.git <branch>`, and open the PR with `gh pr create` (fill title and body; link the Trello card and issue).
- Never push to `main` directly (protected by a ruleset) and never force-push; work on a branch and open a PR.
- Never merge your own PR; the owner reviews and merges.
- Pull request title and body are written in English and filled from [`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md). Pass that filled file to `gh pr create --body-file`, or open the pull request in the GitHub UI so the template is inserted. Code, comments, docs, commits and pull requests are all in English.
- **Run metrics.** Fill the `## Run metrics` section in every pull request you open, and update it if you push fixes. Record the agent, model, effort, wall time, tokens or cost, and fix rounds. Write `n/a` for a value the agent cannot see.

### Explore with CodeGraph first

This repo is indexed by CodeGraph (`.codegraph/`, local to each machine and not committed). Use it before grep, find or opening files:

- MCP tool `codegraph_explore` when your client has it; otherwise the CLI: `codegraph explore "<symbols, files or a question>"`.
- One call returns the verbatim source of the relevant symbols, the call paths between them and what depends on them. Use it to find code, understand a flow, and check the blast radius before changing a symbol.
- If results look stale after large changes, run `codegraph sync`. If `.codegraph/` does not exist on your machine, run `codegraph init`.
- Fall back to grep and file reads only for what CodeGraph does not cover (Markdown, YAML, SQL, Makefiles).

### Skills

Project skills live in `.agents/skills/` (symlinked from `.claude/skills`). Each skill directory contains a `SKILL.md`; read the relevant skill before executing a task. The `ts-ddd-*` skills still reference paths from another project and apply only to `apps/anti-fraud`.

## Design rules

### Domain-driven design

- One bounded context per `libs/<context>`: `identity`, `payments`, `fraud` today; `checkout`, `webhooks`, `vault` as the phases add them. Names in code follow the ubiquitous language of `docs/architecture.md` section 3.
- **Aggregates own their invariants.** State changes go through methods on the aggregate (`PaymentIntent.Confirm`, `Review.Resolve`), which validate and return domain events. No anemic structs mutated from use cases, and no status assigned from outside the aggregate.
- **Value objects** for concepts with rules (`Money`, `Email`, `CardRef`, `Score`): immutable, validated at construction, compared by value.
- One repository per aggregate, defined as a port in `application` and implemented in `infra`. Repositories load and save whole aggregates; they hold no business rules.
- Domain errors are typed (sentinel errors in Go, error classes in TypeScript) and mapped to HTTP or messages in `infra`.
- Contexts never share tables or import each other's entities. They talk through ports (in process), internal HTTP with a contract, or versioned events.

### Clean architecture

- Layers: `domain` → `application` → `infra`, with the dependency arrow `infra → application → domain`.
- `domain/` imports nothing from chi, pgx, Kafka, Nest, Prisma, HTTP, SQL or another context. `application/` imports only `domain/` and its own ports.
- `apps/*` are composition roots: config, pools, adapters, wiring, `Mount`. No business rule lives in `apps/`.
- Generated DTOs are not domain types. Map them in `infra`.
- Side effects (database, Kafka, acquirer, vault, risk service, mail, clock, id generation) sit behind ports so use cases are testable with fakes.

### SOLID, as applied here

- **Single responsibility:** one use case per type and file. A handler decodes, calls one use case, encodes. A repository persists.
- **Open/closed:** extend by adding, not by editing switch statements. A new fraud rule is a new specification registered in the rule registry; a new acquirer is a new adapter of the `Acquirer` port.
- **Liskov substitution:** every adapter honors its port's contract, including errors and idempotency. When a port has several adapters (fake and real), they share contract tests.
- **Interface segregation:** small ports shaped by the use case that needs them, not one large repository or client interface.
- **Dependency inversion:** `application` defines the ports; `infra` implements them; `apps` wires them. Constructors receive dependencies; nothing reaches for globals.

### Clean code

- Intention-revealing names in English, from the ubiquitous language. No abbreviations beyond the common ones (`ctx`, `id`, `tx`).
- Small functions with one level of abstraction. Return early instead of nesting.
- No dead code, commented-out code, unused parameters or speculative options.
- No magic numbers or strings: name them as constants or configuration.
- Fake test values (tokens, keys) live in shared named constants or fixtures, never as repeated literals.
- Comments explain why, not what. Exported Go identifiers and public TypeScript APIs have doc comments.
- Errors are wrapped with context (`fmt.Errorf("load intent: %w", err)` in Go) and never swallowed.
- Go: `context.Context` is the first parameter of anything that does I/O; no `panic` outside `main` and tests; table-driven tests.
- TypeScript: `strict` on, no `any`, no non-null assertions to silence the compiler.

### Conventions pass on every file you touch

When a task makes you edit a file, bring **that file** up to these conventions in the same change:

- translate Portuguese comments, docstrings, log messages, error messages and Makefile help text to English;
- fix naming and structure that break the rules above, as long as the fix stays inside that file and does not change behavior.

Do not open files only to translate or tidy them. Keep these edits in the same commit as the change, or in a separate `style:` or `docs:` commit when the diff would otherwise be hard to review.

## What is already true

- Go 1.27 (`go.work`, toolchain go1.27.4), Node 26 LTS as the runtime (`engines` accepts `>=24.11.0`), Yarn 4.18.1 workspaces through Corepack. The task runner is Make. Do not add pnpm, npm or Turborepo. There is no Python toolchain; do not create a `.venv` or `pyproject.toml`.
- Implemented contexts: `libs/identity`, `libs/payments`, `libs/fraud`. `libs/shared` is the shared kernel, not a context: a Go module with `pgtenant` (plus an empty TypeScript skeleton in `src/`). A new context needs a phase spec.
- Published topic names are the ones in `libs/contracts/events/asyncapi.yaml` (`payments.payment_intent.*.v1`, `fraud.assessment.*.v1`).
- Planned work follows `docs/design/to-be.md` and the phase specs in `docs/specs/`. `docs/architecture.md` and `docs/security.md` mark each planned part with its phase.
- `docs/security.md` lists every control with its status. Do not describe a control as present before its status says `implemented`. Do not weaken the ones that are. When a phase implements a control, update its status there.

The sections below describe current behavior. When a phase changes one of them, that phase updates the section in the same change.

## Contracts

- Edit `libs/contracts/http/*.openapi.yaml` and `libs/contracts/events/**`, then `make gen-contracts`. Never hand-edit `libs/contracts/generated/**`.
- JSON fields are `snake_case`. Routes stay under `/v1`. A breaking change is `/v2` or a new `.vN` topic, not an in-place rename (the one exception is the payments v1 change recorded in phase 11).
- Commit the spec and the generated files together. CI runs `make gen-contracts-check`.
- Every route is declared once, as an `httproute.RouteSpec` (`libs/shared/httproute`): method, pattern, tenant scope (`ScopeTenant`, or `ScopePublic`/`ScopePlatform`/`ScopeSelf` with a reason), access rule (`Public()`, `Authenticated()`, `Merchant(permission)`, `Platform(permission)`), `AllowPendingMerchant` and `RequireStepUp`. A context exports its specs from `Routes()` in its `infra/httpapi` and mounts each route through `Deps.RequireAccess(spec)`; `apps/api/internal/httpapi/route_registry.go` collects them into `RouteRegistry()`. That registry is the only route list: `NewRouter` fails at startup when a mounted route is not declared or a declared route is not mounted, and the route tests and the cross-tenant suite in `apps/api/internal/httpapi` walk it. Every merchant-scoped route must have a case in `apps/api/internal/httpapi/cross_tenant_test.go`, or `make -C apps/api test` fails. Do not add a second list, and do not mount a route outside `RequireAccess`.

## Payments

- `Money` is `AmountCents int64` plus ISO-4217 alpha-3. Amount must be `> 0`. No floats. No mixed currencies.
- Transitions that exist: `pending → authorized → captured`, and `pending → failed`. `MarkAuthorized` and `MarkCaptured` are no-ops when already in the target status; `MarkFailed(code)` records a `failure_code` (`card_declined`), returns the `failed` event, and is a no-op on a failed intent. Only a `pending` intent reaches the acquirer; captured or failed answers 409 `invalid_status_transition`. `refunded` and `canceled` have no methods; do not wire them without a domain change and a contract change.
- An acquirer decline is persisted: the intent is saved `failed` with its `failure_code` and `payments.payment_intent.failed.v1` goes to the outbox in the same transaction. The authorize route still answers 200 with the `failed` intent.
- `payment_intents.version` is an optimistic lock. Every update is conditional on `(id, merchant_id, version)` and increments it; a lost race writes nothing and answers 409 `concurrent_update`. Do not add an unconditional update.
- Every acquirer call carries an idempotency key, the intent id (`Idempotency-Key` header on the HTTP acquirer). A persisted `processing` status before the call is phase 11.
- The `Acquirer` port has `Authorize`, `Capture`, `Void`, `Refund` and `Lookup`; only `Authorize` has a caller until 11.13 and 11.14. Both adapters pass the contract suite in `infra/acquirer/contract_test.go`: the same key returns the same result, and every error wraps either `ErrAcquirerUnavailable` (this call was surely not processed: connection refused, or 4xx except 408, 409 and 429) or `ErrAcquirerOutcomeUnknown` (anything else; retry only under the same key). An error from `Lookup` says nothing about the attempt it asked for. Acquirer errors and decline codes never carry text from the processor, because it may echo card data.
- The fake acquirer decides by card token: `tok_test_declined` (`card_declined`), `tok_test_insufficient_funds` (`insufficient_funds`), `tok_test_timeout` (`ErrAcquirerOutcomeUnknown`, which `Lookup` reports as approved), any other token approved. The tokens are constants in `libs/payments/testfixtures`. The authorize route still records every decline as `card_declined` and answers 500 for a lost answer.
- `card_token` is opaque, length 8–256. Do not add PAN, CVV, expiry or `card_number` to a handler, schema, fixture or log.
- Every repository read by id takes the merchant: `GetByID(ctx, merchantID, id)`. Get, authorize and capture load through it, with the merchant taken from the authenticated principal, never from the request. An intent of another merchant answers 404 `payment_intent_not_found`, the same as a missing id. Do not add an id-only lookup.
- Idempotency records are keyed by `(merchant_id, scope, key)`. The scope is the route (`create_payment_intent`); the middleware reads the merchant from the principal and must be mounted after authentication (no principal → 401). `GetByMerchantAndIdempotencyKey` was removed: replay lives in the middleware, not in `payment_intents`.
- An idempotency reservation (`response_status = 0`) is a lease of `idempotency.LeaseTTL` (60 s, above the 30 s request timeout) held under the request's `lease_token` (migration `0010`). A stale reservation with the same request hash is taken over by exactly one retry; a completed record never is. `Complete` and `Release` match the `lease_token`, so a holder whose lease was taken over settles nothing. Do not add a settle path that ignores the token.
- `POST /v1/payment-intents` requires `Idempotency-Key`. Authorize and capture are idempotent in the domain; do not add a second side effect on retry.
- Payment routes declare a permission: list and get need `payments.read`, create and authorize `payments.write`, capture `payments.capture`. None sets `AllowPendingMerchant`, so a `pending` or `suspended` merchant answers 403 `merchant_not_active` before the idempotency key is reserved. Handlers read the merchant from `identityhttp.PrincipalFromContext`.
- Merchant-scoped payments statements (`payment_intents`, `idempotency_records`, and the lifecycle tables of migration `0012`: `payment_settings`, `payment_attempts`, `refunds`, `reviews`, `payment_intent_events`) run inside `pgtenant.WithMerchant`; all of them have forced RLS (migrations `0005` and `0012`), so a statement outside it sees no rows as `iris_app`. Forced RLS also binds `iris_migrator`, so a data statement on these tables in a migration matches zero rows unless the same transaction lifts `FORCE` first. `payment_intent_events` is append-only: `iris_app` and `iris_worker` have no `UPDATE` or `DELETE` on it. Child tables reference `payment_intents (merchant_id, id)`; do not add a foreign key into identity tables (only `idempotency_records` still has one). Every RLS policy uses `merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid` in `USING` and `WITH CHECK`: a pooled connection keeps an empty string after a transaction-local `set_config`, and `''::uuid` would raise. `outbox_messages` has no `merchant_id` and no RLS; the relay reads it as `iris_worker` without a merchant.
- Insert the aggregate and the outbox row in the same transaction. The relay reads the outbox by `created_at, seq`, because rows of one transaction share `created_at`. Publishing belongs to `libs/payments/infra/kafkarelay`. Use cases do not call Kafka.
- Empty `ACQUIRER_URL` selects the fake acquirer. Do not point that default at a real processor.

## Identity, session, secrets

- Token shape is `irk_<prefix>.<secret>`. Persist only the Argon2id PHC hash. Return the plaintext secret once, at issue time.
- Bearer missing or invalid → 401. Revoked key → 403.
- One middleware, `identityhttp.Authenticator`, authenticates every protected route and builds `domain.Principal`. It accepts `irk_<prefix>.<secret>` (secret), `irr_<prefix>.<secret>` (restricted) and `ipk_<prefix>` (publishable, no secret) API keys, and EdDSA access tokens of the `iris-dashboard` or `iris-platform` audience when `JWT_SIGNING_KEYS` is set. A token scheme must match the stored key kind. `RequireAccess(spec)` then answers 403 `wrong_audience`, `insufficient_scope`, `merchant_not_active` or `reauthentication_required` (step-up: `auth_time` within 5 minutes; an API key never satisfies it).
- `GET /.well-known/jwks.json` is public (`ScopePublic`) and serves `KeySet.JWKS(now)`: public Ed25519 keys only (`kty`, `crv`, `alg`, `use`, `kid`, `x`, never `d`), expired keys left out, and `{"keys":[]}` while no signing key is configured. `POST /v1/auth/reauthenticate` (`ScopeSelf`, `Authenticated()`, users only) re-checks the current user's password with the Argon2id `Hasher` and issues a fresh access token with `auth_time = now`, keeping `sub`, `aud`, `sid` and `mid`; the `role` claim is the role resolved from the database for that request. A wrong password, a disabled user or a user without a password answers 401 `invalid_credentials`.
- `POST /v1/auth/login` and `POST /v1/auth/refresh` are public (`ScopePublic`), and `POST /v1/auth/logout` is `ScopeSelf`, `Authenticated()` (users only, idempotent 204). Login answers one generic 401 `invalid_credentials` across unknown email, wrong password and ineligible accounts. Refresh rotates opaque tokens with a process-local grace cache (`REFRESH_TOKEN_TTL` default `168h`, `REFRESH_GRACE_WINDOW` default `10s`, ADR-0005): in-grace cache hits converge on the rotated pair, in-grace misses answer 409 `concurrent_refresh` without revoking the family, post-grace or revoked reuse revokes the family and answers 401 `refresh_token_reused`, and unknown/expired tokens or revoked sessions answer 401 `invalid_token`.
- `POST /v1/auth/switch-merchant` (`ScopeSelf`, `Authenticated()`, users only) rejects platform tokens with 403 `wrong_audience`, returns a non-cacheable `TokenPair` with a new refresh-token family bound to the target merchant while revoking the previous family, preserves `auth_time` and session expiry, allows `pending` target merchants (Decision 15), and maps `suspended` to 403 `merchant_not_active`, non-member/unknown/removed to 404 `not_found`, and invalid body or same merchant to 400 `validation_error`.
- `POST /v1/invitations/{token}/accept` is public (`ScopePublic`). The handler reads the optional bearer token itself, only through `AuthenticateAccessTokenUseCase`: a refused token counts as no session, a store failure answers 500. A session proof keeps its `auth_time`, so accepting never renews step-up. Every reason the invitation cannot be accepted (unknown, expired, revoked, used, already a member, owner conflict) answers the same 410 `invitation_unavailable`; an existing account without proof answers 401 `authentication_required`, and a wrong password or a disabled user 401 `invalid_credentials`, without spending the invitation. Never log the token.
- `GET /v1/me` (`ScopeTenant`, `Authenticated()`, `AllowPendingMerchant`) answers `{principal, merchant, permissions}` for a merchant user or a secret or restricted API key: `principal` holds `type` and `id`, plus `name` when set and, for a user, `email` and `audience`. A suspended merchant answers 403 `merchant_not_active`, a publishable key 403 `insufficient_scope` and a platform token 403 `wrong_audience`.
- `PATCH /v1/me` (`ScopeSelf`, `Authenticated()`, users of both audiences) changes the caller's own display name with the sign-up name rules (1 to 120 characters, no control, line or paragraph separator, or bidirectional characters; otherwise 400 `validation_error`) and answers the `Principal` object of `GET /v1/me`, with `type` `user` for a platform user too. It stays open while the active merchant is `pending` or `suspended`. The write touches only `users.name`, and only for an active user, so a concurrent password change or email verification is kept; do not replace it with a whole-row update. Like the password change, it appends no audit event. An API key answers 403 `insufficient_scope`.
- `GET /v1/me/memberships` (`ScopeSelf`, `Authenticated()`, dashboard users only) answers `{data: [{merchant_id, legal_name, merchant_status, role}]}` with the caller's active memberships, oldest first, from one query by the principal's user id. It stays 200 while the active merchant is `pending` or `suspended`, so the user can switch to another one. An API key answers 403 `insufficient_scope` and a platform token 403 `wrong_audience`.
- `POST /v1/auth/resend-verification` is public (`ScopePublic`) and answers the same empty 202 for an unknown, verified, disabled or unverified account, after one Argon2id verification on every path. Only an active unverified user gets a new `email_verification` token; the same transaction retires the user's earlier unused ones, and the mail goes out after commit without delaying the response.
- Signup, verification resend, login, password reset (request and confirm), invitation accept, password change and reauthenticate are rate limited in process memory by `identityhttp.NewRateLimits`: per client IP first, then per email, invitation or user at twice the IP limit; reset confirm only per IP. Password change and reauthenticate share one limit, because both check the current password. A refused request answers 429 `rate_limited` with `Retry-After`. Each rule has its own `RateLimiter`; do not share one between rules. A handler behind an email rule decodes `email` as a plain string and refuses display names: `openapi_types.Email` strips them, so the account would differ from the one counted. Such a route is not mounted without its limit, so the process refuses to start. `RATE_LIMIT_LOGIN_PER_MIN` (default 10) and `RATE_LIMIT_SIGNUP_PER_MIN` (default 5) set the per-IP limits. The client address comes only from `ratelimit.ClientIPResolver`, which believes `X-Forwarded-For` only from `TRUSTED_PROXIES` (default empty); do not add chi's `RealIP`. Limiter keys never hold an email or a token in clear.
- Permissions live in `libs/identity/domain/rbac.go` (role matrix of to-be section 4.3) and are resolved per request from the membership role, the platform staff role or the API key kind, never from token claims. A secret key holds every merchant permission except `members.manage`, `settings.write` and `merchant.profile.write`; a restricted key its scopes within that set; a publishable key only `tokens.create` and `checkout.confirm`, so it answers 403 `insufficient_scope` on every merchant route.
- Merchants created by self-service signup or by `irisctl create-merchant` start `pending`; platform sales-led creation (`POST /v1/platform/merchants`) starts `active`. `document` is 14 digits.
- The `/v1/platform/merchants` routes (`ScopePlatform`, `Platform("merchants.manage")`) are the platform console over merchants. A dashboard token answers 403 `wrong_audience` and an API key 403 `insufficient_scope`. `GET` lists every merchant with `status`, `q`, `cursor` and `limit` (1 to 100; an explicit `limit=0` is 400) and is the only one that reads through the `iris_platform` pool. `POST` creates the merchant and its owner invitation and mails the owner after commit; `legal_name` is at most 120 characters there, and a taken document answers 409 `document_already_exists`. `POST /{id}/approve` (`pending` → `active`), `/{id}/suspend` (`active` → `suspended`) and `/{id}/reactivate` (`suspended` → `active`) answer 409 `invalid_status_transition` from any other status, including a repeat. Suspend takes an optional `reason` (at most 500 characters), stored only in the `merchant.suspended` audit event. Every write is audited in its own transaction and runs as `iris_app`.
- API keys have HTTP routes: `GET /v1/api-keys`, `POST /v1/api-keys`, `POST /v1/api-keys/{id}/roll` and `POST /v1/api-keys/{id}/revoke` require `ScopeTenant`, `api_keys.manage`, and allow pending merchants; create and roll also require step-up and answer with `Cache-Control: no-store`.
- The operator CLI `apps/api/cmd/irisctl` (`make irisctl ARGS=...`: `create-merchant`, `issue-api-key`, `revoke-api-key`) remains and reuses the identity use cases. Merchants have only the platform HTTP routes above; do not add any other (defect D8 is closed). The CLI prints a new secret once, on stdout, and never logs. User accounts and roles come in phase 8.
- The dashboard signs people in with email and password; it never reads or stores an API key (defect D9 is closed, and a guard test keeps `apiKey` and `irk_` out of `apps/web/src`). The iron-session cookie holds only the token pair, its expiry and `merchantId`; anything else in it is no session. Do not put a token in props, action results, URLs, `localStorage` or logs.
- Only `apps/web/src/proxy.ts` calls `POST /v1/auth/refresh` (ADR-0007): a render cannot store the rotated token. A refused refresh deletes the cookie; a transient failure keeps it. Every dashboard page calls `requireDashboardUser()`, because the layout is not a guard, and every `catch` around an API call in a dashboard Server Action starts with `settleAccessFailure(err)`. On `GET /v1/me`, and on no other route, 403 `merchant_not_active` means the merchant is suspended and shows the suspended screen.
- `IRIS_SESSION_PASSWORD` has a public development default that `NODE_ENV=production` refuses when a session is sealed or read, not at build time.
- Never log PAN, CVV, `card_token`, API keys, passwords, tokens, raw email or raw document. Never commit `.env` or a real secret. `iris`/`iris`, the database role placeholders in `infra/docker/.env.example` and the dev session password stay local.
- The `Mailer` port lives in `libs/identity/application` (`mailer.go`) and its stdlib SMTP adapter in `libs/identity/infra/mailer`; mail recipients are never logged in clear (mask them through `MaskEmail`), and local mail is caught by Mailpit (`ig-mailpit`, `127.0.0.1:11025` SMTP / `127.0.0.1:18025` UI).

## Database roles

- Each service connects with its own role (to-be section 9.2), created by `infra/docker/postgres/initdb/10-roles.sh`: `iris_app` (API handlers, `irisctl`), `iris_worker` (outbox relay), `iris_platform` (`SELECT` only, the API's `GET /v1/platform/merchants`), `antifraud_app` (anti-fraud runtime). One URL per role: `IRIS_APP_DATABASE_URL`, `IRIS_WORKER_DATABASE_URL`, `IRIS_PLATFORM_DATABASE_URL`, `DATABASE_URL` in apps/anti-fraud. Do not point a service at the superuser or at a migrator.
- Only `make migrate` runs DDL: `apps/api/cmd/migrate` as `iris_migrator` (`IRIS_MIGRATOR_DATABASE_URL`) and `prisma migrate deploy` as `antifraud_migrator` (`ANTIFRAUD_MIGRATOR_DATABASE_URL`). No service migrates on startup; do not add it back.
- App roles get DML on new tables through `ALTER DEFAULT PRIVILEGES` on the migrator, so a table must be created by a migration run as the migrator. App roles have no `BYPASSRLS`, no `TRUNCATE` and no access to `schema_migrations` or `_prisma_migrations`. A role connects only to its own database.
- Role attributes and default privileges live in the init script, which runs only on an empty volume. Changing them needs `make nuke && make bootstrap && make migrate`, and the change belongs in `10-roles.sh` and its tests in `apps/api/cmd/migrate/roles_integration_test.go`.
- Tenant-scoped queries go through `pgtenant.WithMerchant` (`libs/shared/pgtenant`), which sets `app.merchant_id` transaction-locally as the first statement; inside its callback use only the `tx` it hands you. `libs/shared` must stay in the `apps/api/Dockerfile` copy list.

## Fraud

- The payments outbox publishes only `payments.payment_intent.{created,authorized,captured,failed}.v1`. `apps/anti-fraud` no longer consumes `fraud.assessment.requested.v1`; the request topic and `fraud.assessment.failed.dlq` (`DLQPublisher`) are retired (phase 10). Synchronous scoring is served by `POST /internal/v1/risk-assessments` (`libs/contracts/http/fraud-internal.openapi.yaml`) on a separate internal listener (`ANTI_FRAUD_INTERNAL_PORT`, default `13002`; `ANTI_FRAUD_INTERNAL_HOST`, default `127.0.0.1`, overridden to `0.0.0.0` inside Compose while publishing `127.0.0.1:13002:13002` on the host; never a path on the public port `13001`).
- `ServiceTokenGuard` protects `POST /internal/v1/risk-assessments` with `Bearer <FRAUD_SERVICE_TOKEN>`, compared via `crypto.timingSafeEqual` over equal-length buffers. Missing or wrong tokens answer 401 (`application/problem+json`); boot fails when `FRAUD_SERVICE_TOKEN` is empty.
- Scoring is idempotent by `payment_intent_id`: a repeat returns the stored assessment without rescoring or writing a second `attempted` row, and a repeat with a conflicting `merchant_id`, `amount_cents` or `currency` answers 409. A new assessment, its `features_snapshot`, the `attempted` row in `payment_outcomes`, and the `fraud.assessment.completed.v1` outbox row are written in one Prisma `$transaction` (`PrismaScoredAssessmentStore`).
- `FRAUD_TEST_HOOKS` defaults to `false` in code (`true` in `apps/anti-fraud/.env.example` and local Compose). Only when `true` does `test_scenario` (`blocked` → `REJECT`, `review` → `REVIEW`, with reason `TEST_SCENARIO`) take effect; when `false`, the field is ignored.
- Rules are specifications in `libs/fraud`, configured by code and weight. Defaults: `BLOCKED_CARD` 1.0 (mandatory, enabled, effective score >= reject), `UNUSUAL_AMOUNT` 0.6 (`thresholdPercent` 50 = 1.5x the average captured amount), `VELOCITY` 0.5 (> 5 attempts in 24 h), `DECLINE_BURST` 0.7 (> 3 declines in 24 h). Thresholds default to review 30 and reject 70, both in `0..100`, with review `<=` reject. Any `FraudRule` seed must keep `BLOCKED_CARD` enabled with weight >= 0.7.
- Uncertainty fails closed: `REVIEW` or `REJECT`, never a fallback `APPROVE`.
- `apps/anti-fraud` is the Nest composition root (Prisma, Kafka, outbox, internal risk listener). It runs the built `@iris-gate/fraud` package. Change a rule in the lib. Yarn 4 does not run `pre*` scripts, so the `dev`, `build` and `typecheck` scripts build `@iris-gate/fraud` and run `prisma generate` themselves. The `test` script builds `@iris-gate/fraud` before Jest, so `make test` resolves the package on a clean checkout.
- Prisma 7: the client is generated into `apps/anti-fraud/src/infra/prisma/generated/` (gitignored, never edited), `prisma.config.ts` holds the schema path and `ANTIFRAUD_MIGRATOR_DATABASE_URL` (the runtime reads `DATABASE_URL`, as `antifraud_app`), and `PrismaService` connects through the `@prisma/adapter-pg` driver adapter. Schema changes still go through a migration in `prisma/migrations/`.
- Anti-fraud amounts are `BIGINT` in Postgres, and SQL counts come back as `bigint`. Map both in `apps/anti-fraud/src/infra/prisma/bigint.mapping.ts`, which throws outside the safe-integer range (fail closed); never call `Number()` on a value read from the database. Features come from `payment_outcomes` and `card_profiles` (to-be section 8.6) through `PrismaFeatureSnapshotReader`; `Account` and `InvoiceAttempt` no longer exist.
- Consumers dedupe with the `InboxMessage` table. The legacy standalone `InboxStore` port and adapter were removed in phase 10; the phase 13 outcome consumer must reserve the `InboxMessage` row inside its work transaction (never a separate pre-transaction insert that fails open on redelivery) and take the topic name from configuration rather than hardcoding it. Do not apply one message id twice.

## Toolchain

- Run `yarn` from the repo root. Go modules resolve through `go.work`.
- `libs/shared` is a Go module in `go.work` and `PACKAGES`, not a bounded context: contexts and `apps/api` may import it, it imports none of them (depguard `shared-isolation`). Because `go.work` lists it, `apps/api/Dockerfile` must copy its `go.mod`, `go.sum` and sources.
- `make test`, `make lint` and `make build` run in every package (`PACKAGES` in the root Makefile) that defines the target. `make migrate` applies the migrations of both databases. `make dev` starts the stack, then `apps/api` and `apps/web` on the host; anti-fraud is already the Compose service, published on `:13001` (the container process listens on `3001`). The Compose project is `ig` (containers `ig-*`, network `ig`, host ports Postgres `15432`, Kafka `19092`, Karapace `18081`).
- Go tests use `-race`. `make -C libs/identity test-int` needs Postgres. `make -C libs/payments test-int` needs `DATABASE_URL` and `IRIS_APP_DATABASE_URL` on the same database: its `TestIntegration_RLS_*` tests fail without the `iris_app` URL. `SKIP_RLS=1` skips them only where the roles do not exist (CI `go-libs`); CI `api-int` runs them and rejects skips.
- Format with `gofumpt` and Prettier. Lint with golangci-lint v2 and ESLint. `make tools` installs pinned `golangci-lint` (v2.15.0) and `gofumpt` (v0.12.0) into `.tools/bin` (gitignored); Go Makefiles and `lefthook.yml` prefer `PATH` and fall back to `.tools/bin`. Lefthook rejects commits that are not `type(scope): subject`. Do not skip hooks unless the owner asks.
- The API Docker image (`apps/api/Dockerfile`, ignore file `apps/api/Dockerfile.dockerignore`) is built from the repo root context (`make -C apps/api docker-build` or `docker build -f apps/api/Dockerfile -t iris-gate/api:dev .`) with Go 1.27.4 and `gcr.io/distroless/static-debian13:nonroot`.
- Gitleaks false positives are handled with narrow `.gitleaksignore` fingerprints or a single-file allowlist, never by rewriting history.
- Shared tool configs live in `configs/` (see `configs/README.md`): `typescript/` bases that every `tsconfig.json` extends, `eslint/node.mjs`, and `go/golangci.yml`. Their architecture rules (depguard in Go, `no-restricted-imports` in TypeScript) enforce the clean-architecture and context boundaries above. Never silence them with `//nolint` or `eslint-disable`; fix the dependency. A new Go module or context gets its isolation rule in `configs/go/golangci.yml`.
- Infra files go in `infra/`, developer scripts in `tools/` behind a root `make` target, design docs in `docs/design/` (the web design system is in `docs/design/design-system/`).
- New dashboard copy goes in `apps/web/messages/en.json`, `pt.json` and `es.json`. Default locale is `en`. Routes always wear a prefix.
- Code, identifiers, comments, docs, commit messages and pull requests are in English. Dashboard copy is the only product text in Portuguese and Spanish. Trello card titles, descriptions and comments follow the `.trello.json` locale; that is board narration, not repository content.

## Verify before you finish

- Domain or use-case change: `make test` in that library (and `apps/api` if you touched composition).
- Contract change: `make gen-contracts-check`, then the handler or client that maps the DTO.
- Web change: `make -C apps/web typecheck` and `make -C apps/web test`. If copy or routing changed, check `/en`, `/pt` and `/es`.
- Fraud rule change: `make -C libs/fraud test` and `make -C apps/anti-fraud test`.
- Database role or grant change: `make nuke && make bootstrap && make migrate`, then `make -C apps/api test-int` with `infra/docker/.env` exported.
- Phase work: every acceptance criterion of the spec, as `docs/specs/README.md` describes.
