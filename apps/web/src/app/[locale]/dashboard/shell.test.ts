import type { ReactNode } from 'react';
import type { CurrentPrincipal } from '@iris-gate/sdk-web';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { writeDashboardSession } from '@/lib/session';
import { dashboardSession, ME, problem, stubApi } from '@/test-support/fakes';
import { startRequest } from '@/test-support/next-request';
import { renderToHtml } from '@/test-support/render';
import messages from '../../../../messages/en.json';
import DashboardLayout from './layout';
import DashboardOverview from './page';
import PaymentIntentDetailPage from './payment-intents/[id]/page';
import NewPaymentIntentPage from './payment-intents/new/page';
import PaymentIntentsList from './payment-intents/page';

vi.mock('next/cache', () => ({ refresh: vi.fn(), revalidatePath: vi.fn() }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const ME_ROUTE = 'GET /v1/me';
const LIST_ROUTE = 'GET /v1/payment-intents';
const DETAIL_ROUTE = 'GET /v1/payment-intents/fake-intent';

const OVERVIEW_HREF = '/en/dashboard';
const PAYMENTS_HREF = '/en/dashboard/payment-intents';
const NEW_PAYMENT_HREF = '/en/dashboard/payment-intents/new';

const READ = 'payments.read';
const WRITE = 'payments.write';
const CAPTURE = 'payments.capture';

const NO_ACCESS = messages.dashboard.no_access.title;
const BANNER = messages.dashboard.pending.banner;
const PAYMENTS_CLOSED = messages.dashboard.pending.payments_title;
const AUTHORIZE_BUTTON = `${messages.dashboard.payment_intents.actions.authorize}</button>`;
const CAPTURE_BUTTON = `${messages.dashboard.payment_intents.actions.capture}</button>`;
const NO_MORE = messages.dashboard.payment_intents_detail.transitions.no_more;
const CREATE_FORM = 'name="cardToken"';

const INTENT = {
  id: 'fake-intent',
  status: 'authorized',
  amount: { amount_cents: 12990, currency: 'BRL' },
  created_at: '2026-12-30T12:00:00Z',
};

const PENDING_INTENT = { ...INTENT, status: 'pending' };

type Page = () => Promise<ReactNode>;

const overview: Page = () => DashboardOverview();
const list: Page = () => PaymentIntentsList();
const create: Page = () => NewPaymentIntentPage();
const detail: Page = () =>
  PaymentIntentDetailPage({ params: Promise.resolve({ id: 'fake-intent' }) });

function caller(permissions: string[], status = 'active'): CurrentPrincipal {
  return { ...ME, permissions, merchant: { ...ME.merchant, status } } as CurrentPrincipal;
}

function stubPayments(
  me: CurrentPrincipal,
  intents: unknown[] = [INTENT],
  detailIntent: unknown = INTENT,
) {
  return stubApi({
    [ME_ROUTE]: () => Response.json(me),
    [LIST_ROUTE]: () => Response.json(intents),
    [DETAIL_ROUTE]: () => Response.json(detailIntent),
  });
}

async function renderInShell(page: Page): Promise<string> {
  return renderToHtml(await DashboardLayout({ children: await page() }));
}

function sidebarLinks(html: string): (string | undefined)[] {
  const nav = /<nav[^>]*>(.*?)<\/nav>/s.exec(html)?.[1] ?? '';
  return [...nav.matchAll(/href="([^"]*)"/g)].map(([, href]) => href);
}

/** Main area only: the sidebar has its own link to the creation page. */
function mainArea(html: string): string {
  return html.slice(html.indexOf('<main'));
}

beforeEach(async () => {
  startRequest({ 'x-iris-path': '/en/dashboard' });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('NAV1 sidebar entries', () => {
  it.each([
    ['full', [READ, WRITE, CAPTURE], [OVERVIEW_HREF, PAYMENTS_HREF, NEW_PAYMENT_HREF]],
    ['partial', [READ], [OVERVIEW_HREF, PAYMENTS_HREF]],
    ['empty', [], [OVERVIEW_HREF]],
  ])('follow a %s permission list', async (_list, permissions, expected) => {
    stubPayments(caller(permissions));

    const html = await renderToHtml(await DashboardLayout({ children: null }));

    expect(sidebarLinks(html)).toEqual(expected);
  });
});

describe('page the caller may not see', () => {
  it.each([
    ['overview', overview],
    ['payment intents', list],
    ['payment intent detail', detail],
  ])('renders NoAccess on %s when the API answers insufficient_scope', async (_page, page) => {
    const refuse = () => problem(403, 'insufficient_scope');
    stubApi({
      [ME_ROUTE]: () => Response.json(caller([])),
      [LIST_ROUTE]: refuse,
      [DETAIL_ROUTE]: refuse,
    });

    await expect(renderInShell(page)).resolves.toContain(NO_ACCESS);
  });

  it('leaves any other refusal to error.tsx', async () => {
    stubApi({
      [ME_ROUTE]: () => Response.json(ME),
      [LIST_ROUTE]: () => problem(403, 'merchant_not_active'),
    });

    await expect(list()).rejects.toMatchObject({ status: 403 });
  });
});

describe('PEN1 pending merchant', () => {
  const pending = caller([READ, WRITE, CAPTURE], 'pending');

  it.each([
    ['overview', overview],
    ['payment intents', list],
    ['new payment intent', create],
    ['payment intent detail', detail],
  ])('sees the banner and triggers no payment call on %s', async (_page, page) => {
    const calls = stubPayments(pending);

    const html = await renderInShell(page);

    expect(html).toContain(BANNER);
    expect(new Set(calls.map(({ route }) => route))).toEqual(new Set([ME_ROUTE]));
  });

  it.each([
    ['payment intents', list],
    ['new payment intent', create],
    ['payment intent detail', detail],
  ])('reads that payments are closed on %s', async (_page, page) => {
    stubPayments(pending);

    await expect(renderInShell(page)).resolves.toContain(PAYMENTS_CLOSED);
  });

  it('is not offered payment creation on the overview', async () => {
    stubPayments(pending);

    expect(mainArea(await renderInShell(overview))).not.toContain(NEW_PAYMENT_HREF);
  });

  it('sees no banner once active', async () => {
    stubPayments(caller([READ]));

    expect(await renderInShell(overview)).not.toContain(BANNER);
  });
});

describe('payment controls', () => {
  it.each([
    ['overview', overview, [INTENT]],
    ['empty overview', overview, []],
    ['payment intents', list, [INTENT]],
    ['empty payment intents', list, []],
  ])('offer creation on %s only with payments.write', async (_page, page, intents) => {
    stubPayments(caller([READ, WRITE]), intents);
    expect(mainArea(await renderInShell(page))).toContain(NEW_PAYMENT_HREF);

    stubPayments(caller([READ, CAPTURE]), intents);
    expect(mainArea(await renderInShell(page))).not.toContain(NEW_PAYMENT_HREF);
  });

  it('open the creation form only with payments.write', async () => {
    stubPayments(caller([READ, WRITE]));
    expect(await renderInShell(create)).toContain(CREATE_FORM);

    stubPayments(caller([READ]));
    const html = await renderInShell(create);
    expect(html).toContain(NO_ACCESS);
    expect(html).not.toContain(CREATE_FORM);
  });

  it('offer authorize on the detail page only with payments.write', async () => {
    stubPayments(caller([READ, WRITE]), [PENDING_INTENT], PENDING_INTENT);
    const writer = await renderInShell(detail);
    expect(writer).toContain(AUTHORIZE_BUTTON);
    expect(writer).not.toContain(NO_MORE);

    stubPayments(caller([READ]), [PENDING_INTENT], PENDING_INTENT);
    const reader = await renderInShell(detail);
    expect(reader).not.toContain(AUTHORIZE_BUTTON);
    expect(reader).not.toContain(CAPTURE_BUTTON);
    expect(reader).toContain(NO_MORE);
  });

  it('offer capture on the detail page only with payments.capture', async () => {
    stubPayments(caller([READ, WRITE, CAPTURE]));
    const full = await renderInShell(detail);
    expect(full).toContain(CAPTURE_BUTTON);
    expect(full).not.toContain(NO_MORE);

    stubPayments(caller([READ, WRITE]));
    const html = await renderInShell(detail);
    expect(html).toContain(AUTHORIZE_BUTTON);
    expect(html).not.toContain(CAPTURE_BUTTON);
    expect(html).toContain(NO_MORE);
  });
});
