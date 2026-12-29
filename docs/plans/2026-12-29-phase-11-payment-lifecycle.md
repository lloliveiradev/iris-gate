# Phase 11 plan: Payment lifecycle and review

Spec: [`../specs/phase-11-payment-lifecycle.md`](../specs/phase-11-payment-lifecycle.md). Workflow: [`../specs/README.md`](../specs/README.md), "How to run a phase". Design: [`../design/to-be.md`](../design/to-be.md) decisions 1 to 11, sections 4.3, 4.5, 6, 7.1, 8.2, 9, 11.1, 12.2, 12.3 and 13. Related ADRs: [`0002`](../adr/0002-outbox-inbox-for-kafka-atomicity.md), [`0003`](../adr/0003-contracts-as-source-of-truth.md), [`0004`](../adr/0004-internal-fraud-listener-and-fail-closed.md). Previous plan: [`2026-11-20-phase-08-identity-access-api.md`](2026-11-20-phase-08-identity-access-api.md).

This plan schedules the work, fixes the interfaces between tasks, surfaces gaps and defines tests. It changes no spec and no `to-be.md` section.

**Goal:** one `confirm` call scores the risk, authorizes and, by default, captures. Manual capture, review in both modes, cancel, refunds and a history with actors complete the lifecycle.

**Approach:** contracts and schema expand first, so old and new shapes coexist. The backend then moves to the new lifecycle one use case at a time. The dashboard follows on top of phase 09, and a last contract PR removes the old shape.

> [!IMPORTANT]
> **The backend track (11.1 to 11.23) does not need phase 09 and can start now.** The web track (11.24 to 11.36) waits for the phase 09 tasks named in each row. Eight owner questions are in Section 9. Each has a default the plan follows, so none blocks 11.1 to 11.9.

## 1. Starting point

Read from the code at `b8dd68e` (`main`).

| Fact                                                                                                                                                                                                   | Source                                                                                                |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------- |
| The intent knows `pending`, `authorized`, `captured` and `failed`. Capture changes the status without calling the acquirer                                                                             | `libs/payments/domain/payment_intent.go:15-22`, `application/capture_payment.go:27-68`                |
| The `Acquirer` port only authorizes. The fake keeps its results in process memory                                                                                                                      | `application/ports.go:43-45`, `infra/acquirer/fake.go:31-46`                                          |
| `acquirer_ref` is not a column (D5), but the `authorized` event payload carries it, and outbox rows are kept after publishing                                                                          | `infra/pgstore/pgstore.go:42-43,110-117`, `domain/events.go:22-30`                                    |
| `riskclient` exists and fails closed, but nothing wires it. `apps/api` has no variable for the anti-fraud URL or token                                                                                 | `infra/riskclient/client.go`, `apps/api/internal/config/config.go:257-316`                            |
| The risk contract **requires** a non-empty `card_fingerprint` and `card_brand`; the vault that produces them is phase 14                                                                               | `libs/contracts/http/fraud-internal.openapi.yaml:59-90`                                               |
| `payment_intents` has forced RLS, and `iris_migrator` has no `BYPASSRLS`                                                                                                                               | `migrations/0005_rls_payments.sql:19-23`, `infra/docker/postgres/initdb/10-roles.sh:42`               |
| The relay reads the outbox `ORDER BY created_at`, and `created_at` defaults to `now()`, which is the same for every row of one transaction                                                             | `pgstore.go:227-234`, `migrations/0002_payments.sql:35`                                               |
| The broker does not auto-create topics, and the relay publishes one batch at a time: a missing topic fails the batch                                                                                   | `infra/docker/kafka/topics.txt:2`, `infra/kafkarelay/relay.go:50,131`                                 |
| The idempotency scope is a fixed string and the hash covers the body only, not the path                                                                                                                | `infra/idempotency/middleware.go:132,158-159`                                                         |
| The permissions `payments.cancel`, `refunds.create`, `reviews.resolve`, `settings.write`, `metrics.read` already exist                                                                                 | `libs/identity/domain/rbac.go:11-42`                                                                  |
| `apps/web` compares `intent.status` with literals of the generated enum, so removing `pending`, `authorized` or `captured` from the contract breaks its typecheck. An unknown status is shown as it is | `apps/web/src/app/[locale]/dashboard/payment-intents/{columns,row-actions,payment-intents-table}.tsx` |
| The last migration is `0011`. Phase 09 adds no migration and takes ADR number `0007`                                                                                                                   | `libs/identity/infra/pgstore/migrations/`, phase 09 plan (PR #116), sections 3 and 7                  |

## 2. Delivery model

- **One pull request per task**, branched from `main` as `feat/11.<N>-<slug>`, with its own Trello card (`Phase 11 · <task>`) opened and moved by the orchestrator.
- **Size:** at most about 800 changed lines, tests included, generated contracts and `yarn.lock` excluded. A task that passes the limit is split along its own steps, and the PR says so.
- **Each PR is mergeable alone** and leaves `main` working.
- **Docs travel with behavior.** A task that changes a rule in the payments section of `AGENTS.md`, or a control in `docs/security.md`, updates it in the same PR. 11.1 sets phase 11 to `in progress` in `docs/specs/README.md`. This planning PR leaves those files alone because #114 and #115 edit them.
- **Gate for backend tasks:** `make -C libs/payments test`, `make -C libs/payments test-int` (with `DATABASE_URL` and `IRIS_APP_DATABASE_URL`), `make -C apps/api test`, `make lint`. Contract tasks add `make gen-contracts-check` and `make -C apps/web typecheck`. Migration tasks add `make nuke && make bootstrap && make migrate` and `make -C apps/api test-int`.
- **Gate for web tasks:** `make -C apps/web typecheck`, `lint`, `test` and `build`, plus the touched pages under `/en`, `/pt` and `/es`.
- **Models and review:** opus implements and reviews 11.3 to 11.8, 11.10 and 11.13 to 11.19 (state machine, money, locks, permissions, migrations). Per task: one review, at most one fix round, one scoped re-review. Anything beyond that needs the owner's OK first.

### Backend track (parallel with phase 09)

| Task  | Slice                                                     | Depends on         | Est. lines | Wave |
| ----- | --------------------------------------------------------- | ------------------ | ---------- | ---- |
| 11.1  | ADR 0008 and HTTP contract, additive                      | none               | 700        | A    |
| 11.2  | Event contracts and Kafka topics                          | 11.1 (ADR)         | 400        | A    |
| 11.3  | Migration `0012`: columns, tables, RLS, outbox order      | none               | 650        | A    |
| 11.4  | Migration `0013`: status rename and data                  | 11.1, 11.3         | 600        | B    |
| 11.5  | Domain: intent state machine                              | 11.4               | 750        | C    |
| 11.6  | Domain: settings, review, refund, attempt                 | none               | 600        | A    |
| 11.7  | Acquirer port, fake by magic token, HTTP adapter          | none               | 750        | A    |
| 11.8  | Repository: save a whole change in one transaction        | 11.3, 11.5, 11.6   | 800        | D    |
| 11.9  | Idempotency scope per resource                            | none               | 200        | A    |
| 11.10 | Payment settings API                                      | 11.1, 11.3, 11.6   | 700        | B    |
| 11.11 | Create: settings snapshot, actor, event envelope          | 11.2, 11.8, 11.10  | 500        | E    |
| 11.12 | Risk wiring: config, fingerprint, test scenarios          | 11.5               | 450        | D    |
| 11.13 | Confirm use case                                          | 11.7, 11.11, 11.12 | 750        | F    |
| 11.14 | Capture through the acquirer                              | 11.7, 11.11        | 650        | F    |
| 11.15 | Confirm route; `/authorize` removed                       | 11.13, 11.14       | 700        | G    |
| 11.16 | Cancel                                                    | 11.14              | 500        | G    |
| 11.17 | Review by the merchant                                    | 11.15, 11.16       | 700        | H    |
| 11.18 | Review by the platform                                    | 11.17              | 650        | I    |
| 11.19 | Refunds                                                   | 11.9, 11.14        | 750        | G    |
| 11.20 | History route and actor names                             | 11.11              | 650        | F    |
| 11.21 | Read side: status filter, risk and review in the response | 11.8               | 450        | E    |
| 11.22 | Platform metrics                                          | 11.8               | 450        | E    |
| 11.23 | Backend verification and docs                             | 11.1 to 11.22      | 350        | J    |

### Web track (waits for phase 09)

| Task  | Slice                                          | Depends on (phase 09) | Depends on (phase 11) | Est. lines | Wave |
| ----- | ---------------------------------------------- | --------------------- | --------------------- | ---------- | ---- |
| 11.24 | SDK: payment lifecycle methods                 | 09.1, 09.5            | 11.1                  | 350        | W1   |
| 11.25 | Statuses, list filters; Authorize button gone  | 09.8                  | 11.15, 11.21, 11.24   | 600        | W2   |
| 11.26 | Detail: capture and cancel                     | 09.8                  | 11.14, 11.16, 11.25   | 450        | W3   |
| 11.27 | New intent from a test scenario                | 09.8                  | 11.15, 11.24          | 400        | W2   |
| 11.28 | Detail: timeline                               | 09.8                  | 11.20, 11.25          | 400        | W3   |
| 11.29 | Detail: refunds                                | 09.8                  | 11.19, 11.25          | 450        | W3   |
| 11.30 | Merchant review queue                          | 09.8                  | 11.17, 11.25          | 600        | W3   |
| 11.31 | Payment settings page                          | 09.8                  | 11.10, 11.24          | 500        | W2   |
| 11.32 | Console: review queue                          | 09.10                 | 11.18, 11.24          | 600        | W2   |
| 11.33 | Console: metrics                               | 09.10                 | 11.22, 11.24          | 400        | W2   |
| 11.34 | Contract cleanup: old statuses and fields      | none                  | 11.25, 11.27          | 250        | W4   |
| 11.35 | Playwright: one happy path and one review path | 09.21                 | 11.25 to 11.33        | 500        | W5   |
| 11.36 | Phase verification and docs                    | 09.22                 | all                   | 250        | W6   |

- **Can run at the same time:** `11.1 | 11.3 | 11.6 | 11.7 | 11.9` on day one; then `11.2 | 11.4 | 11.10`; later `11.15 | 11.16 | 11.19 | 11.20`; in the web track `11.25 | 11.27 | 11.31 | 11.32 | 11.33`, then `11.26 | 11.28 | 11.29 | 11.30`.
- **Critical path:** 11.1 and 11.3 → 11.4 → 11.5 → 11.8 → 11.11 → 11.13 → 11.15 → 11.17 → 11.18 → 11.32 → 11.35 → 11.36.
- **Phase 12, 13 and 14** depend on the backend track. Whether they may start before the web track ends is the owner's call.

### Known gap between the tracks

From 11.4 on, the API returns `requires_payment_method` where the old dashboard expects `pending`. Lists, details and creation keep working, but the badge shows the raw status and the Authorize and Capture buttons stay disabled. A payment is confirmed through the API until 11.25 to 11.27 land. Nothing crashes, because the page falls back to the raw value. See Q6.

### Shared files

| File                                                | Edited by                                | Rule that keeps merges clean                                                                                                |
| --------------------------------------------------- | ---------------------------------------- | --------------------------------------------------------------------------------------------------------------------------- |
| `libs/contracts/http/payments.openapi.yaml`         | 11.1, 11.34 (11.15 removes `/authorize`) | 11.1 ships every phase 11 operation at once                                                                                 |
| `libs/payments/infra/pgstore/migrations/`           | 11.3, 11.4                               | The phase owns `0012` and `0013`. If another PR takes a number first, renumber before merging                               |
| `libs/payments/infra/httpapi/handlers.go`           | every route task                         | One new file per resource (`settings_handlers.go`, `refund_handlers.go`, ...). `handlers.go` gains only the `Routes()` line |
| `apps/api/cmd/api/main.go`                          | 11.10                                    | 11.10 moves the payments wiring to `cmd/api/payments.go`; later tasks edit only that file                                   |
| `apps/api/internal/httpapi/cross_tenant_test.go`    | every tenant route                       | One map entry per route; new probes go to `cross_tenant_payments_test.go`, created by 11.10. Phase 09 edits the same map    |
| `AGENTS.md` (payments section), `README.md`         | tasks that change a documented rule      | Phase 09 edits the identity section, so conflicts are trivial                                                               |
| `apps/web/messages/{en,pt,es}.json`, `nav-items.ts` | every web task                           | One namespace per task, as phase 09 does                                                                                    |

---

## 3. Design decisions

11.1 records D1 in `docs/adr/0008-change-payments-v1-in-place.md`. 11.13 records D2 to D4 in `docs/adr/0009-acquirer-attempts-and-crash-recovery.md`.

**D1. Expand, move, clean up.** The v1 contract changes in place (to-be O1), for HTTP and for the event payloads. The status enum first holds old and new values (11.1), the data and code move (11.4), and the old values leave after the web stops using them (11.34).

**D2. Confirm commits the risk decision before it calls the acquirer.** Three short transactions, with no transaction open across a remote call:

1. `processing`, version + 1, event `confirmed`.
2. Risk snapshot, event `risk_assessed`, and either a `pending` authorize attempt (APPROVE, REVIEW) or the final `failed / fraud_rejected` (REJECT).
3. The result: status, attempts, review, events and outbox.

The spec describes 1 and 3. Transaction 2 is an addition, and it is needed: after a crash, phase 12 asks the acquirer "was this authorized?". Without the stored decision it could not tell an APPROVE from a REVIEW, and would capture a payment that must be reviewed.

**D3. One acquirer operation at a time per intent.** Every call has a `payment_attempts` row, committed before the call. The attempt id is the acquirer idempotency key. A partial unique index allows one `pending` or `unknown` attempt per intent, so capture, cancel, review and refund exclude each other.

| Acquirer answer                                        | Attempt     | Next try                                       |
| ------------------------------------------------------ | ----------- | ---------------------------------------------- |
| Approved                                               | `succeeded` | none                                           |
| Declined, or never processed (connection refused, 4xx) | `failed`    | a new attempt id                               |
| Timeout, 5xx, connection lost after sending            | `unknown`   | the **same** attempt id, so nothing runs twice |

- A request that finds an open attempt of the same kind takes it over once its claim is older than 60 s (`AttemptLease`); before that, or for another kind, it answers 409 `operation_in_progress`.
- The automatic capture inside confirm runs before transaction 3, so its attempt id is derived: `uuid.NewSHA1(authorizeAttemptID, "capture")`. Phase 12 can compute the same id after a crash.

**D4. Work that started does not stop when the client leaves.** After the first commit, use cases run on `context.WithoutCancel` with a 25 s budget (`operationBudget`), below the 30 s request timeout (`router.go:21`). The worst case is 0.3 s of risk plus two acquirer calls, so the HTTP acquirer timeout drops from 10 s to 8 s.

**D5. Who is the actor.** The caller for `created`, `confirmed`, `authorized`, `captured`, `canceled`, refunds and reviews. `system / risk-engine` for `risk_assessed`, `review_opened` and a `fraud_rejected` failure. An event row is a transition when `from_status` and `to_status` differ. A merchant never sees the id of a `platform_user`.

**D6. Payments does not read identity tables.** Names for the timeline come through an `ActorDirectory` port that `apps/api` implements over identity. The platform metrics return merchant ids, and the console joins the names.

**D7. A platform reviewer writes as `iris_app`.** `iris_platform` is read-only. The use case finds the review's merchant through the platform pool, then runs the same tenant-scoped code as the merchant route.

### Interfaces shared by the tasks

```go
// libs/payments/application (11.7)
type Acquirer interface {
	Authorize(ctx context.Context, in AuthorizeInput) (AcquirerResult, error)
	Capture(ctx context.Context, in CaptureInput) (AcquirerResult, error)
	Void(ctx context.Context, in VoidInput) (AcquirerResult, error)
	Refund(ctx context.Context, in RefundInput) (AcquirerResult, error)
	Lookup(ctx context.Context, in LookupInput) (LookupResult, error)
}

var (
	ErrAcquirerUnavailable    = errors.New("acquirer unavailable")     // surely not processed
	ErrAcquirerOutcomeUnknown = errors.New("acquirer outcome unknown") // may have been processed
)

// libs/payments/application (11.8): one transaction, conditional on Intent.Version.
type Change struct {
	Intent   domain.PaymentIntent
	Events   []domain.IntentEvent
	Attempts []domain.PaymentAttempt // inserted, or settled when the id exists
	Review   *domain.Review
	Refund   *domain.Refund
	Outbox   []OutboxMessage
}

type PaymentIntentRepo interface {
	Create(ctx context.Context, c Change) error
	Save(ctx context.Context, c Change) (domain.PaymentIntent, error) // returns the new version
	GetByID(ctx context.Context, merchantID, id uuid.UUID) (domain.PaymentIntent, error)
	ListByMerchant(ctx context.Context, merchantID uuid.UUID, f ListFilter) ([]domain.PaymentIntent, error)
}

type AttemptStore interface {
	OpenAttempt(ctx context.Context, merchantID, intentID uuid.UUID) (*domain.PaymentAttempt, error)
	// Resume claims a stale open attempt; exactly one caller gets true.
	Resume(ctx context.Context, merchantID, attemptID uuid.UUID, now, staleBefore time.Time) (bool, error)
}
```

### Error codes

| Status | Code                        | When                                                                       |
| ------ | --------------------------- | -------------------------------------------------------------------------- |
| 400    | `validation`                | invalid body, amount, setting or missing rejection note                    |
| 403    | `insufficient_scope`        | missing permission, or an API key on the review route                      |
| 403    | `review_not_allowed`        | a merchant user resolves a review in `platform` mode                       |
| 404    | `payment_intent_not_found`  | missing, other merchant, or a `merchant` mode review on the platform route |
| 409    | `invalid_status_transition` | the status does not allow the action, including a second confirm           |
| 409    | `concurrent_update`         | lost the version race                                                      |
| 409    | `operation_in_progress`     | another acquirer operation is open                                         |
| 409    | `review_already_resolved`   | second resolution                                                          |
| 409    | `review_expired`            | approval after `due_at`                                                    |
| 409    | `authorization_expired`     | capture after `expires_at`                                                 |
| 409    | `refund_exceeds_captured`   | refund above what is left                                                  |
| 502    | `acquirer_unavailable`      | capture, void or refund did not succeed; the intent stays where it was     |

---

## 4. Backend tasks

In every task, write the listed tests first and see them fail. Paths are relative to `libs/payments/` unless they start with `apps/`, `libs/`, `infra/` or `docs/`.

### 11.1. ADR 0008 and HTTP contract, additive

- **Goal:** the contract of the whole phase, without breaking today's consumers.
- **Labels:** `contracts`, `docs`. **Parallel with:** 11.3, 11.6, 11.7, 11.9.
- **Files:** `docs/adr/0008-change-payments-v1-in-place.md`, `libs/contracts/http/payments.openapi.yaml`, `libs/contracts/generated/**`, `docs/specs/README.md` (status).
- **Steps:**
  1. Write the ADR first: why v1 changes in place, for HTTP and events, and the three steps of D1.
  2. `PaymentIntentStatus` holds the seven new values plus the deprecated `pending`, `authorized`, `captured` and `refunded`.
  3. Add the operations: `confirm` (`card_token` required), `cancel`, `review` (`decision`, `note`), `refunds`, `events`, `GET` and `PUT /v1/payment-settings`, `GET /v1/platform/reviews`, `POST /v1/platform/reviews/{payment_intent_id}`, `GET /v1/platform/metrics`, and the `status` filter on the list.
  4. On create, `card_token` becomes optional and deprecated, and `capture_method` is added. The intent gains `capture_method`, `review_mode`, `amount_captured`, `amount_refunded`, `failure_code`, `cancellation_reason`, `expires_at`, `canceled_at`, `risk` and `review`, all optional.
  5. Check that `apps/api` still compiles: new enums can rename generated Go constants.
- **Tests:** `CON1` `make gen-contracts-check`, `make -C apps/api build` and `make -C apps/web typecheck` pass with no web change.

### 11.2. Event contracts and Kafka topics

- **Goal:** the topics of to-be section 7.1 that payments produces, provisioned before any code publishes them.
- **Labels:** `contracts`, `messaging`, `infra`.
- **Files:** `libs/contracts/events/asyncapi.yaml`, `libs/contracts/events/schemas/payments/*.json`, `infra/docker/kafka/topics.txt`.
- **Steps:**
  1. Add `review_required`, `review_resolved`, `canceled` and `payments.refund.succeeded` (all `.v1`), with 3 partitions each.
  2. Every payments payload gains required `actor_type` and `actor_id` and optional `request_id`. `failure_code` lists the four codes of to-be section 6.1. The `created` status becomes `requires_payment_method`.
  3. Document the key as `payment_intent_id`.
- **Tests:** `EVT1` a Go test compares the payments channels of `asyncapi.yaml` with `topics.txt`: a channel without a topic line fails.

### 11.3. Migration `0012`: columns, tables, RLS, outbox order

- **Goal:** the schema of to-be section 8.2 that this phase needs. The current code keeps running on it.
- **Labels:** `payments`, `security`. **Parallel with:** 11.1, 11.6, 11.7, 11.9.
- **Files:** `infra/pgstore/migrations/0012_payment_lifecycle_tables.sql`, `migrations_test.go`, `pgstore.go` (relay order), `pgstore_integration_test.go`, `apps/api/cmd/migrate/roles_integration_test.go`, `.github/workflows/ci.yml` (new RLS test names).
- **Steps:**
  1. `payment_intents`: add `capture_method` (default `manual`: every existing row was captured by hand), `review_mode` (default `merchant`, so an old intent can still be confirmed), `card_fingerprint`, the `risk_*` columns, `acquirer_ref`, `cancellation_reason`, `amount_captured`, `amount_refunded`, `updated_at`, `canceled_at` and `expires_at`. Allow a null `card_token`. Widen the status check to old and new values. Drop the FK to `merchants` (to-be O4).
  2. Checks: `0 <= amount_refunded <= amount_captured <= amount_cents`; `cancellation_reason` only when `canceled`.
  3. Create `payment_settings`, `payment_attempts` (plus `claimed_at`), `refunds`, `reviews` and `payment_intent_events`. Add a unique key on `payment_intents (merchant_id, id)` and make the children reference it, so a child row cannot point to another merchant's intent. No FK into identity tables.
  4. Partial unique index on `payment_attempts (payment_intent_id) WHERE status IN ('pending','unknown')` (D3).
  5. Enable and **force** RLS on the five tables with the `0005` predicate.
  6. Revoke `UPDATE` and `DELETE` on `payment_intent_events` with the `DO` block of `0009_identity_audit_events.sql:49-63`. A bare `REVOKE` fails in the `go-libs` CI job, which has no roles.
  7. Add `seq BIGINT GENERATED ALWAYS AS IDENTITY` to `outbox_messages`; the relay orders by `created_at, seq`.
  8. Leave `client_secret_hash` and `checkout_session_id` to phase 15, `card_brand` and `card_last4` to phase 14.
- **Tests:** `MIG1` applies on an empty database and on one at `0011` with rows. `MIG2` RLS on the five tables: no merchant sees nothing, another merchant sees nothing, `WITH CHECK` refuses a foreign `merchant_id`. `MIG3` `payment_intent_events` is append-only for `iris_app` and `iris_worker`, and `iris_platform` only reads. `MIG4` a second open attempt on one intent fails. `OUT1` two rows of one transaction come out of `PullUnpublished` in insertion order.

### 11.4. Migration `0013`: status rename and data

- **Goal:** rows and code speak the new statuses. `/authorize` and `/capture` still work.
- **Labels:** `payments`. **Depends on:** 11.1, 11.3.
- **Files:** `infra/pgstore/migrations/0013_payment_intent_statuses.sql`, `domain/payment_intent.go`, `infra/pgstore/pgstore.go`, `apps/api/cmd/migrate/payments_data_integration_test.go` (new), existing tests, `AGENTS.md`.
- **Steps:**
  1. In one transaction: `NO FORCE ROW LEVEL SECURITY`, update, narrow the status check, `FORCE ROW LEVEL SECURITY`. **Without the first statement the update matches zero rows and reports success**, because the migrator is subject to forced RLS.
  2. `pending → requires_payment_method`, `authorized → requires_capture`, `captured → succeeded`; `failed` and `canceled` stay. A `refunded` row has no mapping and no code path creates one, so the new check makes the migration fail loudly.
  3. Backfill `acquirer_ref` from the `payments.payment_intent.authorized.v1` rows of `outbox_messages`, `amount_captured = amount_cents` for `succeeded`, and `expires_at = authorized_at + 168 h` for `requires_capture`.
  4. Rename the Go constants. The repository starts writing `acquirer_ref` (closes D5) and `amount_captured`, so no later row lacks them.
  5. Do not invent history for old rows: the actor is unknown.
- **Tests:** `MIG5` runs **as `iris_migrator`** on rows in the four old shapes from two merchants, and checks each status, `acquirer_ref` and amount. A superuser run hides the RLS problem, so `libs/payments` alone does not prove this. `MIG6` RLS is forced again afterwards. `MIG7` a `refunded` row stops the migration and nothing changes.

### 11.5. Domain: intent state machine

- **Goal:** the aggregate owns every transition of to-be section 6.1.
- **Labels:** `payments`, `core`. **Depends on:** 11.4.
- **Files:** `domain/payment_intent.go`, `domain/transitions.go`, `domain/risk_snapshot.go` (moved from `application/risk_assessor.go`), `domain/intent_event.go`, `domain/errors.go`, tests; `application/{authorize_payment,capture_payment}.go` and `infra/riskclient` adapt.
- **Steps:**
  1. Methods: `Confirm`, `ApplyRisk`, `MarkAuthorized`, `RequireCapture`, `MarkCaptured`, `HoldForReview`, `ResolveReview`, `Cancel`, `Fail`, `AddRefund`. Each returns its events or a typed error and changes nothing on error.
  2. Codes: `fraud_rejected`, `card_declined`, `insufficient_funds`, `acquirer_unavailable`; the five cancellation reasons of to-be section 6.1.
  3. `MarkCaptured` refuses a time at or after `expires_at`. `AddRefund` checks `amount <= amount_captured - amount_refunded` by subtraction, so it cannot overflow, and refuses another currency.
  4. Until 11.15, the authorize use case calls `Confirm`, `MarkAuthorized` and `RequireCapture` in memory and saves once. No second state machine exists.
- **Tests:** `DOM1` a table of every status × every method, 7 × 10, with the expected status or error. `DOM2` an error leaves the intent unchanged. `DOM3` each transition returns exactly one event with the right `from` and `to`. `DOM4` refunds: exact remainder, one cent over, zero, negative, `math.MaxInt64`, other currency.

### 11.6. Domain: settings, review, refund, attempt

- **Goal:** the smaller entities, with their rules.
- **Labels:** `payments`, `core`. **Parallel with:** 11.1, 11.3, 11.7, 11.9.
- **Files:** `domain/{payment_settings,review,refund,payment_attempt}.go` and tests.
- **Steps:**
  1. `DefaultPaymentSettings(merchantID)`: `automatic`, 168 h, `merchant`, 72 h. TTL is 1 to 168 h; the review timeout is 1 h to TTL - 1 h.
  2. `Review.Resolve(decision, actor, note, now)`: once only; a note of 1 to 500 characters is required to reject; approving at or after `due_at` is refused, rejecting is not.
  3. `PaymentAttempt`: `pending → succeeded | failed | unknown`, `unknown → succeeded | failed`. `AutomaticCaptureAttemptID(authorizeAttemptID)` (D3).
- **Tests:** `SET1` limits at 1, 2, 168 and 169 h, and timeout equal to the TTL. `REV1` resolve twice, approve at `due_at`, reject without a note. `ATT1` transitions; the derived id is stable and differs from its source.

### 11.7. Acquirer port, fake by magic token, HTTP adapter

- **Goal:** five operations with the same contract in both adapters.
- **Labels:** `payments`, `infra`. **Parallel with:** 11.1, 11.3, 11.6, 11.9.
- **Files:** `application/acquirer.go` (from `ports.go`), `infra/acquirer/{fake,http,contract_test}.go`, `testfixtures/tokens.go`.
- **Steps:**
  1. The fake decides by token: `tok_test_declined` → `card_declined`, `tok_test_insufficient_funds` → `insufficient_funds`, `tok_test_timeout` → `ErrAcquirerOutcomeUnknown` at once, any other token → approved.
  2. Capture, void and refund on the fake accept any `acquirer_ref`: its memory is lost on restart, and an intent authorized before a restart must still be capturable.
  3. `LookupInput` carries the attempt id, kind and card token, so the fake can answer without memory. The phase 12 worker is another process and would not see the API's memory.
  4. The HTTP adapter maps connection refused and 4xx (except 408, 409 and 429) to `ErrAcquirerUnavailable`, everything else to `ErrAcquirerOutcomeUnknown`.
  5. `ErrAcquirerHTTP` stops carrying the response body: `mapError` logs the error, and a processor may echo card data.
- **Tests:** `ACQ1` a contract suite on both adapters: same key, same result, for every operation. `ACQ2` one case per magic token. `ACQ3` the mapping of each failure. `ACQ4` no error text contains the body, the bearer token or the card token.

### 11.8. Repository: save a whole change in one transaction

- **Goal:** `Change`, `Save` and `AttemptStore` of Section 3.
- **Labels:** `payments`. **Depends on:** 11.3, 11.5, 11.6.
- **Files:** `application/ports.go`, `infra/pgstore/{pgstore,intent_change,attempts,reviews,refunds}.go`, integration tests.
- **Steps:**
  1. Order inside the transaction: the conditional intent update first (it takes the row lock), then attempts, review, refund, events, outbox. Nothing is written when the update matches no row.
  2. `Save` returns the intent with its new version, because confirm saves three times.
  3. The open-attempt index violation becomes `domain.ErrOperationInProgress`. A review update is conditional on `status = 'open'`.
  4. `CreateWithOutbox` and `UpdateWithOutbox` are replaced, and the existing use cases move to `Change`.
- **Tests:** `REP1` a failure at each step leaves no row in any table. `REP2` a stale version writes nothing. `REP3` two concurrent `Resume` calls: one `true`. `REP4` every method runs as `iris_app` and returns not found for another merchant.

### 11.9. Idempotency scope per resource

- **Goal:** the same key on two intents is two requests.
- **Labels:** `payments`, `api`. **Parallel with:** everything in wave A.
- **Files:** `infra/idempotency/{middleware,middleware_test}.go`.
- **Steps:**
  1. Add `MiddlewareFor(store Store, scope func(*http.Request) string)`; `Middleware(store, scope)` calls it with a constant.
  2. Why: the scope is fixed and the hash covers only the body. With `create_refund` as the scope, a 1000-cent refund on intent B with the key used on intent A would replay A's response and refund nothing.
- **Tests:** `IDM1` same key and body on two resource ids runs the handler twice; on one id it replays.

### 11.10. Payment settings API

- **Goal:** `GET` and `PUT /v1/payment-settings`.
- **Labels:** `payments`, `api`. **Depends on:** 11.1, 11.3, 11.6. **Question:** Q7.
- **Files:** `application/{get,update}_payment_settings.go`, `infra/pgstore/settings.go`, `infra/httpapi/settings_handlers.go`, `apps/api/cmd/api/payments.go` (new), `apps/api/internal/httpapi/cross_tenant_payments_test.go` (new), `AGENTS.md`.
- **Steps:**
  1. A merchant without a row gets the defaults, and `GET` writes nothing.
  2. `GET` needs `payments.read`, `PUT` needs `settings.write`. Both set `AllowPendingMerchant`: spec 08 keeps settings open to a pending merchant. They are the first payments routes to do so, so `AGENTS.md` changes.
  3. `PUT` replaces all four fields and writes a `payment_settings.updated` audit event in the same transaction. The payments store takes an append function that `apps/api` builds from identity's `AuditEventsRepo.Append`. Lock order: settings row, then audit chain.
- **Tests:** `SET2` defaults without a row; `PUT` then `GET`; an invalid pair changes nothing. `SET3` every role and key kind: only owner and admin write. `SET4` a pending merchant may read and write, a suspended one may not. `SET5` a failed audit append rolls the setting back. `XT1` cross-tenant cases.

### 11.11. Create: settings snapshot, actor, event envelope

- **Goal:** a new intent copies its rules, and every message has its final shape.
- **Labels:** `payments`, `messaging`. **Depends on:** 11.2, 11.8, 11.10.
- **Files:** `application/{create_payment_intent,outbox_message,authorize_payment,capture_payment}.go`, `domain/events.go`, `infra/httpapi/handlers.go`, tests, `AGENTS.md`.
- **Steps:**
  1. Copy `review_mode` and `capture_method` (or the per-intent override) from the settings at creation. TTL and review timeout are read at confirm.
  2. Every use case takes an `actor.Actor`, from `Principal.Actor()`. Creation writes a `created` event row.
  3. One message builder: key `payment_intent_id`, payload with `actor_type`, `actor_id` and `request_id`. It replaces the three copies in the use cases.
  4. `card_token` is optional on create.
- **Tests:** `CRE1` changing the settings later does not change an existing intent. `CRE2` override beats setting; unknown value answers 400. `EVT2` each Go payload has exactly the properties of its JSON Schema. `EVT3` the key is the intent id for every topic.

### 11.12. Risk wiring: config, fingerprint, test scenarios

- **Goal:** `apps/api` can call anti-fraud.
- **Labels:** `payments`, `antifraud`, `api`. **Depends on:** 11.5. **Question:** Q3.
- **Files:** `apps/api/internal/config/config.go` and tests, `apps/api/.env.example`, `apps/api/cmd/api/payments.go`, `application/card_risk.go` and tests.
- **Steps:**
  1. `ANTI_FRAUD_INTERNAL_URL` (default `http://127.0.0.1:13002`) and `FRAUD_SERVICE_TOKEN` (default: the local Compose placeholder, as the database URLs do; a `SecretString`). Log a warning when the token is the default. An empty value fails startup.
  2. `TestScenarioFor(token)`: `tok_test_blocked` → `blocked`, `tok_test_review` → `review`, else none.
  3. `CardFingerprint(merchantID, intentID, token)`: a SHA-256 of merchant and token. For the `tok_test_*` tokens it also includes the intent id. Everyone shares those tokens and anti-fraud counts attempts per fingerprint, so after six confirms in 24 h the VELOCITY rule scores 35 and `tok_test_approved` would end in review. `card_brand` is `unknown` until phase 14.
- **Tests:** `CFG1` defaults, empty values, redaction in every log format. `RSK1` scenario per token. `RSK2` two intents with one magic token differ, two with one ordinary token match, and two merchants never match.

### 11.13. Confirm use case

- **Goal:** the flow of D2, tested with fakes. No route yet.
- **Labels:** `payments`, `core`. **Depends on:** 11.7, 11.11, 11.12.
- **Files:** `application/confirm_payment_intent.go`, `application/acquirer_operation.go`, tests, `docs/adr/0009-acquirer-attempts-and-crash-recovery.md`.
- **Outcomes:**

  | Risk      | Acquirer                          | Final state                                                                       |
  | --------- | --------------------------------- | --------------------------------------------------------------------------------- |
  | REJECT    | not called                        | `failed / fraud_rejected`, no attempt                                             |
  | any other | declined                          | `failed`, with the acquirer's code                                                |
  | any other | surely not processed              | `failed / acquirer_unavailable`                                                   |
  | any other | outcome unknown                   | stays `processing`, attempt `unknown`, no outbox row                              |
  | REVIEW    | authorized                        | `requires_review`, review with `due_at`, no capture                               |
  | APPROVE   | authorized, manual                | `requires_capture`                                                                |
  | APPROVE   | authorized, automatic, captured   | `succeeded`, two attempts, outbox `authorized` then `captured`                    |
  | APPROVE   | authorized, capture not confirmed | `requires_capture`, capture attempt `failed` or `unknown`, event `capture_failed` |

- **Steps:**
  1. Any status except `requires_payment_method` answers `ErrInvalidStatusTransition`. The client reads the result with `GET`.
  2. Run on the detached context of D4 after the first commit.
  3. When the last transaction fails, the intent stays `processing` for phase 12, and the log carries the intent and attempt ids only.
- **Tests:** `CNF1` one case per row above, checking statuses, attempts, events, actors and outbox order. `CNF2` risk unavailable gives `requires_review` with `RISK_UNAVAILABLE`. `CNF3` the acquirer fake sees the risk decision already committed. `CNF4` canceling the request after step 1 still reaches a final state. `CNF5` a fake that fails each transaction in turn never allows a second authorization. `CNF6` no transaction is open during the risk and acquirer calls.

### 11.14. Capture through the acquirer

- **Goal:** manual capture charges the held amount, once.
- **Labels:** `payments`. **Depends on:** 11.7, 11.11.
- **Files:** `application/capture_payment.go`, `application/acquirer_operation.go` (shared with 11.13; whichever merges second rebases), `infra/httpapi/handlers.go`, tests, `AGENTS.md`.
- **Steps:**
  1. Begin (attempt `pending`, version + 1), call, settle: the helper that cancel, review and refund reuse.
  2. On `succeeded` it stays a no-op that answers 200.
  3. An intent without `acquirer_ref` (an old row the backfill could not match) answers 409 `invalid_status_transition` and never calls the acquirer.
- **Tests:** `CAP1` capture twice in a row and 20 at once: one acquirer capture. `CAP2` unknown outcome, then retry after the lease: same attempt id. `CAP3` declined, then retry: new id. `CAP4` after `expires_at`. `CAP5` missing `acquirer_ref`.

### 11.15. Confirm route; `/authorize` removed

- **Goal:** the API switches to the new lifecycle.
- **Labels:** `api`, `payments`. **Depends on:** 11.13, 11.14. **Question:** Q1.
- **Files:** `infra/httpapi/{handlers,confirm_handlers}.go`, `application/authorize_payment.go` (deleted with its tests), `apps/api/cmd/api/payments.go`, `payments.openapi.yaml` (`/authorize` removed), `apps/api/tests/payment-intents.http`, `AGENTS.md`, integration tests.
- **Steps:**
  1. `POST /v1/payment-intents/{id}/confirm` with `Merchant("payments.write")`. Every business outcome answers 200 with the intent, including `failed` and `processing`.
  2. Limit the body to 64 KiB, and never echo `card_token` in an error.
  3. Remove the route, its spec, its probe and its use case in this PR.
- **Tests:** `API1` 401, 403 (viewer, publishable key, pending merchant, platform token), 404 and 400. `API2` against Postgres, 20 concurrent confirms: one authorization, one 200, 19 answers 409. `API3` `/authorize` answers 404. `XT2` cross-tenant case.

### 11.16. Cancel

- **Goal:** `POST /v1/payment-intents/{id}/cancel`.
- **Labels:** `payments`, `api`. **Depends on:** 11.14.
- **Files:** `application/cancel_payment_intent.go`, `infra/httpapi/cancel_handlers.go`, tests, `AGENTS.md`.
- **Steps:**
  1. From `requires_payment_method`: no acquirer call. From `requires_capture`: void first, then `canceled / requested`. A failed void answers 502 and keeps the status.
  2. Canceling twice is a 200 no-op. `requires_review` answers 409: the state diagram leaves it only through the review.
  3. Permission `payments.cancel`.
- **Tests:** `CAN1` each status. `CAN2` void declined and unknown. `CAN3` cancel racing capture: one acquirer operation, one final state. `CAN4` cancel racing confirm. `API4` roles. `XT3`.

### 11.17. Review by the merchant

- **Goal:** `POST /v1/payment-intents/{id}/review` for `review_mode = merchant`.
- **Labels:** `payments`, `api`, `security`. **Depends on:** 11.15, 11.16. **Question:** Q2.
- **Files:** `application/resolve_review.go`, `infra/httpapi/review_handlers.go`, tests, `AGENTS.md`.
- **Steps:**
  1. The mode comes from the review row, not from the current settings.
  2. Approve, automatic: capture, then `succeeded`; when the capture is not confirmed, the review is approved and the intent goes to `requires_capture`. Approve, manual: `requires_capture`, no call. Reject: void, then `canceled / review_rejected`; a failed void keeps the review open and answers 502.
  3. Outbox: `review_resolved`, then `captured` or `canceled`.
  4. Permission `reviews.resolve`, users only.
- **Tests:** `REV2` each branch, with actor and note. `REV3` approve racing reject: one resolution, one acquirer operation. `REV4` a mode change after the review opened does not move it. `REV5` `risk_analyst` 200; `viewer` and API keys 403; `platform` mode 403 `review_not_allowed`. `XT4`.

### 11.18. Review by the platform

- **Goal:** `GET /v1/platform/reviews` and `POST /v1/platform/reviews/{payment_intent_id}`.
- **Labels:** `payments`, `api`, `security`. **Depends on:** 11.17.
- **Files:** `application/{list_platform_reviews,resolve_platform_review}.go`, `infra/pgstore/platform_reviews.go`, `infra/httpapi/platform_handlers.go`, `apps/api/cmd/api/payments.go`, tests.
- **Steps:**
  1. Both routes are `ScopePlatform` with `Platform("reviews.resolve")`.
  2. The list reads open `platform` mode reviews through the `iris_platform` pool, ordered by `due_at`, with a cursor and a limit of 1 to 100, like `/v1/platform/merchants`.
  3. Resolve as in D7. A `merchant` mode review answers 404.
- **Tests:** `PLT1` the queue spans two merchants and hides `merchant` mode. `PLT2` the write runs as `iris_app`, and the event records `platform_user`. `PLT3` dashboard token 403 `wrong_audience`, API key 403 `insufficient_scope`. `PLT4` a `merchant` mode review answers 404 and nothing changes.

### 11.19. Refunds

- **Goal:** `POST /v1/payment-intents/{id}/refunds`, partial or full.
- **Labels:** `payments`, `api`. **Depends on:** 11.9, 11.14. **Question:** Q4.
- **Files:** `application/refund_payment.go`, `infra/httpapi/refund_handlers.go`, wiring, tests, `AGENTS.md`.
- **Steps:**
  1. `Idempotency-Key` is required, with scope `create_refund:<intent id>` (11.9). No `amount` means everything that is left.
  2. An unknown outcome answers **201 with a `pending` refund**, not 502. A non-2xx answer would release the key, and the retry would create a second refund for money that may already have left.
  3. A `pending` refund keeps its attempt open, so the next refund answers 409 `operation_in_progress` and the sum cannot pass the captured amount.
  4. `amount_refunded` changes only when the refund succeeds. A decline stores a `failed` refund and answers 201. Success writes `payments.refund.succeeded.v1`.
- **Tests:** `RFD1` partial refunds up to the exact total, then one cent more. `RFD2` two concurrent refunds of 60% each: one succeeds. `RFD3` the same key replays; the same key on another intent does not. `RFD4` unknown outcome and retry with the same key: one acquirer refund. `RFD5` every status but `succeeded` answers 409. `API5` roles. `XT5`.

### 11.20. History route and actor names

- **Goal:** `GET /v1/payment-intents/{id}/events`.
- **Labels:** `payments`, `identity`, `api`. **Depends on:** 11.11.
- **Files:** `application/{list_intent_events,actor_directory}.go`, `infra/pgstore/events.go`, `infra/httpapi/event_handlers.go`, `apps/api/cmd/api/actor_directory.go`, `libs/identity/infra/pgstore/actor_names.go`, tests.
- **Steps:**
  1. Return the events oldest first, with `actor { type, id, display_name }`.
  2. The identity query takes the merchant id. It finds users through memberships, including removed ones, and API keys, including revoked ones. A viewer cannot call `/v1/members` or `/v1/api-keys`, so the web app could not resolve names itself.
  3. A `platform_user` is returned without id or name. A failed name lookup returns the events without names.
- **Tests:** `HIS1` order and shape. `HIS2` removed member and revoked key keep their names. `HIS3` an actor id of another merchant gets no name. `HIS4` a platform reviewer's id never appears. `XT6`.

### 11.21. Read side: status filter, risk and review in the response

- **Goal:** what the list, the detail and the review queue show.
- **Labels:** `payments`, `api`. **Depends on:** 11.8.
- **Files:** `infra/pgstore/pgstore.go`, `infra/httpapi/{handlers,mapping}.go`, tests.
- **Steps:**
  1. `status` may repeat. An unknown value answers 400, not an empty list.
  2. Map the new fields, including `risk` and `review`. Load reviews in the same query, not one per row.
- **Tests:** `LST1` one, several and unknown statuses. `LST2` a 200-row list makes one query. `LST3` the filter never crosses tenants.

### 11.22. Platform metrics

- **Goal:** `GET /v1/platform/metrics`.
- **Labels:** `payments`, `api`. **Depends on:** 11.8. **Question:** Q5.
- **Files:** `application/platform_metrics.go`, `infra/pgstore/platform_metrics.go`, `infra/httpapi/platform_metrics_handlers.go`, tests.
- **Steps:**
  1. Per merchant, for intents created in the last 30 days: `confirmed_count`, `approved_count`, `fraud_rejected_count`, `open_reviews` and `volume[]` with one captured total per currency. Never add two currencies.
  2. The API returns integers; the console computes the rates. `Platform("metrics.read")`, through the `iris_platform` pool.
- **Tests:** `MET1` counts over a known data set with two merchants and two currencies. `MET2` a merchant without payments has zeros and no division. `MET3` audiences.

### 11.23. Backend verification and docs

- **Goal:** acceptance criteria 1 to 8 proven against the real stack.
- **Labels:** `docs`, `api`. **Depends on:** 11.1 to 11.22.
- **Files:** `README.md`, `apps/api/README.md`, `apps/api/tests/*.http`, `docs/architecture.md`, `docs/security.md`, `AGENTS.md` (final pass).
- **Steps:**
  1. With `make up` and `FRAUD_TEST_HOOKS=true`, confirm each magic token through the `.http` files and compare with Section 6.
  2. Stop the `anti-fraud` container and confirm again: `requires_review / RISK_UNAVAILABLE`.
  3. Check in Kafka that `authorized` precedes `captured` for one key.

---

## 5. Web tasks

Web paths are relative to `apps/web/`. These tasks use what phase 09 delivers: `runMerchantAction`, the dialog, `nav-items.ts` (09.8), `requirePlatformClient` and `runPlatformAction` (09.10). Mutations are Server Actions, controls follow the `permissions` of `/v1/me`, and errors are mapped by `code`.

### 11.24. SDK: payment lifecycle methods

- **Labels:** `web`, `contracts`. **Files:** `libs/sdk-web/src/{client,types,index}.ts`, `client.test.ts`.
- **Steps:** add `confirmPaymentIntent`, `cancelPaymentIntent`, `resolveReview`, `createRefund(id, input, idempotencyKey)`, `listPaymentIntentEvents`, `getPaymentSettings`, `updatePaymentSettings`, `listPlatformReviews`, `resolvePlatformReview`, `getPlatformMetrics`, and a `status` filter on `listPaymentIntents`. Keep `authorizePaymentIntent` until 11.25 removes its last caller.
- **Tests:** `SDK1` method, path, body and headers of each call.

### 11.25. Statuses, list filters; Authorize button gone

- **Labels:** `web`. **Files:** `src/lib/payment-status.ts` (new), `src/lib/format.ts`, `src/lib/queries/payment-intents.ts`, `dashboard/page.tsx`, `dashboard/payment-intents/{columns,payment-intents-table,row-actions,queries}`, `[id]/{page,intent-actions,actions}`, messages.
- **Steps:**
  1. One module owns the list of statuses, replacing the copies in `columns.tsx`, `[id]/page.tsx` and `dashboard/page.tsx`. Labels in three locales.
  2. The status filter goes to the API and stays in the URL. Remove Authorize everywhere, including the SDK method. The overview counts `succeeded` as captured.
- **Tests:** `WEB1` each status has a label in `en`, `pt` and `es` and a badge variant. `WEB2` an unknown status in the URL falls back to "all".

### 11.26. Detail: capture and cancel

- **Labels:** `web`. **Files:** `[id]/{intent-actions,actions}`, messages `payment_actions`.
- **Steps:** show Capture in `requires_capture` with `payments.capture`, and Cancel in `requires_payment_method` and `requires_capture` with `payments.cancel`, after a confirmation dialog. On 409, refresh and explain; on 502, say that nothing changed and offer a retry.
- **Tests:** `WEB3` visible actions per status and permission. `WEB4` 409 and 502 messages.

### 11.27. New intent from a test scenario

- **Labels:** `web`. **Question:** Q1. **Files:** `new/{new-intent-form,actions,page}`, `src/lib/test-scenarios.ts`, messages `payment_intents_new`.
- **Steps:**
  1. A select with the six tokens of to-be section 13 replaces the token input. The action accepts only those six values.
  2. The action creates, confirms and opens the detail page. The idempotency key belongs to the form instance, not to the click, so a double submit creates one intent.
  3. If confirm fails or times out, open the detail page anyway: the intent exists.
  4. Parse the amount as text into minor units, without floating point.
- **Tests:** `WEB5` amount parsing (`10`, `10,50`, `0.1`, three decimals, empty). `WEB6` double submit. `WEB7` a tampered scenario is refused.

### 11.28. Detail: timeline

- **Labels:** `web`. **Files:** `[id]/{timeline.tsx,page.tsx}`, messages `payment_timeline`.
- **Steps:** show event, time and actor: user name, key name, "Iris Gate risk team" for a platform user, or the job name. An old payment without events shows a short note.
- **Tests:** `WEB8` each actor type, a missing name, an unknown event type.

### 11.29. Detail: refunds

- **Labels:** `web`. **Files:** `[id]/refund-dialog.tsx`, `[id]/actions.ts`, messages `refunds`.
- **Steps:** a dialog with the remaining amount filled in and an optional reason. The idempotency key is created when the dialog opens and kept across retries. A `pending` refund is shown as in progress, not as an error.
- **Tests:** `WEB9` retry keeps the key; a new dialog has a new one. `WEB10` above the remainder, and a pending refund.

### 11.30. Merchant review queue

- **Labels:** `web`. **Files:** `dashboard/reviews/{page,review-actions,actions}`, `nav-items.ts`, messages `reviews`.
- **Steps:** list `requires_review` intents with score, reasons and time left. Approve and reject need `reviews.resolve`, and reject needs a note. In `platform` mode the page is read-only and says who decides.
- **Tests:** `WEB11` controls by mode and permission. `WEB12` reject without a note never calls the API. `WEB13` "already resolved" refreshes the queue.

### 11.31. Payment settings page

- **Labels:** `web`. **Files:** `dashboard/settings/payments/{page,form,actions}`, `nav-items.ts`, messages `payment_settings`.
- **Steps:** four fields, with the limits next to each. Read-only without `settings.write`. Say that changes apply to new payments only.
- **Tests:** `WEB14` limits, including a review timeout that is too long after lowering the TTL.

### 11.32. Console: review queue

- **Labels:** `web`, `security`. **Files:** `admin/(console)/reviews/{page,review-actions,actions}`, messages `admin_reviews`.
- **Steps:** the queue with merchant, amount, score, reasons and deadline, and approve and reject through `runPlatformAction`. Merchant names come from `GET /v1/platform/merchants`; show the id when a name is missing.
- **Tests:** `WEB15` paging, a missing name, 404 after someone else resolved it.

### 11.33. Console: metrics

- **Labels:** `web`. **Files:** `admin/(console)/metrics/page.tsx`, messages `admin_metrics`.
- **Steps:** one row per merchant with volume per currency, approval rate, fraud-reject rate and open reviews. A rate without confirmed payments shows a dash. A table with the current components: the visual refresh is phase 18.
- **Tests:** `WEB16` zero confirmed payments, two currencies.

### 11.34. Contract cleanup: old statuses and fields

- **Labels:** `contracts`, `api`. **Files:** `payments.openapi.yaml`, generated files, `infra/httpapi/handlers.go`, `AGENTS.md`.
- **Steps:** remove the four deprecated statuses and `card_token` from create. Stored idempotency responses keep their old body: a replay returns what was answered then, and deleting them would allow a duplicate payment.
- **Tests:** `CON2` codegen check, API build and web typecheck. `CON3` create with `card_token` answers 400.

### 11.35. Playwright: one happy path and one review path

- **Labels:** `web`, `ci`. **Files:** `e2e/{payment-happy-path,payment-review}.spec.ts` and the phase 09 fixtures.
- **Tests:** `E2E1` an owner creates a payment with the approved scenario, sees `succeeded` and a timeline with their name, and refunds part of it. `E2E2` the review scenario waits in the queue, a `viewer` sees no controls, and a `risk_analyst` approves it; then the same in `platform` mode, resolved in `/admin`.

### 11.36. Phase verification and docs

- **Labels:** `docs`. **Files:** `README.md`, `AGENTS.md`, `docs/specs/README.md` (status `done`), `docs/roadmap.md`, `docs/security.md`, this plan (usage table).

---

## 6. Pre-mortem

### 6.1 Top risks

It is three months from now and the phase failed. These are the likely reasons, worst first.

| #   | What went wrong                                                 | Why it is easy to miss                                                     | Mitigation                                                           | Test           |
| --- | --------------------------------------------------------------- | -------------------------------------------------------------------------- | -------------------------------------------------------------------- | -------------- |
| 1   | A customer was charged or refunded twice after a timeout        | A retry looks like a new operation                                         | D3: the attempt is stored first, and an unknown outcome keeps its id | `CAP2`, `RFD4` |
| 2   | A payment that needed review was captured during crash recovery | The decision lived only in memory                                          | D2: the decision is committed before the acquirer call               | `CNF3`, `CNF5` |
| 3   | The data migration changed no rows, and CI was green            | The migrator is subject to forced RLS; CI tests the library as a superuser | `NO FORCE` inside the transaction; test as `iris_migrator`           | `MIG5`, `MIG6` |
| 4   | All events stopped because one topic did not exist              | The relay publishes in batches and the broker does not create topics       | 11.2 lands before any producer                                       | `EVT1`         |
| 5   | `captured` was published before `authorized`                    | Rows of one transaction share `created_at`                                 | `seq` column                                                         | `OUT1`         |
| 6   | A refund on one payment replayed the answer of another          | The idempotency hash ignores the path                                      | 11.9                                                                 | `IDM1`, `RFD3` |
| 7   | Demo payments started going to review after six confirms        | Everyone shares the magic tokens, and velocity counts by fingerprint       | 11.12                                                                | `RSK2`         |
| 8   | Payments stayed in `processing` whenever a browser tab closed   | The request context cancels the last write                                 | D4                                                                   | `CNF4`         |
| 9   | Old authorized payments could not be captured                   | `acquirer_ref` was never stored                                            | Backfill from the outbox payload                                     | `MIG5`, `CAP5` |
| 10  | A merchant user approved a payment that Iris Gate had to decide | The settings changed after the review opened                               | The mode is read from the review row                                 | `REV4`, `REV5` |

### 6.2 State transitions, including repeats

| Entity       | Repeat or edge case                                                | Expected                                                          | Test           |
| ------------ | ------------------------------------------------------------------ | ----------------------------------------------------------------- | -------------- |
| **Intent**   | Every method on every status                                       | The transitions of to-be section 6.1 and nothing else             | `DOM1`         |
| **Confirm**  | Again on a `succeeded`, `failed` or `processing` intent            | 409, no risk call, no acquirer call                               | `CNF1`, `API2` |
| **Capture**  | Twice; after cancel; after `expires_at`                            | 200 no-op; 409; 409 `authorization_expired`                       | `CAP1`, `CAP4` |
| **Cancel**   | Twice; after capture; during review                                | 200 no-op; 409; 409                                               | `CAN1`         |
| **Review**   | Approve then reject; approve after `due_at`; reject after `due_at` | 409; 409 `review_expired`; allowed, because it releases the money | `REV1`, `REV3` |
| **Refund**   | Full, then one cent; after a failed refund; while one is pending   | 409; allowed; 409 `operation_in_progress`                         | `RFD1`, `RFD4` |
| **Settings** | Changed after creation; TTL lowered below the review timeout       | The intent keeps its copy; 400, nothing saved                     | `CRE1`, `SET2` |

### 6.3 Concurrency and lock order

| Race                                                      | Protection                                                                                       | Test           |
| --------------------------------------------------------- | ------------------------------------------------------------------------------------------------ | -------------- |
| Two confirms                                              | Conditional version update to `processing`. The loser never reaches risk or acquirer (closes D4) | `API2`         |
| Capture against cancel                                    | The open-attempt index: one gets the attempt, the other 409                                      | `CAN3`         |
| Approve against reject                                    | Open-attempt index, plus the review update conditional on `open`                                 | `REV3`         |
| Two refunds                                               | One open attempt; the limit is checked again on the locked row, and by a database check          | `RFD2`         |
| A slow request against the one that took over its attempt | Both send the same id; the version lets one settle, and the loser reloads                        | `CAP2`, `REP3` |
| Two settings updates                                      | The last one wins, both are audited                                                              | `SET5`         |

**Lock order in every transaction:** `payment_intents` row → attempts → review → refund → events → outbox. For settings: settings row → audit chain lock. No code path takes both groups.

### 6.4 Config defaults and flags, read from the code

| Setting                                          | Value today                        | Source                                        | Effect on this phase                                                                        |
| ------------------------------------------------ | ---------------------------------- | --------------------------------------------- | ------------------------------------------------------------------------------------------- |
| `ACQUIRER_URL`                                   | empty, selects the fake            | `config.go:291`, `main.go:75-81`              | Unchanged                                                                                   |
| Acquirer HTTP timeout                            | 10 s                               | `infra/acquirer/http.go:41`                   | 8 s (D4)                                                                                    |
| Request timeout                                  | 30 s                               | `router.go:21`                                | Must stay above `operationBudget`, 25 s                                                     |
| Shutdown timeout                                 | 10 s                               | `main.go:143`                                 | Shorter than one operation: a deploy can leave an intent `processing`. Phase 12 resolves it |
| Risk budget                                      | 300 ms, no retry                   | `riskclient/client.go:27`                     | Unchanged                                                                                   |
| `FRAUD_TEST_HOOKS`                               | `false` in code, `true` in Compose | `risk.config.ts:43`, `docker-compose.yml:189` | With `false`, `tok_test_blocked` and `tok_test_review` are approved. Go tests use a fake    |
| `idempotency.LeaseTTL`                           | 60 s                               | `middleware.go:56`                            | `AttemptLease` uses the same value                                                          |
| `RELAY_ENABLED`                                  | `true`                             | `config.go:293`                               | New topics must exist before 11.11 runs. Run `make up` after pulling 11.2                   |
| `ANTI_FRAUD_INTERNAL_URL`, `FRAUD_SERVICE_TOKEN` | not read by `apps/api`             | none                                          | Added in 11.12                                                                              |

### 6.5 Side effects before and after the commit

| Flow                    | Committed before the remote call          | Committed after                  | If the process dies in between                                             |
| ----------------------- | ----------------------------------------- | -------------------------------- | -------------------------------------------------------------------------- |
| Confirm                 | `processing`, decision, authorize attempt | Final state, events, outbox      | Stays `processing`; phase 12 asks the acquirer with the stored id          |
| Capture, cancel, review | Attempt `pending`                         | Final state, events, outbox      | The status did not change; the same request after 60 s resumes the attempt |
| Refund                  | Refund and attempt `pending`              | `amount_refunded`, event, outbox | The refund stays `pending` and blocks others. No job resolves it yet: Q4   |
| Kafka                   | Outbox row, same transaction as the state | Published by the relay           | Published again; consumers dedupe                                          |

### 6.6 Permissions and principals

`x` allowed, a number is the answer. Every cell is a case of `API1`, `API4`, `API5`, `SET3`, `REV5`, `PLT3` or `MET3`.

| Principal        | Read, history | Create, confirm | Capture  |  Cancel  |  Refund  | Review (`merchant`) | Review (`platform`) | Settings write | `/v1/platform/*` |
| ---------------- | :-----------: | :-------------: | :------: | :------: | :------: | :-----------------: | :-----------------: | :------------: | :--------------: |
| Anonymous        |      401      |       401       |   401    |   401    |   401    |         401         |         401         |      401       |       401        |
| Secret key       |       x       |        x        |    x     |    x     |    x     |      403 (Q2)       |         403         |      403       |       403        |
| Restricted key   |   by scope    |    by scope     | by scope | by scope | by scope |      403 (Q2)       |         403         |      403       |       403        |
| Publishable key  |      403      |       403       |   403    |   403    |   403    |         403         |         403         |      403       |       403        |
| `owner`, `admin` |       x       |     x (Q1)      |    x     |    x     |    x     |          x          |         403         |       x        |       403        |
| `developer`      |       x       |     x (Q1)      |   403    |   403    |   403    |         403         |         403         |      403       |       403        |
| `operations`     |       x       |     x (Q1)      |    x     |    x     |    x     |         403         |         403         |      403       |       403        |
| `risk_analyst`   |       x       |       403       |   403    |   403    |   403    |          x          |         403         |      403       |       403        |
| `viewer`         |       x       |       403       |   403    |   403    |   403    |         403         |         403         |      403       |       403        |
| `platform_admin` |      403      |       403       |   403    |   403    |   403    |         403         | x (platform route)  |      403       |        x         |
| Another merchant |      404      |       404       |   404    |   404    |   404    |         404         |         404         |  own row only  |       403        |
| Pending merchant |      403      |       403       |   403    |   403    |   403    |         403         |         403         |       x        |       403        |

### 6.7 Amount integrity

- `int64` minor units everywhere. No float in Go, SQL, JSON or the web parser.
- The remainder is computed by subtraction, never by adding two amounts that could overflow.
- The database refuses a refund above the capture and a capture above the amount, even if the domain check has a bug.
- A capture takes the full amount (no partial capture), and the acquirer receives the amount from the row, never from the request.
- Volume is never added across currencies.

### 6.8 What the phase removes

| Removed                                                                                             | Where                                                   | Task           |
| --------------------------------------------------------------------------------------------------- | ------------------------------------------------------- | -------------- |
| `POST /v1/payment-intents/{id}/authorize`, its use case and tests                                   | `application/authorize_payment.go`, `handlers.go:51-52` | 11.15          |
| Statuses `pending`, `authorized`, `captured` and `refunded` in rows                                 | `payment_intents`                                       | 11.4           |
| The same values and `card_token` on create, in the contract                                         | `payments.openapi.yaml`                                 | 11.34          |
| FK `payment_intents.merchant_id` → `merchants` (defect G8)                                          | `0002_payments.sql:12`                                  | 11.3           |
| The intent id as acquirer key; `merchant_id` as message key                                         | `authorize_payment.go:69,137`                           | 11.7, 11.11    |
| The authorize button and the typed card token                                                       | `apps/web/.../payment-intents/`                         | 11.25, 11.27   |
| `AGENTS.md` rules on the old transitions, the intent id key, and "none sets `AllowPendingMerchant`" | `AGENTS.md`, payments section                           | with each task |

### 6.9 Rollback

- **11.1, 11.2 and 11.3 are additive** and can be reverted alone. Migrations are forward-only: reverting the code leaves the new columns unused.
- **11.4 is the point of no return for data.** Code from before it cannot read the new statuses. Fix forward; take `pg_dump` first if the local data matters.
- **11.15 switches the flow.** Reverting it brings `/authorize` back on the new statuses, and intents left in `processing` wait for phase 12.
- **Signals after 11.15:** intents in `processing` older than 2 minutes, attempts in `unknown`, and the outbox rows without `published_at`. All three should be near zero, except for `tok_test_timeout`.

---

## 7. Acceptance criteria to task map

| AC  | Criterion                                                                       | Tasks                       | Tests                          |
| --- | ------------------------------------------------------------------------------- | --------------------------- | ------------------------------ |
| 1   | `tok_test_approved` ends `succeeded` in one call, with attempts and outbox rows | 11.13, 11.15                | `CNF1`, `OUT1`                 |
| 2   | Manual capture; capture twice never captures twice                              | 11.13, 11.14                | `CNF1`, `CAP1`                 |
| 3   | Review in both modes, with the right people                                     | 11.17, 11.18                | `REV2`, `REV5`, `PLT2`, `PLT4` |
| 4   | `tok_test_blocked` and `tok_test_declined`                                      | 11.7, 11.12, 11.13          | `CNF1`, `ACQ2`, `RSK1`         |
| 5   | Risk service down gives `requires_review` with `RISK_UNAVAILABLE`               | 11.12, 11.13, 11.23         | `CNF2`                         |
| 6   | Two concurrent confirms, one authorization                                      | 11.8, 11.13, 11.15          | `API2`                         |
| 7   | Refunds never pass the captured amount                                          | 11.5, 11.19                 | `DOM4`, `RFD1`, `RFD2`         |
| 8   | One event row per transition, with the right actor                              | 11.5, 11.11, 11.13 to 11.20 | `DOM3`, `CNF1`, `HIS1`         |
| 9   | Dashboard and console flows in Playwright                                       | 11.25 to 11.33, 11.35       | `E2E1`, `E2E2`                 |

| Spec scope item            | Tasks                      |
| -------------------------- | -------------------------- |
| 1 ADR                      | 11.1                       |
| 2 Domain                   | 11.5, 11.6                 |
| 3 Settings                 | 11.6, 11.10, 11.11         |
| 4 Confirm                  | 11.12, 11.13, 11.15        |
| 5 Acquirer and attempts    | 11.7, 11.8                 |
| 6 Review                   | 11.17, 11.18               |
| 7 Capture, cancel, refunds | 11.9, 11.14, 11.16, 11.19  |
| 8 History                  | 11.3, 11.11, 11.20         |
| 9 Contract                 | 11.1, 11.2, 11.15, 11.34   |
| 10 Data migration          | 11.4                       |
| 11 Dashboard               | 11.21, 11.24 to 11.31      |
| 12 Console                 | 11.18, 11.22, 11.32, 11.33 |

## 8. Phase verification (11.36)

```bash
make nuke && make bootstrap && make migrate
make test && make lint && make gen-contracts-check
make -C libs/payments test-int && make -C apps/api test-int
make -C apps/web typecheck && make -C apps/web test && make -C apps/web build
make -C apps/web e2e
```

Then repeat the manual checks of 11.23 from the dashboard, and run the data migration on a copy of a database created before 11.3.

## 9. Open questions for the owner

Each question names the default the plan follows until it is answered.

1. **Q1. May a signed-in user confirm a payment?** (11.15, 11.27) To-be section 12.3 lists only API keys for confirm. Spec item 11 gives the dashboard a form that runs a test scenario, and after phase 09 the dashboard has no API key. **Default:** yes, with `payments.write`.
2. **Q2. May an API key resolve a review?** (11.17) To-be section 4.3 gives secret keys `reviews.resolve`; section 12.3 says "user". **Default:** users only, because a review is a human decision.
3. **Q3. What is the card fingerprint before the vault exists?** (11.12) The risk API requires one. **Default:** a hash of merchant and token, unique per payment for the magic tokens. The cost is that velocity cannot be demonstrated with magic tokens until phase 14.
4. **Q4. Who finishes a capture, void or refund whose outcome is unknown?** (11.19) Spec 12 reconciles only intents in `processing`. Captures and voids recover when someone retries; a refund stays `pending` and blocks other refunds on that payment. **Recommendation:** add open attempts of every kind to the phase 12 reconciliation. That is a spec change, so it needs your decision. Phase 11 does not wait for it.
5. **Q5. How are the platform metrics defined?** (11.22) The spec names them without a period or formula. **Default:** intents created in the last 30 days; approval rate = authorized ÷ confirmed; fraud-reject rate = `fraud_rejected` ÷ confirmed; volume = captured before refunds, per currency.
6. **Q6. Is the dashboard gap acceptable?** (11.4 to 11.27) Until the web track lands, the dashboard cannot authorize or capture. **Default:** accept it. The alternative is a small bridge PR in the old payment screens, which 09.8 also edits.
7. **Q7. Where are payment settings changes audited?** (11.10) To-be section 4.5 puts them in `audit_events`, in the same transaction, but that table belongs to identity. **Default:** payments receives an append function from `apps/api`, so one transaction covers both without payments knowing the table. The alternative is a separate table in payments.
8. **Q8. Should create return a `client_secret` now?** (11.1) To-be section 12.3 says so; the spec does not mention it, and its only user is the phase 15 checkout. The idempotency store would also keep it in clear text inside the saved response. **Default:** leave it to phase 15.

## 10. Assumptions

Cheap to reverse, and noted on the cards of the tasks they affect.

- **A1.** The backend track may start before phase 09 is `done`, although the specs table lists 09 as a dependency. The brief for this plan asks for it, and no backend task reads anything phase 09 produces.
- **A2.** A second confirm answers 409 instead of replaying the result. The spec asks for no `Idempotency-Key` on confirm.
- **A3.** Cancel is refused in `requires_review`, following the state diagram.
- **A4.** The spec allows a TTL of 1 h, but no review timeout fits below it (1 h to TTL - 1 h). The smallest TTL that validates is 2 h.
- **A5.** TTL and review timeout are read at confirm. The spec copies only the capture method and the review mode to the intent.
- **A6.** An unknown card token is approved by the fake acquirer, as today.
- **A7.** `customer_ref` is not exposed on create: no rule reads it yet.
- **A8.** The history has no paging: an intent has few events.
