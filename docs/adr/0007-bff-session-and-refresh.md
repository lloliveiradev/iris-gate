# ADR-0007 — Dashboard session and token refresh in the BFF

- **Status:** Proposed
- **Date:** 2026-12-30
- **Deciders:** project owner, web engineering
- **Related:** [`0005-refresh-token-race-handling.md`](0005-refresh-token-race-handling.md), [`../specs/phase-09-dashboard-console-access.md`](../specs/phase-09-dashboard-console-access.md), [`../plans/2026-12-29-phase-09-dashboard-console-access.md`](../plans/2026-12-29-phase-09-dashboard-console-access.md) (section 3)

## Context

Until phase 09 the dashboard signed in with the merchant's secret API key and kept it in the session cookie (defect D9). Now people sign in with an email and a password, and `apps/web` holds their token pair as a backend for frontend. The access token lives 15 minutes. The refresh token is single-use, and presenting a used one after the 10 s grace window revokes the whole session family (ADR-0005).

A Next.js Server Component cannot write cookies. A refresh made while rendering would rotate the token and lose the new one, and the user would be signed out on the next refresh.

## Decision

### 1. Only `src/proxy.ts` refreshes

The proxy runs before every page and every Server Action. For `/<locale>/dashboard` and `/<locale>/invitations` it refreshes when the access token expires within 60 s, then writes the new session to the request cookie, which the render reads, and to the response cookie, which the browser stores. Nothing else calls `POST /v1/auth/refresh`. Inside one process, concurrent requests with the same token share one call, and the result is kept for 60 s for a browser that aborted the response carrying it.

### 2. A refresh has three outcomes

| Outcome     | When                                                           | What the proxy does                                                                                                                                                         |
| ----------- | -------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `refreshed` | 200                                                            | Writes the new pair to the request and to the response                                                                                                                      |
| `rejected`  | 401 `invalid_token` or `refresh_token_reused`, 400             | Deletes the cookie. A dashboard page goes to login with `next`; a Server Action passes through without a session and redirects by itself; an invitation page renders anyway |
| `transient` | 409 `concurrent_refresh`, 429, 5xx, network error, 5 s timeout | Keeps the cookie and passes through. An access token that has already expired shows "temporarily unavailable"                                                               |

The API being down never signs anyone out, and no refresh is retried in a loop.

### 3. One cookie per audience

The dashboard uses `IRIS_SESSION_COOKIE` (default `iris_session`). The platform console gets its own cookie in task 09.10. Neither reads the other's.

### 4. The session is an allow-list

It holds `accessToken`, `refreshToken`, `accessTokenExpiresAt` and `merchantId`. Reading a cookie copies only these fields and treats any other shape as no session, so a phase 08 cookie, with its API key, is deleted on the first visit. Merchant name, status and permissions come from `GET /v1/me` on each request. The seal and the cookie last 7 days, the lifetime of the refresh token. Production refuses the built-in `IRIS_SESSION_PASSWORD`.

## Consequences

- A login page never trusts the presence of a cookie. It redirects only after `/v1/me` answers, so a refused session cannot loop between login and dashboard.
- `GET /<locale>/login?reason=session_ended` deletes the cookie. A hostile link can sign a user out of that browser, and nothing else. Accepted.
- **A refresh that finishes after a login, logout, merchant switch or step-up wrote the cookie wins, because the last response wins.** After a logout or a switch the old family is already revoked, so the effect ends within one access-token lifetime. After a step-up the user is asked for the password again. Accepted: preventing it needs state shared between processes.
- A browser that loses the new cookie and returns after more than 60 s presents a used token, and the family is revoked. The user signs in again. Authenticated links do not prefetch, which removes the most common way to abort such a response.
- The 60 s cache is per process. With several web replicas the API's row lock and grace window still protect the session, and `concurrent_refresh` becomes more common.

## Alternatives considered

- **Refresh during render or in the API client:** loses the rotated token, as described above.
- **Refresh in a route handler called by the browser:** needs client code on every page and a retry of every failed action.
- **Sessions in a server-side store:** would allow locking and instant revocation, but adds a store to run. The API can already revoke the family.
