import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { writeDashboardSession } from '@/lib/session';
import { dashboardSession, problem, stubApi } from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { listPaymentIntentsAction } from './queries';

const refresh = vi.hoisted(() => vi.fn());
vi.mock('next/cache', () => ({ refresh, revalidatePath: vi.fn() }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const LIST_ROUTE = 'GET /v1/payment-intents';

beforeEach(async () => {
  startRequest({ 'x-iris-path': '/en/dashboard/payment-intents' });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
  refresh.mockClear();
});

describe('listPaymentIntentsAction', () => {
  it('returns the payment intents on success', async () => {
    const items = [{ id: 'pi_1', status: 'pending' }];
    stubApi({ [LIST_ROUTE]: () => Response.json(items) });

    await expect(listPaymentIntentsAction()).resolves.toEqual({ ok: true, data: items });
  });

  it('refreshes and returns failure instead of throwing when the merchant is suspended', async () => {
    stubApi({ [LIST_ROUTE]: () => problem(403, 'merchant_not_active') });

    const result = await listPaymentIntentsAction();

    expect(refresh).toHaveBeenCalledOnce();
    expect(result).toMatchObject({ ok: false });
  });

  it('rethrows redirect when the session is ended', async () => {
    stubApi({ [LIST_ROUTE]: () => problem(401, 'invalid_token') });

    await expect(redirectOf(listPaymentIntentsAction)).resolves.toContain('/en/login');
  });
});
