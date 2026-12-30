import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  readDashboardSession,
  readPlatformSession,
  writeDashboardSession,
  writePlatformSession,
} from '@/lib/session';
import {
  apiDown,
  dashboardSession,
  FAKE_ACCESS,
  FAKE_ACCESS_NEXT,
  FAKE_EMAIL,
  FAKE_PASSWORD,
  FAKE_REFRESH_NEXT,
  FIFTEEN_MINUTES_MS,
  NEXT_PAIR,
  platformSession,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { platformLoginAction, platformLogoutAction } from './actions';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const LOGIN_ROUTE = 'POST /v1/auth/login';
const LOGOUT_ROUTE = 'POST /v1/auth/logout';
const NOW = Date.UTC(2026, 11, 30, 12, 0, 0);

function submit(fields: Record<string, string> = {}) {
  const form = new FormData();
  const values = { email: FAKE_EMAIL, password: FAKE_PASSWORD, ...fields };
  for (const [name, value] of Object.entries(values)) form.set(name, value);
  return platformLoginAction(undefined, form);
}

beforeEach(() => {
  vi.useFakeTimers({ now: NOW, toFake: ['Date'] });
  startRequest();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('platform login', () => {
  it('signs in to the platform audience and leaves the dashboard session alone', async () => {
    const dashboard = dashboardSession();
    await writeDashboardSession(dashboard);
    const calls = stubApi({ [LOGIN_ROUTE]: () => Response.json(NEXT_PAIR) });

    await expect(redirectOf(() => submit())).resolves.toBe('/en/admin');

    expect(calls.map(({ body }) => body)).toEqual([
      { email: FAKE_EMAIL, password: FAKE_PASSWORD, audience: 'iris-platform' },
    ]);
    await expect(readPlatformSession()).resolves.toEqual({
      accessToken: FAKE_ACCESS_NEXT,
      refreshToken: FAKE_REFRESH_NEXT,
      accessTokenExpiresAt: NOW + FIFTEEN_MINUTES_MS,
    });
    await expect(readDashboardSession()).resolves.toEqual(dashboard);
  });

  it.each([
    ['a merchant user or a wrong password', () => problem(401, 'invalid_credentials'), /incorrect/],
    ['a malformed email', () => problem(400, 'validation_error'), /incorrect/],
    [
      'the rate limit',
      () => problem(429, 'rate_limited', { 'Retry-After': '42' }),
      /Try again in 42 seconds/,
    ],
    ['an API that is down', apiDown, /unavailable/],
  ])('explains %s and stores nothing', async (_case, answer, message) => {
    stubApi({ [LOGIN_ROUTE]: answer });

    const state = await submit();

    expect(state.error).toMatch(message);
    expect(JSON.stringify(state)).not.toContain(FAKE_PASSWORD);
    await expect(readPlatformSession()).resolves.toBeNull();
  });

  it.each(['email', 'password'])('does not call the API without %s', async (field) => {
    const calls = stubApi({});

    await expect(submit({ [field]: '' })).resolves.toHaveProperty('error');
    expect(calls).toHaveLength(0);
  });

  it.each([
    ['/pt/admin?status=pending', '/pt/admin?status=pending'],
    ['//evil.example/en/admin', '/en/admin'],
    ['/en/admin/login', '/en/admin'],
  ])('sends next=%s to %s', async (next, target) => {
    stubApi({ [LOGIN_ROUTE]: () => Response.json(NEXT_PAIR) });

    await expect(redirectOf(() => submit({ next }))).resolves.toBe(target);
  });
});

describe('ADM4 platform logout', () => {
  it.each([
    ['answers 204', () => new Response(null, { status: 204 })],
    ['refuses the token', () => problem(401, 'invalid_token')],
    ['is down', apiDown],
  ])('clears only the admin session when the API %s', async (_case, answer) => {
    const dashboard = dashboardSession({ accessToken: FAKE_ACCESS_NEXT });
    await writeDashboardSession(dashboard);
    await writePlatformSession(platformSession());
    const calls = stubApi({ [LOGOUT_ROUTE]: answer });

    await expect(redirectOf(platformLogoutAction)).resolves.toBe('/en/admin/login');

    expect(calls.map(({ headers }) => headers.get('authorization'))).toEqual([
      `Bearer ${FAKE_ACCESS}`,
    ]);
    await expect(readPlatformSession()).resolves.toBeNull();
    await expect(readDashboardSession()).resolves.toEqual(dashboard);
  });

  it('goes to the admin login when there is no session left', async () => {
    const calls = stubApi({});

    await expect(redirectOf(platformLogoutAction)).resolves.toBe('/en/admin/login');
    expect(calls).toHaveLength(0);
  });
});
