import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readDashboardSession, writeDashboardSession } from '@/lib/session';
import { apiDown, dashboardSession, ME, problem, stubApi } from '@/test-support/fakes';
import { redirectOf, redirectTarget, startRequest } from '@/test-support/next-request';
import {
  can,
  isSignedIn,
  loadDashboardAccess,
  requireDashboardUser,
  settleAccessFailure,
} from './current-user';
import { MERCHANT_SUSPENDED_DIGEST } from './merchant-suspended';

const refresh = vi.hoisted(() => vi.fn());
vi.mock('next/cache', () => ({ refresh }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const ME_ROUTE = 'GET /v1/me';
const PAGE = '/en/dashboard/payment-intents?page=2';
const NEXT_PAGE = encodeURIComponent(PAGE);
const LOGIN = `/en/login?next=${NEXT_PAGE}`;
const LOGIN_ENDED = `/en/login?reason=session_ended&next=${NEXT_PAGE}`;

beforeEach(() => {
  startRequest({ 'x-iris-path': PAGE });
});

afterEach(() => {
  vi.unstubAllGlobals();
  refresh.mockClear();
});

describe('ACC1 dashboard access', () => {
  it('goes to login with next when there is no session', async () => {
    const calls = stubApi({});

    await expect(redirectOf(loadDashboardAccess)).resolves.toBe(LOGIN);
    expect(calls).toHaveLength(0);
  });

  it('drops a next that is not a page of this app', async () => {
    startRequest({ 'x-iris-path': '//evil.example/en' });
    stubApi({});

    await expect(redirectOf(loadDashboardAccess)).resolves.toBe('/en/login');
  });

  it('is ready when /v1/me answers', async () => {
    await writeDashboardSession(dashboardSession());
    stubApi({ [ME_ROUTE]: () => Response.json(ME) });

    await expect(loadDashboardAccess()).resolves.toEqual({ kind: 'ready', me: ME });
    await expect(requireDashboardUser()).resolves.toEqual(ME);
  });

  it('is suspended when the merchant is not active', async () => {
    await writeDashboardSession(dashboardSession());
    stubApi({ [ME_ROUTE]: () => problem(403, 'merchant_not_active') });

    await expect(loadDashboardAccess()).resolves.toEqual({ kind: 'suspended' });
    await expect(requireDashboardUser()).rejects.toMatchObject({
      digest: MERCHANT_SUSPENDED_DIGEST,
    });
  });

  it.each([
    [401, 'invalid_token'],
    [401, 'missing_credentials'],
    [401, 'no_principal'],
    [403, 'wrong_audience'],
  ])('ends the session on %i %s', async (status, code) => {
    await writeDashboardSession(dashboardSession());
    stubApi({ [ME_ROUTE]: () => problem(status, code) });

    await expect(redirectOf(loadDashboardAccess)).resolves.toBe(LOGIN_ENDED);
  });

  it('throws without calling the API when the access token has already expired', async () => {
    await writeDashboardSession(dashboardSession({ accessTokenExpiresAt: Date.now() - 1 }));
    const calls = stubApi({});

    const err = await loadDashboardAccess().catch((thrown: unknown) => thrown);

    expect(err).toBeInstanceOf(Error);
    expect(redirectTarget(err)).toBeUndefined();
    expect(calls).toHaveLength(0);
  });

  it.each([
    ['API down', apiDown],
    ['server error', () => problem(500, 'internal_error')],
    ['refusal without a code', () => new Response(null, { status: 401 })],
  ])('throws and keeps the session on %s', async (_case, answer) => {
    await writeDashboardSession(dashboardSession());
    stubApi({ [ME_ROUTE]: answer });

    const err = await loadDashboardAccess().catch((thrown: unknown) => thrown);

    expect(err).toBeInstanceOf(Error);
    expect(redirectTarget(err)).toBeUndefined();
    await expect(readDashboardSession()).resolves.not.toBeNull();
  });
});

describe('isSignedIn', () => {
  it.each([
    ['true when /v1/me answers', () => Response.json(ME), true],
    ['false for a refused session', () => problem(401, 'invalid_token'), false],
    ['false for a suspended merchant', () => problem(403, 'merchant_not_active'), false],
    ['false when the API is down', apiDown, false],
  ])('is %s', async (_case, answer, expected) => {
    await writeDashboardSession(dashboardSession());
    stubApi({ [ME_ROUTE]: answer });

    await expect(isSignedIn()).resolves.toBe(expected);
  });

  it('is false without a session', async () => {
    await expect(isSignedIn()).resolves.toBe(false);
  });
});

describe('settleAccessFailure', () => {
  async function failureOf(answer: () => Response): Promise<unknown> {
    await writeDashboardSession(dashboardSession());
    stubApi({ [ME_ROUTE]: answer });
    const { authenticatedClient } = await import('@/lib/api-client');
    return (await authenticatedClient()).me().catch((err: unknown) => err);
  }

  it('lets a redirect through', async () => {
    const err = await loadDashboardAccess().catch((thrown: unknown) => thrown);

    await expect(redirectOf(() => settleAccessFailure(err))).resolves.toBe(LOGIN);
  });

  it('clears an ended session and goes to login', async () => {
    const err = await failureOf(() => problem(401, 'invalid_token'));

    await expect(redirectOf(() => settleAccessFailure(err))).resolves.toBe(LOGIN_ENDED);
    await expect(readDashboardSession()).resolves.toBeNull();
  });

  it('refreshes the page when the merchant is no longer active', async () => {
    await settleAccessFailure(await failureOf(() => problem(403, 'merchant_not_active')));

    expect(refresh).toHaveBeenCalledOnce();
  });

  it('leaves any other failure to the caller', async () => {
    await settleAccessFailure(await failureOf(() => problem(409, 'concurrent_update')));

    expect(refresh).not.toHaveBeenCalled();
    await expect(readDashboardSession()).resolves.not.toBeNull();
  });
});

describe('can', () => {
  it('reads the permissions of /v1/me', () => {
    expect(can(ME, 'payments.read')).toBe(true);
    expect(can(ME, 'payments.capture')).toBe(false);
  });
});
