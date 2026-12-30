import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { requirePlatformClient } from '@/lib/api-client';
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
  platformSession,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { isPlatformSignedIn, loadPlatformData, runPlatformAction } from './platform-user';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const LIST_ROUTE = 'GET /v1/platform/merchants';
const APPROVE_ROUTE = 'POST /v1/platform/merchants/fake-merchant/approve';
const PAGE = '/en/admin?status=pending';
const LOGIN = `/en/admin/login?next=${encodeURIComponent(PAGE)}`;
const LOGIN_ENDED = `/en/admin/login?reason=session_ended&next=${encodeURIComponent(PAGE)}`;

const list = () => loadPlatformData((client) => client.listPlatformMerchants());
const approve = () => runPlatformAction((client) => client.approveMerchant('fake-merchant'));

beforeEach(() => startRequest({ 'x-iris-path': PAGE }));

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('requirePlatformClient', () => {
  it('goes to the admin login when only a dashboard session exists', async () => {
    const calls = stubApi({});
    await writeDashboardSession(dashboardSession());

    await expect(redirectOf(requirePlatformClient)).resolves.toBe(LOGIN);
    expect(calls).toHaveLength(0);
  });

  it('sends the access token of the admin session', async () => {
    const calls = stubApi({ [LIST_ROUTE]: () => Response.json({ data: [] }) });
    await writePlatformSession(platformSession());

    await (await requirePlatformClient()).listPlatformMerchants();

    expect(calls[0]?.headers.get('authorization')).toBe(`Bearer ${FAKE_ACCESS}`);
  });

  it('throws on an expired access token, which keeps the session', async () => {
    await writePlatformSession(platformSession({ accessTokenExpiresAt: Date.now() - 1 }));

    await expect(requirePlatformClient()).rejects.toThrow('has expired');
    await expect(readPlatformSession()).resolves.not.toBeNull();
  });
});

describe('loadPlatformData', () => {
  beforeEach(() => writePlatformSession(platformSession()));

  it('returns the answer of the API', async () => {
    stubApi({ [LIST_ROUTE]: () => Response.json({ data: [] }) });

    await expect(list()).resolves.toEqual({ kind: 'ready', data: { data: [] } });
  });

  it.each(['invalid_token', 'missing_credentials', 'no_principal'])(
    'ends the session on 401 %s',
    async (code) => {
      stubApi({ [LIST_ROUTE]: () => problem(401, code) });

      await expect(redirectOf(list)).resolves.toBe(LOGIN_ENDED);
    },
  );

  it.each(['wrong_audience', 'insufficient_scope'])('is forbidden on 403 %s', async (code) => {
    stubApi({ [LIST_ROUTE]: () => problem(403, code) });

    await expect(list()).resolves.toEqual({ kind: 'forbidden' });
  });

  it('throws when the API is down', async () => {
    stubApi({ [LIST_ROUTE]: apiDown });

    await expect(list()).rejects.toThrow('fetch failed');
  });
});

describe('runPlatformAction', () => {
  beforeEach(() => writePlatformSession(platformSession()));

  it('returns the data of a successful call', async () => {
    stubApi({ [APPROVE_ROUTE]: () => Response.json({ id: 'fake-merchant' }) });

    await expect(approve()).resolves.toEqual({ ok: true, data: { id: 'fake-merchant' } });
  });

  it.each([
    [403, 'insufficient_scope'],
    [404, 'not_found'],
    [409, 'invalid_status_transition'],
    [500, 'internal_error'],
  ])('returns %i %s as a failure and keeps the session', async (status, code) => {
    stubApi({ [APPROVE_ROUTE]: () => problem(status, code) });

    await expect(approve()).resolves.toEqual({ ok: false, code });
    await expect(readPlatformSession()).resolves.not.toBeNull();
  });

  it('clears only the admin session when it has ended', async () => {
    await writeDashboardSession(dashboardSession());
    stubApi({ [APPROVE_ROUTE]: () => problem(401, 'invalid_token') });

    await expect(redirectOf(approve)).resolves.toBe(LOGIN_ENDED);
    await expect(readPlatformSession()).resolves.toBeNull();
    await expect(readDashboardSession()).resolves.not.toBeNull();
  });

  it('goes to the admin login without a session', async () => {
    startRequest({ 'x-iris-path': PAGE });

    await expect(redirectOf(approve)).resolves.toBe(LOGIN);
  });
});

describe('isPlatformSignedIn', () => {
  it('is true when the API accepts the session', async () => {
    const calls = stubApi({ [LIST_ROUTE]: () => Response.json({ data: [] }) });
    await writePlatformSession(platformSession());

    await expect(isPlatformSignedIn()).resolves.toBe(true);
    expect(calls[0]?.query).toEqual({ limit: '1' });
  });

  it.each([
    ['refuses the token', () => problem(401, 'invalid_token')],
    ['refuses the audience', () => problem(403, 'wrong_audience')],
    ['is down', apiDown],
  ])('is false when the API %s', async (_case, answer) => {
    stubApi({ [LIST_ROUTE]: answer });
    await writePlatformSession(platformSession());

    await expect(isPlatformSignedIn()).resolves.toBe(false);
  });

  it('is false without a call when the access token has expired', async () => {
    const calls = stubApi({});
    await writePlatformSession(platformSession({ accessTokenExpiresAt: Date.now() - 1 }));

    await expect(isPlatformSignedIn()).resolves.toBe(false);
    expect(calls).toHaveLength(0);
  });
});
