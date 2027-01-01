import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { runMerchantAction } from '@/lib/auth/merchant-action';
import { runWithStepUp } from '@/lib/auth/step-up';
import { readDashboardSession, writeDashboardSession } from '@/lib/session';
import {
  apiDown,
  dashboardSession,
  FAKE_ACCESS,
  FAKE_ACCESS_NEXT,
  FAKE_PASSWORD,
  FAKE_REFRESH,
  FAKE_REFRESH_NEXT,
  FIFTEEN_MINUTES_MS,
  MERCHANT_ID,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { reauthenticateAction } from './reauthenticate-action';

const refresh = vi.hoisted(() => vi.fn());
vi.mock('next/cache', () => ({ refresh }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const REAUTHENTICATE = 'POST /v1/auth/reauthenticate';
const ROLL_KEY = 'POST /v1/api-keys/fake-key/roll';
const PAGE = '/en/dashboard/api-keys';
const NOW = new Date('2027-01-01T12:00:00Z');
const FRESH_TOKEN = {
  access_token: FAKE_ACCESS_NEXT,
  token_type: 'Bearer',
  expires_in: FIFTEEN_MINUTES_MS / 1_000,
  auth_time: NOW.toISOString(),
};

const bearer = (token: string) => `Bearer ${token}`;

/** A session that is two minutes from expiring, so that a renewed expiry is visible. */
const signedIn = () => dashboardSession({ accessTokenExpiresAt: NOW.getTime() + 120_000 });

beforeEach(async () => {
  vi.useFakeTimers({ now: NOW, toFake: ['Date'] });
  startRequest({ 'x-iris-path': PAGE });
  await writeDashboardSession(signedIn());
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  refresh.mockClear();
});

describe('reauthenticateAction', () => {
  it('STP5 stores the new access token and keeps the refresh token', async () => {
    const calls = stubApi({ [REAUTHENTICATE]: () => Response.json(FRESH_TOKEN) });

    await expect(reauthenticateAction(FAKE_PASSWORD)).resolves.toEqual({
      ok: true,
      data: undefined,
    });
    await expect(readDashboardSession()).resolves.toEqual({
      accessToken: FAKE_ACCESS_NEXT,
      refreshToken: FAKE_REFRESH,
      accessTokenExpiresAt: NOW.getTime() + FIFTEEN_MINUTES_MS,
      merchantId: MERCHANT_ID,
    });
    expect(calls).toHaveLength(1);
    expect(calls[0]?.headers.get('authorization')).toBe(bearer(FAKE_ACCESS));
    expect(calls[0]?.body).toEqual({ password: FAKE_PASSWORD });
  });

  it('STP5 ignores a refresh token the contract does not promise', async () => {
    stubApi({
      [REAUTHENTICATE]: () => Response.json({ ...FRESH_TOKEN, refresh_token: FAKE_REFRESH_NEXT }),
    });

    await reauthenticateAction(FAKE_PASSWORD);

    await expect(readDashboardSession()).resolves.toMatchObject({ refreshToken: FAKE_REFRESH });
  });

  it.each([
    ['a wrong password', () => problem(401, 'invalid_credentials'), 'invalid_credentials'],
    ['an invalid body', () => problem(400, 'validation_error'), 'validation_error'],
    ['a server error', () => problem(500, 'internal_error'), 'internal_error'],
    ['a network error', apiDown, 'unknown'],
    ['an answer without a token', () => Response.json({ expires_in: 900 }), 'unknown'],
  ])('STP4 keeps the session unchanged on %s', async (_case, answer, code) => {
    stubApi({ [REAUTHENTICATE]: answer });

    await expect(reauthenticateAction(FAKE_PASSWORD)).resolves.toEqual({ ok: false, code });
    await expect(readDashboardSession()).resolves.toEqual(signedIn());
  });

  it('keeps the session and the wait time of a 429', async () => {
    stubApi({ [REAUTHENTICATE]: () => problem(429, 'rate_limited', { 'Retry-After': '30' }) });

    await expect(reauthenticateAction(FAKE_PASSWORD)).resolves.toEqual({
      ok: false,
      code: 'rate_limited',
      retryAfterSeconds: 30,
    });
    await expect(readDashboardSession()).resolves.toEqual(signedIn());
  });

  it('clears the session and goes to login when the API ended it', async () => {
    stubApi({ [REAUTHENTICATE]: () => problem(401, 'invalid_token') });

    await expect(redirectOf(() => reauthenticateAction(FAKE_PASSWORD))).resolves.toBe(
      `/en/login?reason=session_ended&next=${encodeURIComponent(PAGE)}`,
    );
    await expect(readDashboardSession()).resolves.toBeNull();
  });

  it('goes to login without calling the API when there is no session', async () => {
    startRequest({ 'x-iris-path': PAGE });
    const calls = stubApi({});

    await expect(redirectOf(() => reauthenticateAction(FAKE_PASSWORD))).resolves.toBe(
      `/en/login?next=${encodeURIComponent(PAGE)}`,
    );
    expect(calls).toHaveLength(0);
  });

  it('STP1 lets the repeated action use the new access token', async () => {
    const answers = [
      () => problem(403, 'reauthentication_required'),
      () => Response.json({ id: 'fake-key' }),
    ];
    const calls = stubApi({
      [ROLL_KEY]: () => answers.shift()?.() ?? problem(500, 'internal_error'),
      [REAUTHENTICATE]: () => Response.json(FRESH_TOKEN),
    });

    const result = await runWithStepUp(
      () => runMerchantAction(MERCHANT_ID, (client) => client.rollApiKey('fake-key')),
      async () => (await reauthenticateAction(FAKE_PASSWORD)).ok,
    );

    expect(result).toEqual({ ok: true, data: { id: 'fake-key' } });
    expect(calls.map(({ route, headers }) => [route, headers.get('authorization')])).toEqual([
      [ROLL_KEY, bearer(FAKE_ACCESS)],
      [REAUTHENTICATE, bearer(FAKE_ACCESS)],
      [ROLL_KEY, bearer(FAKE_ACCESS_NEXT)],
    ]);
  });
});
