import {
  createElement,
  isValidElement,
  type ComponentType,
  type ReactElement,
  type ReactNode,
} from 'react';
import { NextIntlClientProvider } from 'next-intl';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { SuspendedMerchant } from '@/components/dashboard/suspended-merchant';
import { MERCHANT_SUSPENDED_DIGEST, MerchantSuspendedError } from '@/lib/auth/merchant-suspended';
import { writeDashboardSession } from '@/lib/session';
import { apiDown, dashboardSession, ME, problem, stubApi } from '@/test-support/fakes';
import { startRequest } from '@/test-support/next-request';
import messages from '../../../../messages/en.json';
import DashboardError from './error';
import DashboardLayout from './layout';
import DashboardOverview from './page';
import PaymentIntentDetailPage from './payment-intents/[id]/page';
import NewPaymentIntentPage from './payment-intents/new/page';
import PaymentIntentsList from './payment-intents/page';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const ME_ROUTE = 'GET /v1/me';
const PAGE_CONTENT = 'page-content';

const pages: [string, () => Promise<unknown>][] = [
  ['overview', () => DashboardOverview()],
  ['payment intents', () => PaymentIntentsList()],
  ['new payment intent', () => NewPaymentIntentPage()],
  [
    'payment intent detail',
    () => PaymentIntentDetailPage({ params: Promise.resolve({ id: 'fake-intent' }) }),
  ],
];

function layout(): Promise<ReactElement> {
  return DashboardLayout({ children: PAGE_CONTENT });
}

beforeEach(async () => {
  startRequest({ 'x-iris-path': '/en/dashboard' });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('SUS1 suspended merchant', () => {
  it('replaces the whole dashboard with the suspended screen', async () => {
    stubApi({ [ME_ROUTE]: () => problem(403, 'merchant_not_active') });

    const element = await layout();

    expect(isValidElement(element) && element.type).toBe(SuspendedMerchant);
    const html = renderToStaticMarkup(await SuspendedMerchant());
    expect(html).toContain('This merchant is suspended');
    expect(html).toContain('Sign out');
  });

  it.each(pages)('makes no payment call and no redirect on %s', async (_page, render) => {
    const calls = stubApi({ [ME_ROUTE]: () => problem(403, 'merchant_not_active') });

    await expect(render()).rejects.toMatchObject({ digest: MERCHANT_SUSPENDED_DIGEST });
    expect(calls.map(({ route }) => route)).toEqual([ME_ROUTE]);
  });

  it('renders a retry fallback instead of blank page when DashboardError catches suspension', () => {
    const Provider = NextIntlClientProvider as ComponentType<{
      locale: string;
      messages: typeof messages;
      children?: ReactNode;
    }>;
    const html = renderToStaticMarkup(
      createElement(
        Provider,
        { locale: 'en', messages },
        createElement(DashboardError, {
          error: new MerchantSuspendedError(),
          retry: vi.fn(),
        }),
      ),
    );

    expect(html).toContain('role="alert"');
    expect(html).toContain(messages.session.unavailable.retry);
  });
});

describe('API unavailable', () => {
  // `error.tsx` catches errors of the pages, not of the layout next to it.
  it('lets the page report the failure to error.tsx', async () => {
    stubApi({ [ME_ROUTE]: apiDown });

    expect(renderToStaticMarkup(await layout())).toContain(PAGE_CONTENT);
    await expect(DashboardOverview()).rejects.toThrow('fetch failed');
  });

  it('does not show an empty overview when the payments call fails', async () => {
    stubApi({ [ME_ROUTE]: () => Response.json(ME), 'GET /v1/payment-intents': apiDown });

    await expect(DashboardOverview()).rejects.toThrow('fetch failed');
  });
});

describe('pending merchant', () => {
  it('opens the overview without a payment call', async () => {
    const pending = { ...ME, merchant: { ...ME.merchant, status: 'pending' } };
    const calls = stubApi({ [ME_ROUTE]: () => Response.json(pending) });

    await expect(DashboardOverview()).resolves.toBeDefined();
    expect(calls.map(({ route }) => route)).toEqual([ME_ROUTE]);
  });
});
