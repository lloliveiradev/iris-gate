import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readDashboardSession, writeDashboardSession } from '@/lib/session';
import {
  apiDown,
  dashboardSession,
  FAKE_ACCESS,
  FAKE_ACCESS_NEXT,
  FAKE_EMAIL,
  FAKE_PASSWORD,
  FAKE_REFRESH_NEXT,
  FIFTEEN_MINUTES_MS,
  ME,
  MERCHANT_ID,
  NEXT_PAIR,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { loginAction, logoutAction } from './actions';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const LOGIN_ROUTE = 'POST /v1/auth/login';
const LOGOUT_ROUTE = 'POST /v1/auth/logout';
const ME_ROUTE = 'GET /v1/me';
const NOW = Date.UTC(2026, 11, 30, 12, 0, 0);

function submit(fields: Record<string, string> = {}) {
  const form = new FormData();
  const values = { email: FAKE_EMAIL, password: FAKE_PASSWORD, ...fields };
  for (const [name, value] of Object.entries(values)) form.set(name, value);
  return loginAction(undefined, form);
}

beforeEach(() => {
  vi.useFakeTimers({ now: NOW, toFake: ['Date'] });
  startRequest();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('login', () => {
  it('stores a new session and opens the dashboard', async () => {
    const calls = stubApi({
      [LOGIN_ROUTE]: () => Response.json(NEXT_PAIR),
      [ME_ROUTE]: () => Response.json(ME),
    });

    await expect(redirectOf(() => submit())).resolves.toBe('/en/dashboard');

    expect(calls[0]?.body).toEqual({
      email: FAKE_EMAIL,
      password: FAKE_PASSWORD,
      audience: 'iris-dashboard',
    });
    expect(calls[1]?.headers.get('authorization')).toBe(`Bearer ${FAKE_ACCESS_NEXT}`);
    await expect(readDashboardSession()).resolves.toEqual({
      accessToken: FAKE_ACCESS_NEXT,
      refreshToken: FAKE_REFRESH_NEXT,
      accessTokenExpiresAt: NOW + FIFTEEN_MINUTES_MS,
      merchantId: MERCHANT_ID,
    });
  });

  it('signs in when the merchant is suspended between the two calls', async () => {
    stubApi({
      [LOGIN_ROUTE]: () => Response.json(NEXT_PAIR),
      [ME_ROUTE]: () => problem(403, 'merchant_not_active'),
    });

    await expect(redirectOf(() => submit())).resolves.toBe('/en/dashboard');
    await expect(readDashboardSession()).resolves.toMatchObject({ merchantId: MERCHANT_ID });
  });

  it('replaces an existing session cookie instead of merging it', async () => {
    await writeDashboardSession(
      dashboardSession({ merchantId: 'other-merchant-id', accessToken: FAKE_ACCESS }),
    );
    stubApi({
      [LOGIN_ROUTE]: () => Response.json(NEXT_PAIR),
      [ME_ROUTE]: () => Response.json(ME),
    });

    await expect(redirectOf(() => submit())).resolves.toBe('/en/dashboard');
    await expect(readDashboardSession()).resolves.toEqual({
      accessToken: FAKE_ACCESS_NEXT,
      refreshToken: FAKE_REFRESH_NEXT,
      accessTokenExpiresAt: NOW + FIFTEEN_MINUTES_MS,
      merchantId: MERCHANT_ID,
    });
  });
});

describe('LOG1 failed login', () => {
  it.each([
    ['wrong password', () => problem(401, 'invalid_credentials'), /contact support/],
    ['malformed email', () => problem(400, 'validation_error'), /contact support/],
    [
      'rate limit',
      () => problem(429, 'rate_limited', { 'Retry-After': '42' }),
      /Try again in 42 seconds/,
    ],
    ['API down', apiDown, /unavailable/],
  ])('explains %s and stores nothing', async (_case, answer, message) => {
    stubApi({ [LOGIN_ROUTE]: answer });

    const state = await submit();

    expect(state.error).toMatch(message);
    expect(JSON.stringify(state)).not.toContain(FAKE_PASSWORD);
    await expect(readDashboardSession()).resolves.toBeNull();
  });

  it('stores nothing when /v1/me fails after the login', async () => {
    stubApi({ [LOGIN_ROUTE]: () => Response.json(NEXT_PAIR), [ME_ROUTE]: apiDown });

    await expect(submit()).resolves.toMatchObject({
      error: expect.stringMatching(/unavailable/),
    });
    await expect(readDashboardSession()).resolves.toBeNull();
  });

  it.each(['email', 'password'])('does not call the API without %s', async (field) => {
    const calls = stubApi({});

    await expect(submit({ [field]: '' })).resolves.toHaveProperty('error');
    expect(calls).toHaveLength(0);
  });
});

describe('LOG2 next', () => {
  it.each([
    ['/pt/dashboard/payment-intents?page=2', '/pt/dashboard/payment-intents?page=2'],
    ['https://evil.example/en/dashboard', '/en/dashboard'],
    ['//evil.example/en', '/en/dashboard'],
    ['/en/login', '/en/dashboard'],
  ])('sends next=%s to %s', async (next, target) => {
    stubApi({
      [LOGIN_ROUTE]: () => Response.json(NEXT_PAIR),
      [ME_ROUTE]: () => Response.json(ME),
    });

    await expect(redirectOf(() => submit({ next }))).resolves.toBe(target);
  });
});

describe('LOG3 logout', () => {
  it.each([
    ['answers 204', () => new Response(null, { status: 204 })],
    ['refuses the token', () => problem(401, 'invalid_token')],
    ['is down', apiDown],
  ])('clears the cookie when the API %s', async (_case, answer) => {
    const calls = stubApi({ [LOGOUT_ROUTE]: answer });
    await writeDashboardSession(dashboardSession());

    await expect(redirectOf(logoutAction)).resolves.toBe('/en/login');

    expect(calls[0]?.headers.get('authorization')).toBe(`Bearer ${FAKE_ACCESS}`);
    await expect(readDashboardSession()).resolves.toBeNull();
  });

  it('goes to login when there is no session left', async () => {
    const calls = stubApi({});

    await expect(redirectOf(logoutAction)).resolves.toBe('/en/login');
    expect(calls).toHaveLength(0);
  });
});
