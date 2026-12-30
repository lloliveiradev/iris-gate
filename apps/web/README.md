# apps/web

Merchant dashboard and marketing landing page. Next.js 16 (App Router, React 19) talks to `apps/api` through `@iris-gate/sdk-web`. Payment and identity rules stay in `libs/`; this app renders screens, holds the session, and maps form fields onto the HTTP contract.

The API must already be on `http://localhost:8080`. From the repo root:

```bash
make -C apps/web dev
```

Open [http://localhost:3000/en](http://localhost:3000/en). Webpack is the default because Turbopack is heavy on machines with 16 GB of RAM or less. `make dev-turbopack` opts into it. The Makefile sets `NEXT_TELEMETRY_DISABLED=1`. There is no Dockerfile.

## Screens

Locales are `en`, `pt`, and `es`. The default is `en`. `src/proxy.ts` applies the `next-intl` prefix, so every page lives under `/[locale]`, and refreshes the session. `<html lang>` uses `pt-BR`, `en`, and `es`.

| Route                                      | What it does                                                    |
| ------------------------------------------ | --------------------------------------------------------------- |
| `/[locale]`                                | Landing: hero, integration, monitoring, reporting, testimonials |
| `/[locale]/login`                          | Email and password                                              |
| `/[locale]/dashboard`                      | Overview for the signed-in merchant: recent intents, totals     |
| `/[locale]/dashboard/payment-intents`      | Table (TanStack Table)                                          |
| `/[locale]/dashboard/payment-intents/new`  | Create an intent                                                |
| `/[locale]/dashboard/payment-intents/[id]` | Detail, plus authorize and capture                              |

A missing or unknown locale 404s. Visiting `/` redirects to the default locale.

The dashboard is `force-dynamic`, and every page starts with `requireDashboardUser()` (`src/lib/auth/current-user.ts`), which resolves the caller through `GET /v1/me`. The layout is not a guard: it does not run again on a client navigation. The marketing pages stay public.

## Session and API calls

Login is a server action (`login/actions.ts`): `POST /v1/auth/login`, then `GET /v1/me`, then a new session cookie, then a redirect to `next` when it is a page of this app. Logout calls the API best effort and always clears the cookie. Signing in locally needs a signing key in the API and a user; see [Sign in to the dashboard](../../README.md#sign-in-to-the-dashboard).

The cookie is `iris_session` (`IRIS_SESSION_COOKIE`), `httpOnly`, `sameSite=lax`, valid for 7 days, and `secure` only when `NODE_ENV=production`. It holds the access token, the refresh token, the access expiry and the merchant id, nothing else. Merchant name, status and permissions come from `/v1/me` on each request.

`src/proxy.ts` refreshes the access token 60 s before it expires, and nothing else does ([ADR-0007](../../docs/adr/0007-bff-session-and-refresh.md)). What the user sees when something is wrong:

| State                                         | Result                                                      |
| --------------------------------------------- | ----------------------------------------------------------- |
| No session                                    | login, with `next`                                          |
| The API refuses the session                   | login with "Your session ended"; the cookie is deleted      |
| The merchant is suspended                     | a full-page screen with Sign out; no payment call           |
| The API is down or the refresh cannot be done | "Temporarily unavailable" with a retry; the session is kept |

Server code uses two clients in `src/lib/api-client.ts`. Both forward `X-Forwarded-For` when `IRIS_TRUST_FORWARDED_FOR=true`:

- `publicClient()` — no credential
- `authenticatedClient()` — access token taken from the session

Browser components never see a token. Lists and mutations go through server actions; TanStack Query in `src/lib/queries/payment-intents.ts` calls those actions and invalidates `['payment-intents']` after authorize or capture.

The create form takes a decimal amount (comma or dot), an ISO-4217 currency (default `BRL`), a `card_token` of at least 8 characters, and an optional description. The action converts the amount to cents with `Math.round(reais * 100)` and sends a fresh `Idempotency-Key` (`crypto.randomUUID()`) on every submit, so two submits create two intents.

## Layout

```text
src/app/[locale]/     routes, server actions next to the screens
src/components/ui/    shadcn (new-york, neutral, lucide)
src/components/       landing, dashboard sidebar, data-table, theme, locale switcher
src/lib/              env, session, API clients, money/date formatting, query hooks
src/i18n/             routing and locale tags
messages/             en.json, pt.json, es.json — same key tree in all three
e2e/                  Playwright
```

Path alias is `@/`. Tailwind 4 is wired from `src/app/globals.css`. Theme light/dark is a class on the document, toggled from `src/components/theme/`.

Visible copy goes through `next-intl`. Add a key to all three files under `messages/`. Money and dates: `pt` formats as `pt-BR`, `en` as `en-US`, `es` as `es-MX`. `formatMoney()` without a locale still formats as `pt-BR`.

## Environment

| Variable                   | Default                                                  |
| -------------------------- | -------------------------------------------------------- |
| `IRIS_API_BASE_URL`        | `http://localhost:8080`                                  |
| `IRIS_SESSION_PASSWORD`    | a dev-only string of 32+ characters                      |
| `IRIS_SESSION_COOKIE`      | `iris_session`                                           |
| `IRIS_SITE_URL`            | `http://localhost:3000` (canonical and Open Graph links) |
| `IRIS_TRUST_FORWARDED_FOR` | `false`: the incoming `X-Forwarded-For` is not forwarded |

The default session password works only outside production. With `NODE_ENV=production`, `make start` included, set `IRIS_SESSION_PASSWORD` to a private value or sign-in fails. `next build` does not need it.

For the API rate limits to count the real client, a deployment needs both halves: an edge proxy that appends to `X-Forwarded-For` plus `IRIS_TRUST_FORWARDED_FOR=true` here, and the address of this app in `TRUSTED_PROXIES` of `apps/api`. Without the proxy, leave the flag off: the browser would control the header.

## Commands

Run from the repo root. `make -C apps/web <target>` matches `yarn` in this workspace.

| Target            | Effect                                                                                                                     |
| ----------------- | -------------------------------------------------------------------------------------------------------------------------- |
| `dev`             | `next dev --webpack -p 3000`                                                                                               |
| `dev-turbopack`   | `next dev --turbopack -p 3000`                                                                                             |
| `build` / `start` | production build, then `next start -p 3000`                                                                                |
| `lint`            | ESLint flat config                                                                                                         |
| `typecheck`       | `next typegen` and `tsc --noEmit`                                                                                          |
| `test`            | Vitest. The include pattern is `src/**/*.test.ts`; shared fakes are in `src/test-support/`                                 |
| `e2e`             | Playwright (Chromium). `webServer` runs `yarn start`, so build first or export `E2E_BASE_URL` to an already running server |
| `clean`           | drops `.next`, Playwright output, and this app's `node_modules`                                                            |

Playwright today checks the English landing headline, the redirect from `/dashboard` to `/login`, and that the email and password fields are required.

## Boundaries

- Do not reimplement authorize, capture, or API-key hashing here. Call `@iris-gate/sdk-web` from a server action.
- Do not put a token in props, an action result, a URL, `localStorage`, or a log line. Do not accept an API key for sign-in.
- Start every dashboard page with `requireDashboardUser()`, and every `catch` around an API call in a dashboard Server Action with `settleAccessFailure(err)`.
- A new screen needs the route under `src/app/[locale]/`, strings in `en` / `pt` / `es`, and a dashboard link only if it should sit behind the session.
- Plans for this app (i18n, tables) live with every other plan in [`docs/plans/`](../../docs/plans/). The design system for this app (tokens, components, accessibility) is in [`docs/design/design-system/`](../../docs/design/design-system/).
