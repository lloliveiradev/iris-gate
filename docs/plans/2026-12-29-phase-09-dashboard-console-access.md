# Phase 09 plan: Dashboard and console access

Spec: [`../specs/phase-09-dashboard-console-access.md`](../specs/phase-09-dashboard-console-access.md). Workflow: [`../specs/README.md`](../specs/README.md), "How to run a phase". Design: [`../design/to-be.md`](../design/to-be.md) sections 4.2 to 4.4 and 12.1 to 12.2. Related ADR: [`../adr/0005-refresh-token-race-handling.md`](../adr/0005-refresh-token-race-handling.md). Previous plan: [`2026-11-20-phase-08-identity-access-api.md`](2026-11-20-phase-08-identity-access-api.md).

This plan schedules the work, fixes the interfaces between tasks, surfaces gaps and defines tests. It changes no spec and no `to-be.md` section.

**Goal:** people sign in to the dashboard and the platform console with user accounts; the API-key login (defect D9) is gone.

**Approach:** `apps/web` stays a BFF. An encrypted cookie holds the token pair, `src/proxy.ts` refreshes it before anything renders, one server-only module resolves the caller through `GET /v1/me`, and every screen calls `@iris-gate/sdk-web` from server code. The API stays the only authority on permissions.

> [!IMPORTANT]
> **Two spec items have no API to call.** The merchant switcher needs a list of the user's memberships, and the profile page needs a way to change the name. Neither route exists in `libs/contracts/http/identity.openapi.yaml` or in to-be section 12.1. Tasks **09.3**, **09.4**, **09.17** and **09.20** wait for owner decision Q1 (Section 9). Every other task proceeds.

## 1. Starting point

Read from the code at `b8dd68e` (`main`), plus the open phase 08 branches.

| Fact                                                                                                                                                                                                                                      | Source                                                                                      |
| ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------- |
| The session stores `apiKey` and `merchant { id, legalName, status }`; `status` is a snapshot taken at login, so an approval would not show until the next login                                                                           | `apps/web/src/lib/session.ts:6-13`                                                          |
| The SDK has seven methods and one credential option, `apiKey`. Only `apps/web` consumes it                                                                                                                                                | `libs/sdk-web/src/client.ts`                                                                |
| On `main`, `GET /v1/me` returns a bare `Merchant`. **08.13b (PR #114) changes it to `{ principal, merchant, permissions }`** (`CurrentPrincipal`). This phase builds on that shape, so **09.1 starts only after #114 merges**             | `libs/identity/infra/httpapi/handlers.go:297`; branch `feat/08.13b-rate-limit-wiring-and-me` |
| `/v1/me` answers 403 `merchant_not_active` for a `suspended` merchant and 403 `wrong_audience` for a platform token                                                                                                                       | `libs/identity/infra/httpapi/middleware.go:205-275`                                         |
| Refresh for a suspended merchant, a removed member or a disabled user revokes the family and answers 401 `invalid_token`                                                                                                                  | `libs/identity/application/refresh_session.go:161-165`, `auth_handlers.go:258`              |
| Login picks the oldest active membership whose merchant is not suspended; with none it answers the generic 401 `invalid_credentials`                                                                                                      | `libs/identity/application/login.go:143-159`                                                |
| Emails already link to `/en/verify-email/<token>`, `/en/password-reset/<token>` and `/en/invitations/<token>` under `PUBLIC_WEB_URL`. The page routes below must match these paths                                                        | `apps/api/cmd/api/access.go:23-27`                                                          |
| `irisctl bootstrap-admin` prints a `password_setup` token, not a page URL. `POST /v1/auth/password-reset/confirm` accepts it, so `/en/password-reset/<token>` works for the first admin                                                    | `apps/api/cmd/irisctl/cli.go:38-41`, `confirm_password_reset.go:96-111`                     |
| Step-up is required on four routes: create key, roll key, change role, transfer ownership                                                                                                                                                 | `api_key_handlers.go:44,53`, `member_handlers.go:37,54`                                     |
| There is no dialog component in `src/components/ui/`, no unit test in `apps/web`, and `e2e/landing.spec.ts` asserts copy that no longer exists. CI runs typecheck, lint, test and build for the web app, not Playwright                    | `apps/web`, `.github/workflows/ci.yml:456-473`                                              |

## 2. Delivery model

- **One pull request per task**, branched from `main` as `feat/09.<N>-<slug>` (the naming phase 08 used in practice), with its own Trello card (`Phase 09 · <task>`), opened and moved by the orchestrator.
- **Size:** at most about 800 changed lines, tests and the three message files included, generated contracts and `yarn.lock` excluded. If a task passes the limit, split it along its own steps and say so in the PR.
- **Each PR is mergeable alone.** It leaves `main` working, adds the navigation entry of the page it ships, and never links to a page that does not exist yet.
- **Set phase 09 to `in progress`** in `docs/specs/README.md` in the 09.1 PR (this planning PR leaves that file alone because #115 edits it).
- **Gate for every web task:** `make -C apps/web typecheck`, `make -C apps/web lint`, `make -C apps/web test`, `make -C apps/web build`, plus a manual look at the touched pages under `/en`, `/pt` and `/es`. API tasks add `make gen-contracts-check`, `make -C libs/identity test`, `make -C apps/api test` and `make lint`.
- **Models and review:** opus implements and reviews 09.3 to 09.5, 09.10, 09.11, 09.17 and 09.19 (sessions, concurrency, authorization, secrets). Per task: one review, at most one fix round, one scoped re-review. Anything beyond that needs the owner's OK first.

### Tasks, dependencies and parallelism

| Task  | Slice                                               | Depends on            | Est. lines | Wave |
| ----- | --------------------------------------------------- | --------------------- | ---------- | ---- |
| 09.1  | SDK identity client and client-IP forwarding        | PR #114               | 600        | A    |
| 09.2  | Session primitives (pure modules), message skeleton | PR #114               | 650        | A    |
| 09.3  | API: `GET /v1/me/memberships`                       | PR #114, **Q1**       | 500        | A    |
| 09.4  | API: `PATCH /v1/me`                                 | 09.3, **Q1**          | 450        | A    |
| 09.5  | **Cutover:** user login, proxy refresh, suspended   | 09.1, 09.2            | 800        | B    |
| 09.6  | Sign-up and verify email                            | 09.1, 09.2            | 600        | B    |
| 09.7  | Forgot and reset password                           | 09.1, 09.2            | 450        | B    |
| 09.8  | Permission-aware shell, pending banner, dialog      | 09.5                  | 650        | C    |
| 09.9  | Accept invitation                                   | 09.5                  | 450        | C    |
| 09.10 | Platform login and merchant list                    | 09.5                  | 700        | C    |
| 09.11 | Step-up dialog and retry                            | 09.8                  | 450        | D    |
| 09.12 | Team: list, invite, revoke invitation, remove       | 09.8                  | 750        | D    |
| 09.13 | API keys: list, publishable key, revoke             | 09.8                  | 550        | D    |
| 09.14 | Audit log                                           | 09.8                  | 450        | D    |
| 09.15 | Profile: change password                            | 09.8                  | 400        | D    |
| 09.16 | Platform: create, approve, suspend, reactivate      | 09.8, 09.10           | 650        | D    |
| 09.17 | Merchant switcher                                   | 09.3, 09.8            | 500        | D    |
| 09.18 | Team: change role                                   | 09.11, 09.12          | 350        | E    |
| 09.19 | API keys: create and roll, secret shown once        | 09.11, 09.13          | 650        | E    |
| 09.20 | Profile: change name                                | 09.4, 09.15           | 250        | E    |
| 09.21 | Playwright acceptance suite                         | 09.5 to 09.19         | 700        | F    |
| 09.22 | Phase verification and docs                         | all                   | 250        | F    |

- **Disjoint, safe to run in parallel:** `09.1 | 09.2 | 09.3`; then `09.5 | 09.6 | 09.7`; then `09.8 | 09.9 | 09.10`; then `09.11 | 09.12 | 09.13 | 09.14 | 09.15 | 09.16 | 09.17`; then `09.18 | 09.19 | 09.20`.
- **Must be serial:** 09.3 then 09.4 (same contract file and `Routes()`); 09.5 then 09.10 (both edit `src/proxy.ts` and `session.ts`).
- **Critical path:** 09.1 or 09.2 → 09.5 → 09.8 → 09.11 → 09.19 → 09.21 → 09.22.
- 09.21 does not wait for the Q1 tasks. If Q1 is still open then, the phase stays `in progress` with only 09.17 and 09.20 pending.

### Shared files

| File                                           | Edited by                                     | Rule that keeps merges clean                                                                                                                                                                          |
| ---------------------------------------------- | --------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `apps/web/messages/{en,pt,es}.json`            | every web task                                | 09.2 creates one multi-line namespace per task, each with a `title` key in all three locales. A task edits only its own namespace, so two tasks never touch adjacent lines                              |
| `apps/web/src/components/dashboard/nav-items.ts` | 09.12 to 09.15                              | 09.8 creates it. One array entry per task; a conflict here is a trivial keep-both                                                                                                                     |
| `src/components/dashboard/sidebar.tsx` | 09.8, then 09.15 (footer) and 09.17 (header) | Different blocks of the file; 09.8 leaves both slots in place |
| `apps/web/src/proxy.ts`, `src/lib/session.ts`  | 09.5, then 09.10                              | Serial                                                                                                                                                                                                |
| `apps/web/src/lib/api-client.ts`               | 09.1 (`publicClient`), 09.5, 09.10            | Serial by dependency                                                                                                                                                                                  |
| `libs/sdk-web/src/client.ts`                   | 09.1; one method each in 09.17 and 09.20      | 09.1 ships every phase 08 operation at once                                                                                                                                                           |
| `libs/contracts/http/identity.openapi.yaml`    | 09.3, then 09.4                               | Serial                                                                                                                                                                                                |
| `AGENTS.md`, `README.md`, `apps/web/README.md` | 09.5 (login and session), 09.22 (the rest)    | Both land after #114 and #115                                                                                                                                                                         |

## 3. Design decisions

09.5 records D1 to D4 in `docs/adr/0007-bff-session-and-refresh.md`.

**D1. Refresh happens in `src/proxy.ts`.** A Server Component cannot write cookies, so a refresh during render would rotate the token and lose the successor: the browser keeps `T1`, and its next use after the 10 s grace window revokes the family. The proxy runs before every page and every Server Action, and can write both the request cookie (so the render sees `T2`) and the response cookie (so the browser stores it). Nothing else calls `POST /v1/auth/refresh`.

**D2. A refresh has three outcomes, not two.**

| Outcome     | When                                                             | What the proxy does                                                                                                                                                                       |
| ----------- | ---------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `refreshed` | 200                                                              | Writes the new pair to the request and the response                                                                                                                                       |
| `rejected`  | 401 (`invalid_token`, `refresh_token_reused`), 400               | Deletes the cookie. A page request is redirected to login with `next`. A Server Action request (`next-action` header) passes through without a session, and the action itself redirects    |
| `transient` | 409 `concurrent_refresh`, 429, 5xx, network error, 5 s timeout   | Keeps the cookie and passes through. If the access token still works, nothing is visible; if it has expired, the page shows "temporarily unavailable, try again"                         |

An API restart must not sign everyone out, and a 409 must never be retried in a loop: past the grace window the same retry becomes token reuse.

**D3. Two cookies, one per audience.** The dashboard keeps `IRIS_SESSION_COOKIE` (default `iris_session`); the console gets `IRIS_ADMIN_SESSION_COOKIE` (default `iris_admin_session`). A person can hold both, neither console reads the other's cookie, and the session stores no `audience` field, as the spec asks.

**D4. The session is an allow-list.** It holds `accessToken`, `refreshToken`, `accessTokenExpiresAt` and, for the dashboard, `merchantId`. Reading a cookie copies only those fields and treats anything else as no session. This is what removes an API key left in a phase 08 cookie: iron-session would otherwise re-seal the unknown field on the next save. Merchant name, status and permissions come from `/v1/me` on each request.

**D5. Classify API errors by `code`, not by status.** A 401 `invalid_credentials` from reauthenticate or password change means "wrong password", not "session ended". Only `invalid_token`, `missing_credentials` and `no_principal` end the session.

**D6. Server Actions never decide permissions.** They call the API and map its answer. The UI hides controls using `permissions` from `/v1/me`; there is no role-to-permission table in `apps/web`.

### Suspended merchant (carried over from phase 08)

**Decision: keep the API as it is and handle the state in the BFF.** `/v1/me` keeps answering 403 `merchant_not_active` for a suspended merchant. Spec 08 opens `/v1/me` to `pending` only and requires a suspended merchant to stop working within one access-token lifetime, and #114 documents that answer in `AGENTS.md`. `/v1/me` allows pending merchants, so on this route the code can only mean "suspended". Payment routes return the same code for pending merchants, so **no other route may drive this state**.

| Moment                                                            | API answer                                       | What the user sees                                                                                                                                                                                 |
| ----------------------------------------------------------------- | ------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Next page load while the access token is valid                    | `/v1/me` 403 `merchant_not_active`               | A full-page "This merchant is suspended" screen with a support hint and Sign out. No sidebar, no payment call, no redirect, HTTP 200                                                               |
| A Server Action sent from a page opened before the suspension     | 403 `merchant_not_active`                        | The action returns the code, the client calls `router.refresh()`, and the screen above appears                                                                                                     |
| The access token expires (15 minutes at most)                     | refresh 401 `invalid_token`, family revoked      | Cookie cleared, login page with "Your session ended"                                                                                                                                               |
| Login again, every membership suspended                           | 401 `invalid_credentials`                        | The generic login error. Its copy always adds "If your access was suspended, contact support", for every failure, so it reveals nothing about the account                                           |
| Login again, another usable membership exists                     | 200, scoped to that merchant                     | The other merchant's dashboard                                                                                                                                                                     |
| Suspended, but the user belongs to other merchants (after 09.17)  | `/v1/me/memberships` 200 (`ScopeSelf`)           | The suspended screen also offers "Switch merchant"                                                                                                                                                 |
| Reactivated before the access token expires                       | `/v1/me` 200                                     | A reload brings the dashboard back                                                                                                                                                                 |

Owned by **09.5** (screen and states), **09.17** (switch from the screen) and **09.21** (end-to-end). The alternative, answering 200 with `merchant.status = suspended`, would open an authenticated route to a suspended tenant and needs a spec change; see Q2.

---

## 4. Task list

All web paths are relative to `apps/web/`. Unit tests are Vitest `*.test.ts` files next to the module (`vitest.config.ts` includes `src/**/*.test.ts`). In every task, write the listed tests first and see them fail.

### 09.1. SDK identity client and client-IP forwarding

- **Goal:** every phase 08 operation is callable from the BFF, and API rate limits can see the real client.
- **Labels:** `web`, `contracts`. **Depends on:** PR #114. **Parallel with:** 09.2, 09.3.
- **Files:** `libs/sdk-web/src/{client,errors,types,index}.ts`, `libs/sdk-web/src/client.test.ts` (new), `libs/sdk-web/package.json` (`vitest` 5.1.0, already in the lockfile, and a `test` script), `libs/contracts/index.ts` (type aliases), `.github/workflows/ci.yml` (`yarn test` in job `sdk-web`), `src/lib/client-ip.ts` (new, with test), `src/lib/api-client.ts` (`publicClient`), `src/lib/env.ts`, `.env.example`, `docs/specs/README.md` (status).
- **Produces:**
  - `new IrisClient({ baseUrl, accessToken?, headers?, fetch? })`. `apiKey` and `withApiKey` stay until 09.5 removes them.
  - `signUp`, `verifyEmail`, `login`, `refresh`, `logout`, `requestPasswordReset`, `confirmPasswordReset`, `changePassword`, `reauthenticate`, `switchMerchant`, `listMembers`, `changeMemberRole`, `removeMember`, `listInvitations`, `createInvitation`, `revokeInvitation`, `acceptInvitation`, `listApiKeys`, `createApiKey`, `rollApiKey`, `revokeApiKey`, `listAuditEvents`, `listPlatformMerchants`, `createPlatformMerchant`, `approveMerchant`, `suspendMerchant`, `reactivateMerchant`. Inputs and outputs are the contract types. Ownership transfer is not in the phase 09 spec and gets no method.
  - `IrisApiError.code: string | undefined` and `IrisApiError.retryAfterSeconds: number | undefined`.
  - `publicClient(): Promise<IrisClient>` and `forwardedForHeader(incoming: Headers): Record<string, string>`.
- **Steps:**
  1. Extend the SDK; take path parameters through `encodeURIComponent` (the invitation token is one).
  2. `forwardedForHeader` returns the incoming `X-Forwarded-For` unchanged only when `IRIS_TRUST_FORWARDED_FOR=true`, and nothing otherwise. Default `false`: Next fills this header only when it is absent, so without an edge proxy the client controls it.
  3. Document that a deployment needs both halves: an edge proxy that appends to `X-Forwarded-For` plus `IRIS_TRUST_FORWARDED_FOR=true` in the web app, and the web app's address in the API's `TRUSTED_PROXIES`.
- **Tests:** `SDK1` table of method, path, verb and body for every operation. `SDK2` the bearer header is sent only with a credential. `SDK3` `code` and `Retry-After` are parsed, including a missing or non-numeric header. `SDK4` a 204 resolves to `undefined`. `IP1` the header is forwarded only with the flag.

### 09.2. Session primitives and message skeleton

- **Goal:** the rules of D2, D4 and D5 as pure, tested modules, before anything depends on them. Nothing is wired yet.
- **Labels:** `web`, `security`. **Depends on:** PR #114. **Parallel with:** 09.1, 09.3.
- **Files (new, each with a test):** `src/lib/auth/token-session.ts`, `src/lib/auth/refresh.ts`, `src/lib/auth/safe-next.ts`, `src/lib/auth/api-outcome.ts`. Modified: `next.config.ts`, `messages/{en,pt,es}.json`; new `src/i18n/messages.test.ts`.
- **Produces:**

  ```ts
  export interface PlatformSession {
    accessToken: string;
    refreshToken: string;
    accessTokenExpiresAt: number; // epoch milliseconds
  }
  export interface DashboardSession extends PlatformSession {
    merchantId: string;
  }
  export function parsePlatformSession(raw: unknown): PlatformSession | null;
  export function parseDashboardSession(raw: unknown): DashboardSession | null;
  export function withTokenPair<S extends PlatformSession>(session: S, pair: TokenPair, now: number): S;
  export function withAccessToken<S extends PlatformSession>(session: S, token: AccessToken, now: number): S;
  export function needsRefresh(session: PlatformSession, now: number): boolean; // 60 s before expiry

  export type RefreshOutcome =
    | { kind: 'refreshed'; pair: TokenPair }
    | { kind: 'rejected' }
    | { kind: 'transient' };
  export function createRefresher(
    call: (refreshToken: string) => Promise<TokenPair>,
  ): (refreshToken: string) => Promise<RefreshOutcome>;

  export function safeNext(raw: string | null | undefined, fallback: string): string;

  export type ActionResult<T = undefined> =
    | { ok: true; data: T }
    | { ok: false; code: string; retryAfterSeconds?: number };
  export function isSessionEnded(err: unknown): boolean;
  export function toFailure(err: unknown): { ok: false; code: string; retryAfterSeconds?: number };
  ```

- **Steps:**
  1. `createRefresher` keys an in-process map by SHA-256 of the refresh token. Concurrent callers share one call. A `refreshed` result stays for 60 s, so a browser that aborted the response carrying `T2` can still come back with `T1`; `rejected` and `transient` are never kept. Bound the map by dropping expired entries on insert.
  2. `safeNext` accepts only a path that starts with `/<locale>/`, resolves to the same origin, and is not a login page. It rejects `//host`, `/\host`, control characters, encoded variants and absolute URLs.
  3. Set `logging: { serverFunctions: false }`. **Next logs Server Function arguments in development by default**, so today `make dev` prints the API key at login, and would print passwords after 09.5.
  4. Send `Referrer-Policy: no-referrer` on `/:locale/verify-email/:token`, `/:locale/password-reset/:token` and `/:locale/invitations/:token`, because the token is in the path.
  5. Add the namespaces `signup`, `verify_email`, `password_reset`, `invitation`, `suspended`, `session`, `step_up`, `team`, `api_keys`, `audit_log`, `profile`, `merchant_switcher`, `admin` and `api_errors`, each with its `title`.
- **Tests:** `SES1` unknown fields are dropped and a phase 08 cookie shape gives `null`. `SES2` expiry arithmetic and the 60 s margin. `SES3` `withAccessToken` keeps the refresh token. `SES4` a session with a 1 KB access token seals under 4096 bytes. `REF1` 20 concurrent calls make one request. `REF2` the outcome table of D2. `REF3` a kept result is reused for 60 s and then dropped. `REF4` no error or log line contains a token. `NXT1` table of accepted and rejected `next` values. `ERR1` D5 classification. `I18N1` the three message files have the same key tree.

### 09.3. API: list the caller's memberships _(waits for Q1)_

- **Goal:** `GET /v1/me/memberships` returns the active memberships of the signed-in user.
- **Labels:** `api`, `identity`, `contracts`. **Depends on:** PR #114, Q1. **Parallel with:** 09.1, 09.2.
- **Files:** `libs/contracts/http/identity.openapi.yaml` and generated code, `libs/identity/application/list_my_memberships.go`, `libs/identity/infra/pgstore/memberships.go`, `libs/identity/infra/httpapi/member_handlers.go`, `handlers.go` (`Routes()`, `Deps`, `Mount`), `apps/api/cmd/api/access.go`, `apps/api/tests/identity.http`, `AGENTS.md`, plus tests.
- **Produces:** `200 { data: [{ merchant_id, legal_name, merchant_status, role }] }`, oldest membership first.
- **Steps:**
  1. Contract first, then a route with `ScopeSelf` and `Authenticated()`. `ScopeSelf` keeps it open while the active merchant is suspended, which the suspended screen needs.
  2. One query joining `merchant_memberships` and `merchants` by `user_id`; no request per membership. The user comes from the principal.
  3. A platform token answers 403 `wrong_audience`; an API key answers 403 `insufficient_scope`.
- **Tests:** `MSH1` two memberships are listed in order, removed ones are not. `MSH2` a user never sees another user's memberships. `MSH3` 200 while the active merchant is suspended. `MSH4` anonymous, API key and platform token. Registry test passes.

### 09.4. API: change the caller's name _(waits for Q1)_

- **Goal:** `PATCH /v1/me` with `{ "name": "..." }`.
- **Labels:** `api`, `identity`, `contracts`. **Depends on:** 09.3, Q1.
- **Files:** the same contract, routing and wiring files as 09.3, `libs/identity/application/change_my_name.go`, `libs/identity/infra/pgstore/users.go` (`UpdateName`), `libs/identity/infra/httpapi/me_handlers.go`, plus tests.
- **Steps:**
  1. Reuse `User.SetName` (`libs/identity/domain/user.go:66`) and the `normalizeDisplayName` rules sign-up already applies.
  2. Update the `name` column only, so a concurrent password change or email verification is not overwritten.
  3. Users of both audiences may call it; an API key answers 403. Attribute the change the way `ChangePasswordUseCase` does.
- **Tests:** `NAM1` valid name persists and `/v1/me` shows it. `NAM2` empty, 121 characters, control and bidirectional characters answer 400. `NAM3` anonymous 401, API key 403. `NAM4` (integration, `-race`) a concurrent password change survives.

### 09.5. Cutover: user login, proxy refresh, suspended state

- **Goal:** the dashboard authenticates people. No code path reads or stores an API key. Closes D9.
- **Labels:** `web`, `security`. **Depends on:** 09.1, 09.2. **Parallel with:** 09.6, 09.7.
- **Files:** `src/proxy.ts`, `src/lib/{session,api-client,env}.ts`, `src/lib/auth/current-user.ts` (new), `src/app/[locale]/login/{page,login-form,actions}.tsx|ts`, `src/app/[locale]/dashboard/{layout,page,error}.tsx`, the four `payment-intents` files that call `authenticatedClient`, `src/components/dashboard/suspended-merchant.tsx` (new), `libs/sdk-web/src/client.ts` (remove `apiKey`), messages `login`, `suspended`, `session`, `e2e/landing.spec.ts`, `docs/adr/0007-bff-session-and-refresh.md`, `README.md`, `apps/web/README.md`, `AGENTS.md`.
- **Produces:**

  ```ts
  // src/lib/auth/current-user.ts, server-only
  export type DashboardAccess =
    | { kind: 'ready'; me: CurrentPrincipal }
    | { kind: 'suspended' };
  export const loadDashboardAccess: () => Promise<DashboardAccess>; // React cache(): one /v1/me per request
  export function requireDashboardUser(): Promise<CurrentPrincipal>; // for pages; throws or redirects otherwise
  export function can(me: CurrentPrincipal, permission: string): boolean;

  // src/lib/api-client.ts
  export function authenticatedClient(): Promise<IrisClient>;
  // src/lib/session.ts
  export function readDashboardSession(): Promise<DashboardSession | null>;
  export function writeDashboardSession(session: DashboardSession): Promise<void>;
  export function clearDashboardSession(): Promise<void>;
  ```

- **Steps:**
  1. **Proxy.** For paths under `/<locale>/dashboard` and `/<locale>/invitations`: unseal, delete a cookie that does not parse, refresh when `needsRefresh`, apply D2. Set the request cookie before calling the `next-intl` middleware and copy `Set-Cookie` onto whatever response it returns. Keep the current `matcher`. Seal with a 7-day TTL, matching `REFRESH_TOKEN_TTL`. Two details:
     - Invitation pages are public: on `rejected`, delete the cookie and continue, without a redirect to login.
     - A Server Component does not know its own path, so the proxy sets a request header with it (`x-iris-path`, overwriting any value the client sent) and the access module builds `next` from that header.
  2. **Login action.** Email and password through `publicClient().login()`, then `/v1/me` for `merchantId`, then write a new session (never merge into the old one), then redirect to `safeNext(next)`. A merchant suspended between the two calls lands on the suspended screen.
  3. **Login page.** It must not redirect on the presence of a cookie, only when `/v1/me` succeeds; otherwise a refused session loops between login and dashboard. With `reason=session_ended` the proxy deletes the cookie and the page shows the notice.
  4. **Access module.** No session → redirect to login with `next`; 200 → `ready`; 403 `merchant_not_active` → `suspended`; `isSessionEnded` or `wrong_audience` → redirect to login with `reason=session_ended` and `next`; an access token already expired locally, or any other failure → throw, so `error.tsx` offers a retry and the session is kept.
  5. **Every page calls `requireDashboardUser()`**, not only the layout: a layout does not run again on client navigation.
  6. **Redirects inside `catch`.** `redirect()` works by throwing. Remove `.catch(() => [])` at `dashboard/page.tsx:21` and call `unstable_rethrow(err)` first in every `catch` around API calls.
  7. **Logout.** Call the API best effort, always clear the cookie, then redirect. A failed or expired logout still signs the browser out.
  8. **Session password.** Refuse the built-in development password when `NODE_ENV=production`. Check when a session is first sealed or read, not at import, because `next build` runs with `NODE_ENV=production` in CI.
  9. Authenticated `Link`s use `prefetch={false}`: an aborted prefetch is the easiest way to lose a rotated cookie.
  10. README quickstart: signing in locally now needs `JWT_SIGNING_KEYS` and `JWT_ACTIVE_KID` (empty by default), a user, and Mailpit at `http://localhost:18025`.
- **Tests:** `PRX1` fresh token: no refresh. `PRX2` near expiry: request and response both carry the new cookie. `PRX3` rejected page request: cookie deleted, redirect with `next`. `PRX4` rejected Server Action: passes through without a session. `PRX5` transient: cookie kept. `PRX6` a phase 08 cookie is deleted. `PRX7` locale redirects of `next-intl` keep the `Set-Cookie`. `PRX8` a rejected session on an invitation page is deleted and the page still renders. `PRX9` a client-sent `x-iris-path` is overwritten. `LOG1` wrong password, 429 with the wait time, API down. `LOG2` `next` is validated. `LOG3` logout clears the cookie when the API fails. `ACC1` the outcome table of step 4. `SUS1` a suspended merchant renders the screen, makes no payment call and does not redirect. `ENV1` the default password is refused in production and `next build` still passes. `D9G` a guard test finds no `apiKey` identifier and no `irk_` literal under `src/`.

### 09.6. Sign-up and verify email

- **Goal:** create an account and verify it.
- **Labels:** `web`. **Depends on:** 09.1, 09.2. **Parallel with:** 09.5, 09.7.
- **Files:** `src/app/[locale]/signup/{page,signup-form,actions}`, `src/app/[locale]/signup/check-email/page.tsx`, `src/app/[locale]/verify-email/[token]/{page,verify-form,actions}`, messages `signup`, `verify_email`. The landing page buttons and the login page link to `/signup`.
- **Steps:**
  1. Strip the punctuation of the CNPJ on the server; send 14 digits. Limits come from the contract: name and legal name 1 to 120, password 12 to 128.
  2. Never return the password in the action state, so an error does not echo it.
  3. The success page does not name the address, and the email is not put in the URL.
  4. **Opening the verification link changes nothing.** The page shows a "Confirm email" button that posts the token. Mail scanners and link previews open links, and the token works once.
  5. 410 shows "expired or already used" with a link to sign in, because the usual cause is a second click. There is no route to resend a verification email (Q4); the page says to contact support.
- **Tests:** `SGN1` masked and unmasked documents, field limits. `SGN2` 409 `email_already_exists`, 409 `document_already_exists` and 429. `SGN3` the state never contains the password. `VER1` rendering the page makes no API call. `VER2` 204, 410 and 400.

### 09.7. Forgot and reset password

- **Goal:** request a reset and set a new password; also the first password of the platform admin.
- **Labels:** `web`. **Depends on:** 09.1, 09.2. **Parallel with:** 09.5, 09.6.
- **Files:** `src/app/[locale]/password-reset/{page,request-form,actions}`, `src/app/[locale]/password-reset/[token]/{page,confirm-form,actions}`, messages `password_reset`. The login page links to it.
- **Steps:**
  1. The request page shows the same answer for every 202; only 400 and 429 differ.
  2. Confirm posts the token and the new password, then sends the user to login with a success notice. It does not sign them in. The page links to both the dashboard and the `/admin` login, because a `password_setup` token does not say which console it belongs to.
  3. A successful reset revokes every session of the user, so also clear a dashboard cookie present in the browser.
- **Tests:** `RST1` known and unknown emails give the same state. `RST2` 204, 410, 400 for a short password, 429. `RST3` opening the link makes no API call.

### 09.8. Permission-aware shell, pending banner, dialog

- **Goal:** the frame every later dashboard page uses.
- **Labels:** `web`. **Depends on:** 09.5. **Parallel with:** 09.9, 09.10.
- **Files:** `src/components/dashboard/{sidebar,nav-items,pending-banner,no-access}.tsx|ts`, `src/components/ui/dialog.tsx` (shadcn on the installed `radix-ui`), `src/lib/auth/merchant-action.ts` (new), dashboard layout, overview and payment pages (gating only), messages `dashboard`, `session`, `api_errors`.
- **Produces:**

  ```ts
  export interface NavEntry { href: string; labelKey: string; icon: LucideIcon; permission?: string }
  export const navEntries: readonly NavEntry[];
  // Runs a mutation against the merchant the page was rendered for.
  export function runMerchantAction<T>(
    expectedMerchantId: string,
    run: (client: IrisClient) => Promise<T>,
  ): Promise<ActionResult<T>>;
  ```

- **Steps:**
  1. The sidebar shows an entry when it has no `permission` or `/v1/me` grants it. A page whose API call answers 403 `insufficient_scope` renders `NoAccess`, not the error page.
  2. A `pending` merchant sees the banner on every dashboard page. The overview and payment pages skip payment calls for it, because they would answer 403 `merchant_not_active`.
  3. Hide payment creation without `payments.write` and capture without `payments.capture`. No other payment screen change (phase 11).
  4. `runMerchantAction` compares `expectedMerchantId`, sent by the page, with the session. On a mismatch it returns `active_merchant_changed` without calling the API, and the page asks for a reload. Tabs share the cookie, so after a switch in one tab the other would create a key or an invitation on the wrong merchant.
  5. `runMerchantAction` redirects when the session has ended, and otherwise returns `toFailure(err)`. Pages translate `code` through `api_errors`, with a generic fallback; raw API messages are not shown.
- **Tests:** `NAV1` entries for a full, a partial and an empty permission list. `PEN1` a pending merchant sees the banner and triggers no payment call. `ACT1` merchant mismatch makes no API call. `ACT2` session ended redirects; 403, 409, 429 and 500 become results. `ACT3` a permission missing in `/v1/me` does not stop the action from calling the API (D6).

### 09.9. Accept invitation

- **Goal:** join a merchant from the email link, as a new or an existing user.
- **Labels:** `web`. **Depends on:** 09.5. **Parallel with:** 09.8, 09.10.
- **Files:** `src/app/[locale]/invitations/[token]/{page,accept-form,actions}`, messages `invitation`.
- **Steps:**
  1. No route describes an invitation, so the page cannot know the email or whether an account exists. Offer "I am new" (name and new password) and "I already have an account" (current password). With a valid session, first offer "Accept as <email of `/v1/me`>".
  2. Send the bearer token only for the "accept as" choice.
  3. 401 `authentication_required` or `invalid_credentials` keeps the user on the page, suggests the other form, and does not end the current session (D5). 410 is final and shows one message.
  4. On success, write a new session with the returned pair and log the previous session out best effort, so its refresh family does not stay alive.
  5. The token never goes into a query string, `next`, or a log.
- **Tests:** `INV1` each choice sends the right body and header. `INV2` 401 keeps the session. `INV3` 410, 400, 429. `INV4` success replaces the session and logs the old one out. `INV5` opening the link makes no accept call.

### 09.10. Platform login and merchant list

- **Goal:** platform staff sign in at `/<locale>/admin` and see merchants.
- **Labels:** `web`, `security`. **Depends on:** 09.5. **Parallel with:** 09.8, 09.9.
- **Files:** `src/app/[locale]/admin/login/{page,login-form,actions}`, `src/app/[locale]/admin/(console)/{layout,page,merchants-table,error}.tsx`, `src/lib/auth/platform-user.ts`, `src/lib/{session,api-client,env}.ts`, `src/proxy.ts`, `.env.example`, messages `admin`.
- **Produces:** `requirePlatformClient(): Promise<IrisClient>` and `runPlatformAction(run)`, the console counterparts of `authenticatedClient` and `runMerchantAction`.
- **Steps:**
  1. The proxy picks the cookie by path: `/<locale>/admin` uses the admin cookie, everything else the dashboard cookie. The admin login page is excluded from the redirect.
  2. Log in with `audience: 'iris-platform'` and no `merchant_id`. A merchant user gets the same generic error.
  3. `/v1/me` refuses platform tokens, so the console has no permission list. `platform_admin` is the only platform role, and the guard is the API's answer on `GET /v1/platform/merchants`: 401 ends the session, 403 renders `NoAccess`.
  4. List with status filter, name search and cursor paging kept in the URL. Omit `limit` instead of sending 0, which the API refuses. An unknown `status` in the URL falls back to "all".
- **Tests:** `ADM1` each path uses its own cookie. `ADM2` a dashboard cookie copied into the admin cookie gives no access and no loop. `ADM3` filter, search and cursor reach the API. `ADM4` admin logout leaves the dashboard session alone.

### 09.11. Step-up dialog and retry

- **Goal:** one reusable answer to `reauthentication_required`.
- **Labels:** `web`, `security`. **Depends on:** 09.8. **Parallel with:** 09.12 to 09.17.
- **Files:** `src/components/auth/{step-up-dialog.tsx,use-step-up.ts}`, `src/lib/auth/step-up.ts` (pure retry logic, tested), `src/app/[locale]/dashboard/reauthenticate-action.ts`, messages `step_up`.
- **Produces:** `useStepUp(): { run<T>(action: () => Promise<ActionResult<T>>): Promise<ActionResult<T>>; dialog: ReactNode }` and `reauthenticateAction(password: string): Promise<ActionResult>`.
- **Steps:**
  1. `run` calls the action; on `reauthentication_required` it opens the dialog, reauthenticates, and repeats the action **once**. A second `reauthentication_required` is returned as an error, never a loop.
  2. `reauthenticateAction` stores the new access token and keeps the refresh token. The API returns no new pair.
  3. A wrong password keeps the dialog open and the session alive. 429 shows the wait time. Cancelling returns `cancelled` and does not run the action.
  4. Clear the password field on success, cancel and close. It lives in no other state.
- **Tests:** `STP1` success repeats once. `STP2` a second refusal stops. `STP3` cancel never repeats. `STP4` wrong password keeps the session cookie. `STP5` the refresh token is unchanged.

### 09.12. Team: list, invite, revoke invitation, remove

- **Goal:** members and invitations for a principal with `members.manage`.
- **Labels:** `web`. **Depends on:** 09.8. **Parallel with:** 09.11, 09.13 to 09.17.
- **Files:** `src/app/[locale]/dashboard/team/{page,members-table,invitations-table,invite-dialog,remove-member-dialog,actions}`, one nav entry, messages `team`.
- **Steps:**
  1. Load both lists in parallel. Hide removed members. Show invitation status as the API returns it, including `expired`.
  2. The invite role list is `AssignableMemberRole`; `owner` is not offered.
  3. Removing and revoking ask for confirmation. Hide "Remove" on the owner's row; still map 409 `cannot_remove_owner`, because ownership can change while the page is open.
  4. An admin can remove their own membership. The next `/v1/me` then answers 401 and the user goes to login; the dialog says so when the row is the current user.
  5. The invitation is created even when the email fails, so the message says "Invitation created", not "Email sent".
- **Tests:** `TEAM1` each action maps 400, 403, 404 and 409. `TEAM2` the page renders `NoAccess` without `members.manage`. `TEAM3` a repeated revoke or remove shows the API answer and refreshes the list.

### 09.13. API keys: list, publishable key, revoke

- **Goal:** see and revoke keys.
- **Labels:** `web`. **Depends on:** 09.8. **Parallel with:** 09.11, 09.12, 09.14 to 09.17.
- **Files:** `src/app/[locale]/dashboard/api-keys/{page,keys-table,publishable-key-card,revoke-dialog,actions}`, `src/components/ui/copy-button.tsx`, one nav entry, messages `api_keys`.
- **Steps:**
  1. Columns: kind, name, prefix, created, last used, status. Show the expiry of a key that is being replaced.
  2. The publishable key is always visible, with a copy button. With none, show how to create one.
  3. Revoke asks for confirmation and names the key. It needs no step-up and is idempotent in the API.
  4. Name variables `key`, `issuedKey` or `keyRow`; the `D9G` guard forbids the identifier `apiKey`.
- **Tests:** `KEY1` rows for the three kinds and the three statuses. `KEY2` revoke maps 200 and 404. `KEY3` `NoAccess` without `api_keys.manage`.

### 09.14. Audit log

- **Goal:** read-only audit log, filterable by action.
- **Labels:** `web`. **Depends on:** 09.8. **Parallel with:** 09.11 to 09.13, 09.15 to 09.17.
- **Files:** `src/app/[locale]/dashboard/audit-log/{page,events-table,action-filter}`, one nav entry (`logs.read`), messages `audit_log`.
- **Steps:**
  1. Filter values are the actions the API writes today: `api_key.created`, `api_key.rolled`, `api_key.revoked`, `member.invited`, `member.joined`, `member.role_changed`, `member.removed`, `invitation.revoked`, `merchant.created`, `merchant.approved`, `merchant.suspended`, `merchant.reactivated`, `merchant.ownership_transferred`. An action without a translation shows its raw name.
  2. Filter and cursor live in the URL. Changing the filter drops the cursor.
  3. Render `data` as text through React, never as HTML.
- **Tests:** `AUL1` filter and cursor reach the API. `AUL2` an unknown action renders. `AUL3` `NoAccess` without `logs.read`.

### 09.15. Profile: change password

- **Goal:** the profile page, with the password form and the name shown read-only.
- **Labels:** `web`, `security`. **Depends on:** 09.8. **Parallel with:** 09.11 to 09.14, 09.16, 09.17.
- **Files:** `src/app/[locale]/dashboard/profile/{page,password-form,actions}`, a link in the sidebar footer, messages `profile`.
- **Steps:**
  1. The API revokes every refresh family on success. Clear the session and go to login with a "password changed" notice; keeping the cookie would only delay the sign-out by up to 15 minutes.
  2. 401 `invalid_credentials` means the current password is wrong and keeps the session (D5).
- **Tests:** `PRO1` success clears the cookie. `PRO2` a wrong current password keeps it. `PRO3` 400 and 429.

### 09.16. Platform: create, approve, suspend, reactivate

- **Goal:** the merchant lifecycle in the console.
- **Labels:** `web`. **Depends on:** 09.8 (dialog), 09.10. **Parallel with:** 09.11 to 09.15, 09.17.
- **Files:** `src/app/[locale]/admin/(console)/merchants/{new-merchant-dialog,merchant-actions,suspend-dialog,actions}`, the list page, messages `admin`.
- **Steps:**
  1. Offer only the transition the status allows: approve on `pending`, suspend on `active`, reactivate on `suspended`. 409 `invalid_status_transition` means another admin got there first: say so and refresh the list.
  2. Suspend asks for confirmation, takes an optional reason (500 characters at most) and warns that members lose access within 15 minutes.
  3. Create sends legal name, 14-digit document and owner email. The message says the invitation was created, not delivered.
- **Tests:** `PLT1` each action maps 200, 404 and 409. `PLT2` the offered transition per status. `PLT3` 409 `document_already_exists` and 400.

### 09.17. Merchant switcher _(waits for Q1)_

- **Goal:** users with several memberships change the active merchant, also from the suspended screen.
- **Labels:** `web`, `security`. **Depends on:** 09.3, 09.8. **Parallel with:** 09.11 to 09.16.
- **Files:** `src/components/dashboard/merchant-switcher.tsx`, `src/app/[locale]/dashboard/switch-merchant-action.ts`, sidebar, `suspended-merchant.tsx`, `libs/sdk-web/src/client.ts` (`listMyMemberships`), messages `merchant_switcher`.
- **Steps:**
  1. Show the switcher only with two or more memberships. List suspended merchants as disabled.
  2. Write the returned pair and the target `merchantId` together, then go to `/<locale>/dashboard` with a full navigation. The current path may hold an id that belongs to the previous merchant. Clear the TanStack Query cache.
  3. 403 `merchant_not_active` and 404 keep the current session and refresh the list. 401 ends the session.
- **Tests:** `SWT1` success replaces the pair and the merchant together. `SWT2` 400, 403 and 404 keep the old session. `SWT3` the suspended screen lists the other merchants. `SWT4` one membership hides the switcher.

### 09.18. Team: change role

- **Labels:** `web`. **Depends on:** 09.11, 09.12. **Parallel with:** 09.19, 09.20.
- **Files:** `src/app/[locale]/dashboard/team/{change-role-dialog,actions,members-table}`, messages `team`.
- **Steps:** wrap the action in `useStepUp`; do not offer it on the owner's row; map 409 `cannot_change_owner`. After changing your own role, refresh the page so the navigation follows the new permissions.
- **Tests:** `ROL1` step-up then success. `ROL2` 403, 404 and 409. `ROL3` the owner's row has no control.

### 09.19. API keys: create and roll, secret shown once

- **Goal:** issue a key and show its secret exactly once.
- **Labels:** `web`, `security`. **Depends on:** 09.11, 09.13. **Parallel with:** 09.18, 09.20.
- **Files:** `src/app/[locale]/dashboard/api-keys/{create-key-dialog,roll-key-dialog,secret-once-dialog,actions}`, messages `api_keys`.
- **Steps:**
  1. Create offers `secret` and `publishable`. Restricted keys are listed, rolled and revoked, but not created here until Q3 is answered.
  2. Roll offers an overlap of 0, 24 hours (default) or 7 days, sent as `overlap_seconds`, and says when the old key stops.
  3. **The secret lives only in the state of the open dialog.** Not in the URL, storage, the TanStack Query cache, a toast, or a log. Refresh the list only after the dialog closes. Closing asks for confirmation until the user copies the secret or ticks "I stored it".
  4. The API has no idempotency key here, so a double submit creates two keys: disable the button while pending, and never repeat automatically except after `reauthentication_required`, which the API answers before it creates anything.
  5. When the response is lost, the key exists and its secret is gone. The error asks the user to check the list and revoke the unknown key.
- **Tests:** `CRT1` step-up, then one key. `CRT2` the secret is absent from the list and from any later action result. `CRT3` a double submit sends one request. `CRT4` a network failure is not retried. `CRT5` rolling a revoked or expired key maps 409. `CRT6` a publishable key opens no secret dialog.

### 09.20. Profile: change name _(waits for Q1)_

- **Labels:** `web`. **Depends on:** 09.4, 09.15. **Parallel with:** 09.18, 09.19.
- **Files:** `src/app/[locale]/dashboard/profile/{name-form,actions}`, `libs/sdk-web/src/client.ts` (`updateMe`), messages `profile`.
- **Tests:** `PRO4` success refreshes the shown name. `PRO5` 400 keeps the typed value.

### 09.21. Playwright acceptance suite

- **Goal:** acceptance criteria 2, 3 and 4 as automated tests against the local stack.
- **Labels:** `web`, `ci`. **Depends on:** 09.5 to 09.19 (not on the Q1 tasks).
- **Files:** `e2e/{global-setup,onboarding.spec,team-permissions.spec,session.spec,suspended.spec,locales.spec}.ts`, `e2e/support/{mailpit,accounts,session-cookie}.ts`, `playwright.config.ts`, `apps/web/README.md`.
- **Steps:**
  1. Setup takes the platform admin from `E2E_ADMIN_EMAIL` and `E2E_ADMIN_PASSWORD`, or runs `make bootstrap-admin` and sets the password with the printed token. `bootstrap-admin` fails when an admin already exists, so the message must say which variables to set.
  2. Each test creates its own users and merchants with random emails and documents. Read mail through Mailpit's API (`127.0.0.1:18025`), filtered by recipient, polling with a deadline. No sleeps.
  3. Document the environment: API with JWT keys, `RATE_LIMIT_LOGIN_PER_MIN` and `RATE_LIMIT_SIGNUP_PER_MIN` raised (defaults 10 and 5 per address would fail the suite), web app built with a test session password.
  4. Expire the access token by re-sealing the cookie with a past `accessTokenExpiresAt`; the 15-minute lifetime is a constant in the API.
- **Tests:** `E2E1` (AC2) sign up, verify through Mailpit, pending banner, approval in `/admin`, create a secret key, see it once, reload and find no secret. `E2E2` (AC3) invite a viewer, who accepts and sees no invite or key controls; replay the owner's captured invite request with the viewer's cookie and check that the API refuses it and no invitation exists. `E2E3` (AC4) two tabs load at the same moment with an expired access token; both stay signed in, and again after a second expiry. `E2E4` suspend from `/admin`: the open dashboard shows the suspended screen; after a forced expiry it shows login, with no loop. `E2E5` (AC5) every new page in `en`, `pt` and `es` renders without a missing-message key.

CI does not run Playwright until phase 17, which owns the Compose job. Until then, paste the local run into the PR.

### 09.22. Phase verification and docs

- **Labels:** `docs`. **Depends on:** all.
- **Files:** `AGENTS.md`, `README.md`, `apps/web/README.md`, `docs/security.md` (D9 row and the web session controls), `docs/specs/README.md` (status), `docs/roadmap.md` if it still describes the API-key login, this plan (usage report).
- **Steps:** run Section 8 from a clean stack, record the results, update the docs the spec lists, and fill the usage report.

---

## 5. Pre-mortem

It is February and the phase had to be rolled back. The six questions of `docs/specs/README.md`, with the top risks first.

### Top risks

| #   | What went wrong                                                                                                                           | Likelihood / impact | Mitigation                                                                                      | Test                     |
| --- | ----------------------------------------------------------------------------------------------------------------------------------------- | ------------------- | ----------------------------------------------------------------------------------------------- | ------------------------ |
| 1   | A refresh during render rotated the token and lost it. Users were signed out about every 15 minutes, only with real traffic                | High / high         | D1: refresh only in the proxy, write request and response cookies                               | `PRX2`, `PRX7`, `E2E3`   |
| 2   | Login and dashboard redirected to each other for a refused or suspended session                                                            | High / high         | Login redirects only after `/v1/me` succeeds; suspended is a screen, not a redirect             | `ACC1`, `SUS1`, `E2E4`   |
| 3   | An API restart signed everyone out                                                                                                        | Medium / high       | D2: `transient` keeps the session                                                               | `REF2`, `PRX5`           |
| 4   | Every user shared one rate limit, because the API saw only the BFF's address. Ten bad logins a minute locked everyone out                  | High / high         | Forward the client address, configured on both sides                                            | `IP1`, plus Section 7    |
| 5   | Passwords appeared in development logs                                                                                                    | Certain / medium    | `logging.serverFunctions: false`                                                                | manual check in 09.2     |
| 6   | An API key survived in old cookies                                                                                                        | Medium / high       | D4: allow-list parsing, proxy deletes unknown shapes                                            | `SES1`, `PRX6`, `D9G`    |
| 7   | A key was created on the wrong merchant after switching in another tab                                                                    | Medium / high       | `expectedMerchantId` in every mutation                                                          | `ACT1`                   |
| 8   | The switcher and the name form were built against routes that do not exist                                                                | Certain / medium    | Q1 gates four tasks; the rest does not wait                                                     | n/a                      |

### 5.1 State transitions, including repeats

| Flow            | Transition or repeat                                                                | Expected behavior                                                                        | Test             |
| --------------- | ----------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------- | ---------------- |
| Session         | none → signed in → refreshed → expired → signed in; logout twice; back after logout | Logout always clears the cookie; a second logout goes to login; pages are not cached     | `LOG3`, `PRX3`   |
| Merchant status | `pending` → `active` while the user is signed in                                    | The next page load drops the banner, because status is read per request                  | `E2E1`           |
| Merchant status | `active` → `suspended` → `active`                                                   | The table in Section 3                                                                   | `SUS1`, `E2E4`   |
| Verify link     | Opened twice, confirmed twice, opened by a scanner                                  | Opening has no effect; the second confirm answers 410                                    | `VER1`, `VER2`   |
| Invitation      | Accept, then open again; accept while signed in as someone else                     | 410; the current session survives a refused accept                                       | `INV2`, `INV3`   |
| API key         | Create, roll, roll again, revoke, revoke again                                      | 409 on rolling a revoked or expired key; a second revoke succeeds unchanged              | `CRT5`, `KEY2`   |
| Role            | Changed for yourself or for someone with an open page                               | Navigation follows on the next load; the API refuses at once                             | `ROL1`, `ACT3`   |
| Merchant        | Switch A → B → A                                                                    | Each switch replaces the pair and the merchant together                                  | `SWT1`           |
| Console         | Approve twice, or two admins at once                                                | 409 `invalid_status_transition`, shown as "already changed"                              | `PLT1`           |

### 5.2 Concurrency

| Concurrent operation                                             | Protection                                                                                                                                                                                                                                   | Test            |
| ---------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------- |
| Parallel requests with one expired token, same Next process      | Single-flight in `createRefresher`                                                                                                                                                                                                           | `REF1`, `E2E3`  |
| The same, across Next processes                                  | The API's row lock, single-flight and 10 s grace window (ADR-0005)                                                                                                                                                                            | `E2E3`          |
| The browser aborts the response that carries the new cookie      | The result is kept 60 s in the BFF; authenticated links do not prefetch. After 60 s the family is revoked and the user signs in again: accepted                                                                                               | `REF3`          |
| A refresh finishes after a switch, step-up or logout wrote the cookie | The last response wins. After a switch or a logout the old family is already revoked, so the effect ends within one access-token lifetime; after a step-up the user is asked for the password again. Accepted, because a lock would need shared state | documented in ADR-0007 |
| Two tabs, different active merchants                             | `expectedMerchantId`                                                                                                                                                                                                                         | `ACT1`          |
| Double submit on key creation                                    | Button disabled while pending; no automatic retry                                                                                                                                                                                            | `CRT3`, `CRT4`  |
| Layout and page both ask for the current user                    | React `cache()`: one `/v1/me` per request                                                                                                                                                                                                     | `ACC1`          |

### 5.3 Config defaults (read from the code)

| Setting                                                 | Default                                               | Source                                    | Effect on this phase                                                                                          |
| ------------------------------------------------------- | ----------------------------------------------------- | ----------------------------------------- | ------------------------------------------------------------------------------------------------------------- |
| `JWT_SIGNING_KEYS`, `JWT_ACTIVE_KID`                    | empty                                                 | `apps/api/.env.example:58-60`             | **With the defaults no user can sign in.** Today's API-key login hides this. README in 09.5                   |
| `IRIS_SESSION_PASSWORD`                                 | a public development value, also used in production   | `apps/web/src/lib/env.ts:9-12`            | Now protects refresh tokens. Refused in production (`ENV1`)                                                    |
| Cookie flags                                            | `httpOnly`, `sameSite=lax`, `secure` in production, `/` | `apps/web/src/lib/session.ts:15-24`     | Kept. `lax` is required: `strict` would drop the session when the user arrives from an email link             |
| iron-session TTL                                        | 14 days                                               | iron-session 9.0.1                        | Set to 7 days, the refresh-token lifetime                                                                     |
| `REFRESH_TOKEN_TTL`, `REFRESH_GRACE_WINDOW`             | `168h`, `10s`                                         | `apps/api/internal/config/config.go:87-88` | Unchanged                                                                                                    |
| Access-token lifetime                                   | 15 minutes, a constant                                | `libs/identity/infra/tokens/eddsa.go:24`  | Tests re-seal the cookie instead of waiting                                                                    |
| `TRUSTED_PROXIES`                                       | empty                                                 | `config.go:279`                           | The API ignores `X-Forwarded-For` until it is set                                                             |
| `RATE_LIMIT_LOGIN_PER_MIN`, `RATE_LIMIT_SIGNUP_PER_MIN` | 10, 5 per address (PR #114)                           | branch `feat/08.13b`                      | Raised for Playwright runs                                                                                     |
| `PUBLIC_WEB_URL`                                        | `http://localhost:3000`                               | `config.go:89`                            | Email links use `/en`; the page keeps the token when the user changes the language                             |
| `logging.serverFunctions`                               | `true` in development                                 | Next 16.4.6                               | Turned off in 09.2                                                                                             |

New settings: `IRIS_ADMIN_SESSION_COOKIE` (`iris_admin_session`) and `IRIS_TRUST_FORWARDED_FOR` (`false`). There is no feature flag: two login systems at once would keep D9 open.

### 5.4 Side effects before and after commit

| Flow                     | Order                                                    | When the second step fails                                                                                  | Test    |
| ------------------------ | -------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------- | ------- |
| Refresh                  | API rotates, then the browser stores the cookie          | Section 5.2, third row                                                                                      | `REF3`  |
| Login                    | API opens the session, then `/v1/me`, then the cookie    | No cookie is written; the unused family expires. The user tries again                                       | `LOG1`  |
| Invitation accept        | API joins the merchant, then the BFF writes the session  | The membership exists. Opening the link again answers 410 and points to sign in                             | `INV3`  |
| Create or roll a key     | API creates, then the browser shows the secret           | The key exists, the secret is lost. The message asks to revoke it                                           | `CRT4`  |
| Password change or reset | API revokes every family, then the cookie is cleared     | The next refresh is rejected and clears it                                                                  | `PRO1`  |
| Invitation email         | API commits, then sends mail                             | The invitation exists. Copy says "created"; revoke and invite again                                         | `TEAM1` |

### 5.5 Permission and principal combinations

| Caller                                   | Dashboard pages                                       | Team              | API keys                | Audit log         | `/admin`                           |
| ---------------------------------------- | ----------------------------------------------------- | ----------------- | ----------------------- | ----------------- | ---------------------------------- |
| Anonymous                                | login with `next`                                     | same              | same                    | same              | admin login                        |
| `owner`, `admin`                         | all                                                   | all; not on owner | all                     | read              | generic login error                |
| `developer`                              | all, no capture                                       | `NoAccess`        | all                     | read              | generic login error                |
| `operations`                             | all                                                   | `NoAccess`        | `NoAccess`              | `NoAccess`        | generic login error                |
| `risk_analyst`, `viewer`                 | read only                                             | `NoAccess`        | `NoAccess`              | `NoAccess`        | generic login error                |
| Any role, `pending` merchant             | banner, no payment call                               | as the role       | as the role             | as the role       | generic login error                |
| Any role, `suspended` merchant           | suspended screen                                      | suspended screen  | suspended screen        | suspended screen  | generic login error                |
| Platform admin with no membership        | generic login error                                   | n/a               | n/a                     | n/a               | all                                |
| Person with both                         | dashboard cookie                                      | as the role       | as the role             | as the role       | admin cookie, independent          |
| Direct Server Action without permission  | n/a                                                   | 403 from the API  | 403 from the API        | n/a               | 401 or 403 from the API            |

The rows come from the matrix in `libs/identity/domain/rbac.go`; the web app must not copy it. Tests use permission lists, not role names: `NAV1`, `TEAM2`, `KEY3`, `AUL3`, `ADM2`, `E2E2`. API keys no longer reach the web app at all.

### 5.6 What the phase removes

| Removed                                                                 | Where                                                  | Task  |
| ----------------------------------------------------------------------- | ------------------------------------------------------ | ----- |
| `session.apiKey`, `session.merchant`, `requireSession`                  | `apps/web/src/lib/session.ts`                          | 09.5  |
| API-key form, its action and the `login.errors.prefix` style messages   | `src/app/[locale]/login/`, `messages/*.json`           | 09.5  |
| SDK `apiKey` option and `withApiKey`                                    | `libs/sdk-web/src/client.ts`                           | 09.5  |
| The `.catch(() => [])` that hides API failures on the overview          | `src/app/[locale]/dashboard/page.tsx:21`               | 09.5  |
| README steps that sign in with an `irk_` key; two outdated e2e checks   | `README.md`, `apps/web/README.md`, `e2e/landing.spec.ts` | 09.5 |
| The `AGENTS.md` bullet "The dashboard posts the key to a server action" | `AGENTS.md`                                            | 09.5  |

API keys themselves, `irisctl` and the bearer routes stay.

### 5.7 Cookie, CSRF and server-rendering checklist

Reviewers check every web PR against this list.

- **CSRF:** mutations are Server Actions only. No route handler, no `GET` that changes state. Do not set `serverActions.allowedOrigins`. One accepted exception: the proxy deletes the cookie on `login?reason=session_ended`, so a hostile link can sign a user out of this browser, and nothing else.
- **Cookies:** written only by the proxy and by Server Actions. Always replaced whole, never merged.
- **Boundary:** modules that touch tokens import `server-only`. No token in props, action results, URLs, `next`, error messages or logs.
- **Open redirect:** every `next` goes through `safeNext`.
- **Caching:** API calls use `cache: 'no-store'` (the SDK already does). No `use cache` and no `unstable_cache` on user data. Pages behind a session stay dynamic.
- **Authorization:** each page and each action checks for itself. A layout is not a guard.
- **Control flow:** `unstable_rethrow` comes first in every `catch` that can see a `redirect` or `notFound`.
- **Links from email:** opening them has no side effect.

## 6. Acceptance criteria to task map

| AC  | Criterion                                                                                          | Tasks                              | Tests                             |
| --- | -------------------------------------------------------------------------------------------------- | ---------------------------------- | --------------------------------- |
| 1   | No API key secret is read or stored for authentication                                              | 09.5                               | `D9G`, `SES1`, `PRX6`             |
| 2   | Sign up, verify through Mailpit, pending banner, approval, secret key seen once                     | 09.6, 09.8, 09.10, 09.16, 09.19    | `E2E1`, `CRT2`                    |
| 3   | A viewer accepts an invitation, sees no controls, and a direct call is refused by the API           | 09.8, 09.9, 09.12, 09.13           | `E2E2`, `ACT3`                    |
| 4   | Two tabs with an expired access token do not log the user out                                       | 09.2, 09.5                         | `E2E3`, `REF1`, `PRX2`            |
| 5   | Every page renders in `/en`, `/pt` and `/es`; typecheck and tests pass                              | all web tasks                      | `E2E5`, `I18N1`, CI job `web`     |

| Spec scope item             | Tasks                                                                                  |
| --------------------------- | -------------------------------------------------------------------------------------- |
| 1 Session in the BFF        | 09.2, 09.5                                                                             |
| 2 Token refresh             | 09.2, 09.5                                                                             |
| 3 Pages                     | 09.5 to 09.9, 09.12 to 09.15, 09.17 to 09.20 (switcher and name wait for Q1)           |
| 4 Platform console          | 09.10, 09.16                                                                           |
| 5 Permission-aware UI       | 09.8 and every page task                                                               |
| 6 Step-up flow              | 09.11, used by 09.18 and 09.19                                                         |
| Phase 08 follow-up: suspended | 09.5, 09.17, 09.21                                                                   |

## 7. Rollback

- **No database migration in this phase**, so every PR can be reverted alone. Revert in reverse dependency order.
- **Reverting 09.5** restores the API-key login. Both versions treat the other's cookie as signed out, so nobody gets an error; everyone signs in once more. It also reopens D9, so prefer a forward fix unless sign-in is broken.
- **Reverting 09.3 or 09.4** requires reverting 09.17 or 09.20 first. The routes are additive.
- **Ending every session at once:** change `IRIS_SESSION_PASSWORD`. The refresh families stay valid in the API but nobody can present them.
- **Signals after 09.5 merges:** the API security event `refresh_token_reused` should stay near zero for normal use. A steady rate means the proxy is losing cookies (risk 1). A rise in 429 `rate_limited` on login means the client address is not reaching the API (risk 4).
- **Before exposing the app beyond localhost:** set `IRIS_SESSION_PASSWORD`, `IRIS_TRUST_FORWARDED_FOR` and `TRUSTED_PROXIES`, then check that failed logins from two addresses are counted separately.

## 8. Phase verification (09.22)

```bash
make nuke && make bootstrap && make migrate
make test && make lint && make gen-contracts-check
make -C apps/web typecheck && make -C apps/web test && make -C apps/web build
make -C apps/web e2e
```

`make nuke` deletes the local volumes; run it only on a disposable stack. The e2e run needs the environment described in 09.21. Expected: every command exits 0 and Playwright reports no skipped test. Then read the API and web logs of the e2e run and confirm they contain no password, token, key secret or raw email.

## 9. Open questions for the owner

1. **Two missing routes (blocks 09.3, 09.4, 09.17 and 09.20).** The spec asks for a merchant switcher and a profile name "using the phase 08 API", but no route lists the caller's memberships or changes the name. **Recommendation:** approve `GET /v1/me/memberships` and `PATCH /v1/me`, both `ScopeSelf` and additive, and record them in to-be section 12.1. Alternative: move the switcher and the name to a later phase.
2. **Suspended merchants (does not block).** This plan keeps `/v1/me` at 403 `merchant_not_active` and renders a screen in the BFF (Section 3). **Recommendation:** confirm. Alternative: `/v1/me` answers 200 with `status = suspended`, which needs a change to spec 08.
3. **Creating restricted keys in the dashboard (does not block).** The API refuses the scopes only people may hold and does not publish the allowed list, so a scope picker would either offer choices that fail or copy the matrix, which the spec forbids. **Recommendation:** ship `secret` and `publishable` now and leave restricted keys to `irisctl` until the API lists the grantable scopes.
4. **No way to resend a verification email (does not block).** A user whose 24-hour link expired cannot verify, sign in, or sign up again with the same email. **Recommendation:** a small phase 08 follow-up route that always answers 202.

## 10. Assumptions

- **A1.** #114 and #115 merge before wave A starts, with the `/v1/me` shape read from branch `feat/08.13b-rate-limit-wiring-and-me`. If the shape changes in review, 09.1 follows the merged contract.
- **A2.** One Next.js process and one API process, as in local development. More replicas stay correct through ADR-0005, but `concurrent_refresh` becomes more common, and the 60 s result cache is per process.
- **A3.** Playwright runs locally in this phase; phase 17 adds it to CI.
- **A4.** Current components and tokens only; the visual redesign is phase 18.
- **A5.** Ownership transfer has an API route but is not in the phase 09 spec, so it gets no screen.

## 11. Usage report

Filled in 09.22 from the run metrics of each pull request.

| Task | Role | Model | Tokens | Duration | Fix rounds | Cause of the fix round |
| ---- | ---- | ----- | ------ | -------- | ---------- | ---------------------- |
