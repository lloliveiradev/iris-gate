import type { IrisClient } from '@iris-gate/sdk-web';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readDashboardSession, writeDashboardSession } from '@/lib/session';
import {
  apiDown,
  dashboardSession,
  FAKE_ACCESS,
  MERCHANT_ID,
  OTHER_MERCHANT_ID,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { runMerchantAction } from './merchant-action';

const refresh = vi.hoisted(() => vi.fn());
vi.mock('next/cache', () => ({ refresh }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const CAPTURE_ROUTE = 'POST /v1/payment-intents/fake-intent/capture';
const PAGE = '/en/dashboard/payment-intents';
const LOGIN = `/en/login?next=${encodeURIComponent(PAGE)}`;
const LOGIN_ENDED = `/en/login?reason=session_ended&next=${encodeURIComponent(PAGE)}`;

const capture = (client: IrisClient) => client.capturePaymentIntent('fake-intent');

beforeEach(async () => {
  startRequest({ 'x-iris-path': PAGE });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
  refresh.mockClear();
});

describe('runMerchantAction', () => {
  it('returns the answer of the API, called as the signed-in user', async () => {
    const intent = { id: 'fake-intent', status: 'captured' };
    const calls = stubApi({ [CAPTURE_ROUTE]: () => Response.json(intent) });

    await expect(runMerchantAction(MERCHANT_ID, capture)).resolves.toEqual({
      ok: true,
      data: intent,
    });
    expect(calls[0]?.headers.get('authorization')).toBe(`Bearer ${FAKE_ACCESS}`);
  });

  it('ACT1 makes no API call when another merchant is active', async () => {
    const calls = stubApi({});
    const run = vi.fn(capture);

    await expect(runMerchantAction(OTHER_MERCHANT_ID, run)).resolves.toEqual({
      ok: false,
      code: 'active_merchant_changed',
    });
    expect(run).not.toHaveBeenCalled();
    expect(calls).toHaveLength(0);
  });

  it('ACT2 goes to login when there is no session', async () => {
    startRequest({ 'x-iris-path': PAGE });
    const calls = stubApi({});

    await expect(redirectOf(() => runMerchantAction(MERCHANT_ID, capture))).resolves.toBe(LOGIN);
    expect(calls).toHaveLength(0);
  });

  it('ACT2 clears the session and goes to login when the API ended it', async () => {
    stubApi({ [CAPTURE_ROUTE]: () => problem(401, 'invalid_token') });

    await expect(redirectOf(() => runMerchantAction(MERCHANT_ID, capture))).resolves.toBe(
      LOGIN_ENDED,
    );
    await expect(readDashboardSession()).resolves.toBeNull();
  });

  it.each([
    ['403', () => problem(403, 'reauthentication_required'), 'reauthentication_required'],
    ['401 wrong password', () => problem(401, 'invalid_credentials'), 'invalid_credentials'],
    ['409', () => problem(409, 'concurrent_update'), 'concurrent_update'],
    ['500', () => problem(500, 'internal_error'), 'internal_error'],
    ['network error', apiDown, 'unknown'],
  ])('ACT2 returns a failure and keeps the session on %s', async (_case, answer, code) => {
    stubApi({ [CAPTURE_ROUTE]: answer });

    await expect(runMerchantAction(MERCHANT_ID, capture)).resolves.toEqual({ ok: false, code });
    await expect(readDashboardSession()).resolves.not.toBeNull();
  });

  it('ACT2 keeps the wait time of a 429', async () => {
    stubApi({ [CAPTURE_ROUTE]: () => problem(429, 'rate_limited', { 'Retry-After': '30' }) });

    await expect(runMerchantAction(MERCHANT_ID, capture)).resolves.toEqual({
      ok: false,
      code: 'rate_limited',
      retryAfterSeconds: 30,
    });
  });

  it('ACT3 lets the API refuse a permission instead of asking /v1/me', async () => {
    const calls = stubApi({ [CAPTURE_ROUTE]: () => problem(403, 'insufficient_scope') });

    await expect(runMerchantAction(MERCHANT_ID, capture)).resolves.toEqual({
      ok: false,
      code: 'insufficient_scope',
    });
    expect(calls.map(({ route }) => route)).toEqual([CAPTURE_ROUTE]);
  });

  it('refreshes the page when the merchant is no longer active', async () => {
    stubApi({ [CAPTURE_ROUTE]: () => problem(403, 'merchant_not_active') });

    await expect(runMerchantAction(MERCHANT_ID, capture)).resolves.toEqual({
      ok: false,
      code: 'merchant_not_active',
    });
    expect(refresh).toHaveBeenCalledOnce();
  });
});
