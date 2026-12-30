import { sealData } from 'iron-session';
import { NextRequest, type NextResponse } from 'next/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { env, sessionPassword } from '@/lib/env';
import {
  sealDashboardSession,
  sealPlatformSession,
  unsealDashboardSession,
  unsealPlatformSession,
} from '@/lib/session';
import {
  apiDown,
  dashboardSession,
  FAKE_ACCESS_NEXT,
  FAKE_LEGACY_CREDENTIAL,
  FAKE_REFRESH,
  FAKE_REFRESH_NEXT,
  FIFTEEN_MINUTES_MS,
  MERCHANT_ID,
  NEXT_PAIR,
  platformSession,
  problem,
  stubApi,
} from '@/test-support/fakes';

const REFRESH_ROUTE = 'POST /v1/auth/refresh';
const COOKIE = env.sessionCookieName;
const ADMIN_COOKIE = env.adminSessionCookieName;
const NOW = Date.UTC(2026, 11, 30, 12, 0, 0);

const FRESH = { accessTokenExpiresAt: NOW + FIFTEEN_MINUTES_MS };
const NEAR_EXPIRY = { accessTokenExpiresAt: NOW + 30_000 };
const EXPIRED = { accessTokenExpiresAt: NOW - 1 };

const refusedRefresh = () => problem(401, 'invalid_token');

interface Visit {
  cookie?: string;
  adminCookie?: string;
  method?: string;
  headers?: Record<string, string>;
}

/** Loads the proxy again on each visit, because it keeps refreshed pairs in memory. */
async function visit(
  path: string,
  { cookie, adminCookie, method, headers }: Visit = {},
): Promise<NextResponse> {
  vi.resetModules();
  const { default: proxy } = await import('./proxy');
  const request = new NextRequest(`http://localhost:3000${path}`, { method, headers });
  if (cookie !== undefined) request.cookies.set(COOKIE, cookie);
  if (adminCookie !== undefined) request.cookies.set(ADMIN_COOKIE, adminCookie);
  return proxy(request);
}

const sealed = (times: { accessTokenExpiresAt: number }) =>
  sealDashboardSession(dashboardSession(times));

const sealedAdmin = (times: { accessTokenExpiresAt: number }) =>
  sealPlatformSession(platformSession(times));

/** Value of a header as the page will see it, after the proxy overrode the request. */
function forwarded(response: NextResponse, name: string): string | null {
  return response.headers.get(`x-middleware-request-${name}`);
}

function forwardedSession(response: NextResponse) {
  const value = new RegExp(`${COOKIE}=([^;]+)`).exec(forwarded(response, 'cookie') ?? '')?.[1];
  return value === undefined ? undefined : unsealDashboardSession(decodeURIComponent(value));
}

function expectDeleted(response: NextResponse, name = COOKIE) {
  expect(response.cookies.get(name)).toMatchObject({
    value: '',
    path: '/',
    httpOnly: true,
    sameSite: 'lax',
    maxAge: 0,
  });
}

function expectRendered(response: NextResponse) {
  expect(response.headers.get('x-middleware-next')).toBe('1');
}

beforeEach(() => {
  vi.useFakeTimers({ now: NOW, toFake: ['Date'] });
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('PRX1 fresh token', () => {
  it('does not refresh and does not touch the cookie', async () => {
    const calls = stubApi({});

    const response = await visit('/en/dashboard', { cookie: await sealed(FRESH) });

    expect(calls).toHaveLength(0);
    expectRendered(response);
    expect(response.cookies.get(COOKIE)).toBeUndefined();
  });

  it('does not refresh outside the session paths', async () => {
    const calls = stubApi({});

    const response = await visit('/en/login', { cookie: await sealed(EXPIRED) });

    expect(calls).toHaveLength(0);
    expect(response.cookies.get(COOKIE)).toBeUndefined();
  });
});

describe('PRX2 near expiry', () => {
  const NEXT_SESSION = {
    accessToken: FAKE_ACCESS_NEXT,
    refreshToken: FAKE_REFRESH_NEXT,
    accessTokenExpiresAt: NOW + FIFTEEN_MINUTES_MS,
    merchantId: MERCHANT_ID,
  };

  it('sends the new session to the page and to the browser', async () => {
    const calls = stubApi({ [REFRESH_ROUTE]: () => Response.json(NEXT_PAIR) });

    const response = await visit('/en/dashboard', { cookie: await sealed(NEAR_EXPIRY) });

    expect(calls.map(({ body }) => body)).toEqual([{ refresh_token: FAKE_REFRESH }]);
    expectRendered(response);
    await expect(forwardedSession(response)).resolves.toEqual(NEXT_SESSION);
    const cookie = response.cookies.get(COOKIE);
    await expect(unsealDashboardSession(cookie?.value ?? '')).resolves.toEqual(NEXT_SESSION);
    expect(cookie).toMatchObject({
      httpOnly: true,
      sameSite: 'lax',
      path: '/',
      maxAge: 7 * 24 * 60 * 60,
    });
  });

  it('keeps the original issue time when serving a cached pair late in the 60 s window', async () => {
    const calls = stubApi({ [REFRESH_ROUTE]: () => Response.json(NEXT_PAIR) });
    const oldCookie = await sealed(NEAR_EXPIRY);

    vi.resetModules();
    const { default: proxy } = await import('./proxy');

    const firstRequest = new NextRequest('http://localhost:3000/en/dashboard');
    firstRequest.cookies.set(COOKIE, oldCookie);
    await proxy(firstRequest);

    vi.advanceTimersByTime(50_000);

    const retryRequest = new NextRequest('http://localhost:3000/en/dashboard');
    retryRequest.cookies.set(COOKIE, oldCookie);
    const retryResponse = await proxy(retryRequest);

    expect(calls).toHaveLength(1);
    const cookie = retryResponse.cookies.get(COOKIE);
    await expect(unsealDashboardSession(cookie?.value ?? '')).resolves.toEqual(NEXT_SESSION);
  });
});

describe('PRX3 rejected page request', () => {
  it('deletes the cookie and goes to login with next', async () => {
    stubApi({ [REFRESH_ROUTE]: refusedRefresh });

    const response = await visit('/pt/dashboard/payment-intents?status=failed', {
      cookie: await sealed(EXPIRED),
    });

    expect(response.status).toBe(303);
    const location = new URL(response.headers.get('location') ?? '');
    expect(location.pathname).toBe('/pt/login');
    expect(Object.fromEntries(location.searchParams)).toEqual({
      reason: 'session_ended',
      next: '/pt/dashboard/payment-intents?status=failed',
    });
    expectDeleted(response);
  });
});

describe('PRX4 rejected Server Action', () => {
  it('passes through without a session', async () => {
    stubApi({ [REFRESH_ROUTE]: refusedRefresh });

    const response = await visit('/en/dashboard', {
      cookie: await sealed(EXPIRED),
      method: 'POST',
      headers: { 'next-action': 'fake-action-id' },
    });

    expectRendered(response);
    expect(forwardedSession(response)).toBeUndefined();
    expectDeleted(response);
  });
});

describe('PRX5 transient failure', () => {
  it.each([
    ['concurrent refresh', () => problem(409, 'concurrent_refresh')],
    ['rate limit', () => problem(429, 'rate_limited')],
    ['server error', () => problem(500, 'internal_error')],
    ['API down', apiDown],
  ])('keeps the session on %s', async (_case, answer) => {
    const calls = stubApi({ [REFRESH_ROUTE]: answer });

    const response = await visit('/en/dashboard', { cookie: await sealed(EXPIRED) });

    expect(calls).toHaveLength(1);
    expectRendered(response);
    expect(response.cookies.get(COOKIE)).toBeUndefined();
    await expect(forwardedSession(response)).resolves.toEqual(dashboardSession(EXPIRED));
  });
});

describe('PRX6 cookie that is not a session', () => {
  it('deletes a phase 08 cookie without calling the API', async () => {
    const calls = stubApi({});
    const phase08 = await sealData(
      { apiKey: FAKE_LEGACY_CREDENTIAL, merchant: { id: MERCHANT_ID } },
      { password: sessionPassword() },
    );

    const response = await visit('/en/dashboard', { cookie: phase08 });

    expect(calls).toHaveLength(0);
    expectRendered(response);
    expect(forwardedSession(response)).toBeUndefined();
    expectDeleted(response);
  });

  it('deletes a cookie that cannot be unsealed', async () => {
    stubApi({});

    expectDeleted(await visit('/en/dashboard', { cookie: 'not-a-seal' }));
  });
});

describe('PRX7 locale redirect', () => {
  it('keeps the Set-Cookie of a refreshed session', async () => {
    stubApi({ [REFRESH_ROUTE]: () => Response.json(NEXT_PAIR) });

    const response = await visit('/EN/dashboard', { cookie: await sealed(NEAR_EXPIRY) });

    expect(new URL(response.headers.get('location') ?? '').pathname).toBe('/en/dashboard');
    const session = await unsealDashboardSession(response.cookies.get(COOKIE)?.value ?? '');
    expect(session?.refreshToken).toBe(FAKE_REFRESH_NEXT);
  });
});

describe('PRX8 rejected session on an invitation page', () => {
  it('deletes the cookie and still renders the page', async () => {
    stubApi({ [REFRESH_ROUTE]: refusedRefresh });

    const response = await visit('/en/invitations/fake-invitation', {
      cookie: await sealed(EXPIRED),
    });

    expectRendered(response);
    expect(forwardedSession(response)).toBeUndefined();
    expectDeleted(response);
  });
});

describe('PRX9 path header', () => {
  it.each(['/en/dashboard?tab=recent', '/en/login', '/en', '/en/%E0%A4%A'])(
    'overwrites a client value on %s',
    async (path) => {
      const response = await visit(path, { headers: { 'x-iris-path': '/en/attacker' } });

      expect(forwarded(response, 'x-iris-path')).toBe(path);
      expect(response.headers.get('x-middleware-override-headers')).toContain('x-iris-path');
    },
  );
});

describe('ADM1 each path uses its own cookie', () => {
  it('refreshes the admin session under /admin and leaves the dashboard one alone', async () => {
    const calls = stubApi({ [REFRESH_ROUTE]: () => Response.json(NEXT_PAIR) });

    const response = await visit('/en/admin?status=pending', {
      cookie: await sealed(EXPIRED),
      adminCookie: await sealedAdmin(NEAR_EXPIRY),
    });

    expect(calls).toHaveLength(1);
    expectRendered(response);
    expect(response.cookies.get(COOKIE)).toBeUndefined();
    const written = response.cookies.get(ADMIN_COOKIE)?.value ?? '';
    await expect(unsealPlatformSession(written)).resolves.toEqual({
      accessToken: FAKE_ACCESS_NEXT,
      refreshToken: FAKE_REFRESH_NEXT,
      accessTokenExpiresAt: NOW + FIFTEEN_MINUTES_MS,
    });
    expect(forwarded(response, 'cookie')).toContain(
      `${ADMIN_COOKIE}=${encodeURIComponent(written)}`,
    );
  });

  it.each(['/en/dashboard', '/en/invitations/fake-invitation'])(
    'does not touch the admin session on %s',
    async (path) => {
      const calls = stubApi({});

      const response = await visit(path, {
        cookie: await sealed(FRESH),
        adminCookie: await sealedAdmin(EXPIRED),
      });

      expect(calls).toHaveLength(0);
      expect(response.cookies.get(ADMIN_COOKIE)).toBeUndefined();
    },
  );

  it('sends a rejected admin session to the admin login with next', async () => {
    stubApi({ [REFRESH_ROUTE]: refusedRefresh });

    const response = await visit('/pt/admin?q=acme', {
      cookie: await sealed(FRESH),
      adminCookie: await sealedAdmin(EXPIRED),
    });

    expect(response.status).toBe(303);
    const location = new URL(response.headers.get('location') ?? '');
    expect(location.pathname).toBe('/pt/admin/login');
    expect(Object.fromEntries(location.searchParams)).toEqual({
      reason: 'session_ended',
      next: '/pt/admin?q=acme',
    });
    expectDeleted(response, ADMIN_COOKIE);
    expect(response.cookies.get(COOKIE)).toBeUndefined();
  });

  it('renders the admin login without a refresh or a redirect', async () => {
    const calls = stubApi({});

    const response = await visit('/en/admin/login', { adminCookie: await sealedAdmin(EXPIRED) });

    expect(calls).toHaveLength(0);
    expectRendered(response);
    expect(response.cookies.get(ADMIN_COOKIE)).toBeUndefined();
  });

  it('deletes only the admin cookie on the admin login after a refused session', async () => {
    const response = await visit('/en/admin/login?reason=session_ended', {
      cookie: await sealed(FRESH),
      adminCookie: await sealedAdmin(FRESH),
    });

    expectRendered(response);
    expectDeleted(response, ADMIN_COOKIE);
    expect(response.cookies.get(COOKIE)).toBeUndefined();
  });
});

describe('login after a refused session', () => {
  it('deletes the cookie when the page is opened with reason=session_ended', async () => {
    const response = await visit('/en/login?reason=session_ended', { cookie: await sealed(FRESH) });

    expectRendered(response);
    expect(forwardedSession(response)).toBeUndefined();
    expectDeleted(response);
  });

  it('leaves the cookie to the login action on a POST', async () => {
    const response = await visit('/en/login?reason=session_ended', {
      cookie: await sealed(FRESH),
      method: 'POST',
    });

    expect(response.cookies.get(COOKIE)).toBeUndefined();
  });
});
