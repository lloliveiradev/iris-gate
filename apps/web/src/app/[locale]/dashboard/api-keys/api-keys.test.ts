import type { ReactNode } from 'react';
import type { ApiKey, CurrentPrincipal } from '@iris-gate/sdk-web';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { writeDashboardSession } from '@/lib/session';
import {
  dashboardSession,
  FAKE_ACCESS,
  ME,
  MERCHANT_ID,
  OTHER_MERCHANT_ID,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { startRequest } from '@/test-support/next-request';
import { renderToHtml } from '@/test-support/render';
import messages from '../../../../../messages/en.json';
import DashboardLayout from '../layout';
import { revokeKeyAction } from './actions';
import ApiKeysPage from './page';

const refresh = vi.hoisted(() => vi.fn());
vi.mock('next/cache', () => ({ refresh, revalidatePath: vi.fn() }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));
// A closed Radix dialog renders none of its content on the server, so this one is always open.
vi.mock('@/components/ui/dialog', () => {
  const Open = ({ children }: { children?: ReactNode }) => children;
  return {
    Dialog: Open,
    DialogClose: Open,
    DialogContent: Open,
    DialogDescription: Open,
    DialogFooter: Open,
    DialogHeader: Open,
    DialogTitle: Open,
    DialogTrigger: Open,
  };
});

const copy = messages.api_keys;
const PAGE = '/en/dashboard/api-keys';
const ME_ROUTE = 'GET /v1/me';
const LIST_ROUTE = 'GET /v1/api-keys';
const KEY_ID = '44444444-4444-4444-8444-444444444444';
const REVOKE_ROUTE = `POST /v1/api-keys/${KEY_ID}/revoke`;
const MANAGE = 'api_keys.manage';
const FAKE_PUBLISHABLE = 'ipk_fakepub';
const FAKE_PUBLISHABLE_NEXT = 'ipk_fakepubnext';

const SECRET_KEY: ApiKey = {
  id: KEY_ID,
  kind: 'secret',
  name: 'Backend',
  prefix: 'fakesecret',
  scopes: [],
  status: 'active',
  created_at: '2026-12-01T12:00:00Z',
  last_used_at: '2026-12-15T12:00:00Z',
};

const PUBLISHABLE_KEY: ApiKey = {
  ...SECRET_KEY,
  id: '55555555-5555-4555-8555-555555555555',
  kind: 'publishable',
  name: 'Storefront',
  prefix: 'fakepub',
  publishable_key: FAKE_PUBLISHABLE,
  last_used_at: null,
};

function caller(permissions: string[], status = 'active'): CurrentPrincipal {
  return { ...ME, permissions, merchant: { ...ME.merchant, status } } as CurrentPrincipal;
}

function stubKeys(keys: ApiKey[], me = caller([MANAGE])) {
  return stubApi({
    [ME_ROUTE]: () => Response.json(me),
    [LIST_ROUTE]: () => Response.json({ data: keys }),
  });
}

async function renderPage(): Promise<string> {
  return renderToHtml(await ApiKeysPage());
}

/** Text of each cell, by row of the table body. The dialog of a row is part of its last cell. */
function tableRows(html: string): string[][] {
  const body = /<tbody[^>]*>(.*?)<\/tbody>/s.exec(html)?.[1] ?? '';
  return [...body.matchAll(/<tr[^>]*>(.*?)<\/tr>/gs)].map(([, row = '']) =>
    [...row.matchAll(/<td[^>]*>(.*?)<\/td>/gs)].map(([, cell = '']) =>
      cell.replace(/<[^>]+>/g, ''),
    ),
  );
}

/** Everything above the table, where the publishable keys are. */
function publishableCard(html: string): string {
  return html.slice(0, html.indexOf('<table'));
}

beforeEach(async () => {
  startRequest({ 'x-iris-path': PAGE });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
  refresh.mockClear();
});

describe('KEY1 key list', () => {
  it.each(['secret', 'restricted', 'publishable'] as const)('shows a %s key', async (kind) => {
    stubKeys([{ ...SECRET_KEY, kind }]);

    const [row] = tableRows(await renderPage());

    expect(row?.slice(0, 3)).toEqual([copy.kind[kind], 'Backend', 'fakesecret']);
    expect(row?.[3]).toContain('12/1/26');
    expect(row?.[4]).toContain('12/15/26');
  });

  it.each(['active', 'revoked', 'expired'] as const)('shows the %s status', async (status) => {
    stubKeys([{ ...SECRET_KEY, status }]);

    const [row] = tableRows(await renderPage());

    expect(row?.[5]).toBe(copy.status[status]);
  });

  it('says when a key was never used', async () => {
    stubKeys([{ ...SECRET_KEY, last_used_at: null }]);

    expect(tableRows(await renderPage())[0]?.[4]).toBe(copy.never_used);
  });

  it('shows when a key that is being replaced stops working', async () => {
    stubKeys([{ ...SECRET_KEY, expires_at: '2027-01-20T12:00:00Z' }]);

    const status = tableRows(await renderPage())[0]?.[5];

    expect(status).toContain(copy.status.active);
    expect(status).toContain('1/20/27');
  });

  it('offers revoke only on an active key, and names the key by name and prefix', async () => {
    stubKeys([
      SECRET_KEY,
      { ...SECRET_KEY, id: 'fake-revoked', status: 'revoked' },
      { ...SECRET_KEY, id: 'fake-expired', status: 'expired' },
    ]);

    const [active, revoked, expired] = tableRows(await renderPage());

    expect(active?.[6]).toContain('Revoke Backend?');
    expect(active?.[6]).toContain('fakesecret');
    expect(revoked?.[6]).toBe('');
    expect(expired?.[6]).toBe('');
  });

  it('says when the merchant has no key', async () => {
    stubKeys([]);

    await expect(renderPage()).resolves.toContain(copy.empty);
  });
});

describe('publishable key card', () => {
  it('shows the full value with a copy button', async () => {
    stubKeys([SECRET_KEY, PUBLISHABLE_KEY]);

    const card = publishableCard(await renderPage());

    expect(card).toContain(FAKE_PUBLISHABLE);
    expect(card).toContain(copy.copy);
    expect(card).not.toContain(copy.publishable.none);
  });

  it('shows both keys while one replaces the other', async () => {
    stubKeys([
      { ...PUBLISHABLE_KEY, id: 'fake-next', publishable_key: FAKE_PUBLISHABLE_NEXT },
      { ...PUBLISHABLE_KEY, expires_at: '2027-01-20T12:00:00Z' },
    ]);

    const card = publishableCard(await renderPage());

    expect(card.indexOf(FAKE_PUBLISHABLE_NEXT)).toBeGreaterThan(-1);
    expect(card.lastIndexOf(`${FAKE_PUBLISHABLE}<`)).toBeGreaterThan(
      card.indexOf(FAKE_PUBLISHABLE_NEXT),
    );
    expect(card).toContain('1/20/27');
  });

  it.each([
    ['no key', []],
    ['only a secret key', [SECRET_KEY]],
    ['only a revoked publishable key', [{ ...PUBLISHABLE_KEY, status: 'revoked' as const }]],
  ])('shows how to create one with %s', async (_case, keys) => {
    stubKeys(keys);

    const html = await renderPage();

    expect(html).toContain(copy.publishable.none);
    expect(html).toContain(`--merchant-id ${MERCHANT_ID} --kind publishable`);
    expect(html).not.toContain(FAKE_PUBLISHABLE);
  });
});

describe('KEY2 revoke', () => {
  it('revokes as the signed-in user, refreshes the list and returns no key data', async () => {
    const calls = stubApi({
      [REVOKE_ROUTE]: () => Response.json({ ...SECRET_KEY, status: 'revoked' }),
    });

    await expect(revokeKeyAction(MERCHANT_ID, KEY_ID)).resolves.toEqual({
      ok: true,
      data: undefined,
    });
    expect(calls.map(({ route }) => route)).toEqual([REVOKE_ROUTE]);
    expect(calls[0]?.headers.get('authorization')).toBe(`Bearer ${FAKE_ACCESS}`);
    expect(refresh).toHaveBeenCalledOnce();
  });

  it.each([
    [404, 'not_found'],
    [403, 'insufficient_scope'],
    [500, 'internal_error'],
  ])(
    'returns the code of a %i and keeps the list, so the dialog can show it',
    async (status, code) => {
      stubApi({ [REVOKE_ROUTE]: () => problem(status, code) });

      await expect(revokeKeyAction(MERCHANT_ID, KEY_ID)).resolves.toEqual({ ok: false, code });
      expect(refresh).not.toHaveBeenCalled();
    },
  );

  it('makes no API call when another merchant is active', async () => {
    const calls = stubApi({});

    await expect(revokeKeyAction(OTHER_MERCHANT_ID, KEY_ID)).resolves.toEqual({
      ok: false,
      code: 'active_merchant_changed',
    });
    expect(calls).toHaveLength(0);
  });
});

describe('KEY3 access', () => {
  it('renders NoAccess when the API answers insufficient_scope', async () => {
    stubApi({
      [ME_ROUTE]: () => Response.json(caller([])),
      [LIST_ROUTE]: () => problem(403, 'insufficient_scope'),
    });

    const html = await renderPage();

    expect(html).toContain(messages.dashboard.no_access.title);
    expect(html).not.toContain(copy.description);
  });

  it('leaves any other refusal to error.tsx', async () => {
    stubApi({
      [ME_ROUTE]: () => Response.json(caller([MANAGE])),
      [LIST_ROUTE]: () => problem(500, 'internal_error'),
    });

    await expect(ApiKeysPage()).rejects.toMatchObject({ status: 500 });
  });

  it.each([
    ['shows', [MANAGE], true],
    ['hides', ['payments.read'], false],
  ])('%s the sidebar entry by permission', async (_case, permissions, visible) => {
    stubKeys([], caller(permissions));

    const html = await renderToHtml(await DashboardLayout({ children: null }));

    expect(html.includes(`href="${PAGE}"`)).toBe(visible);
  });

  it('is open to a pending merchant', async () => {
    stubKeys([SECRET_KEY], caller([MANAGE], 'pending'));

    expect(tableRows(await renderPage())).toHaveLength(1);
  });
});
