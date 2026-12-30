import { createElement, type ComponentType, type ReactNode } from 'react';
import { NextIntlClientProvider } from 'next-intl';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { env } from '@/lib/env';
import { sealDashboardSession, writePlatformSession } from '@/lib/session';
import {
  apiDown,
  dashboardSession,
  ME,
  platformSession,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { cookies, redirectOf, startRequest } from '@/test-support/next-request';
import messages from '../../../../messages/en.json';
import AdminMerchantsPage from './(console)/page';
import AdminLoginPage from './login/page';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));
// It needs the App Router, which a static render does not mount.
vi.mock('@/components/i18n/locale-switcher', () => ({ LocaleSwitcher: () => null }));

type SearchParams = Record<string, string | string[] | undefined>;

const LIST_ROUTE = 'GET /v1/platform/merchants';

function toHtml(page: ReactNode): string {
  const Provider = NextIntlClientProvider as ComponentType<{
    locale: string;
    timeZone: string;
    messages: typeof messages;
    children?: ReactNode;
  }>;
  return renderToStaticMarkup(
    createElement(Provider, { locale: 'en', timeZone: 'UTC', messages }, page),
  );
}

const openConsole = (searchParams: SearchParams = {}) =>
  AdminMerchantsPage({ searchParams: Promise.resolve(searchParams) });

const openLogin = (searchParams: SearchParams = {}) =>
  AdminLoginPage({ searchParams: Promise.resolve(searchParams) });

const merchantPage = (data: unknown[], nextCursor: string | null = null) => ({
  [LIST_ROUTE]: () => Response.json({ data, next_cursor: nextCursor }),
});

beforeEach(async () => {
  startRequest({ 'x-iris-path': '/en/admin' });
  await writePlatformSession(platformSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('ADM2 dashboard cookie copied into the admin cookie', () => {
  beforeEach(async () => {
    const copied = await sealDashboardSession(dashboardSession());
    (await cookies()).set(env.adminSessionCookieName, copied);
    stubApi({ [LIST_ROUTE]: () => problem(403, 'wrong_audience') });
  });

  it('renders NoAccess in the console instead of a redirect', async () => {
    const html = toHtml(await openConsole());

    expect(html).toContain(messages.admin.no_access.title);
    expect(html).not.toContain('<table');
  });

  it('renders the login form instead of going back to the console', async () => {
    expect(toHtml(await openLogin())).toContain('type="password"');
  });
});

describe('ADM3 merchant list', () => {
  it('sends the filter, the search and the cursor to the API, without a limit', async () => {
    const calls = stubApi(merchantPage([ME.merchant]));

    await openConsole({ status: 'pending', q: ' acme ', cursor: 'fake-cursor' });

    expect(calls.map(({ query }) => query)).toEqual([
      { status: 'pending', q: 'acme', cursor: 'fake-cursor' },
    ]);
  });

  it.each<[string, SearchParams]>([
    ['nothing', {}],
    ['an unknown status', { status: 'deleted' }],
    ['a repeated status', { status: ['pending', 'active'] }],
    ['the empty fields of the form', { status: '', q: '  ', cursor: '' }],
    ['a search with only control characters', { q: '\u0000\u0007\u001f' }],
    ['a cursor longer than the API accepts', { cursor: 'c'.repeat(513) }],
    ['a cursor with control characters', { cursor: 'cursor\u0000id' }],
    ['a cursor with whitespace', { cursor: 'cursor id' }],
    ['a limit', { limit: '0' }],
  ])('asks for every merchant when the URL has %s', async (_case, searchParams) => {
    const calls = stubApi(merchantPage([]));

    await openConsole(searchParams);

    expect(calls.map(({ query }) => query)).toEqual([{}]);
  });

  it('strips control characters from a search before trimming and cutting', async () => {
    const calls = stubApi(merchantPage([]));

    await openConsole({ q: `\u0000 ${'a'.repeat(119)}\u0007bc ` });

    expect(calls[0]?.query.q).toBe(`${'a'.repeat(119)}b`);
  });

  it('cuts a search longer than the API accepts', async () => {
    const calls = stubApi(merchantPage([]));

    await openConsole({ q: 'a'.repeat(121) });

    expect(calls[0]?.query.q).toHaveLength(120);
  });

  it('keeps a cursor at the maximum length', async () => {
    const cursor = 'c'.repeat(512);
    const calls = stubApi(merchantPage([]));

    await openConsole({ cursor });

    expect(calls[0]?.query.cursor).toBe(cursor);
  });

  it('shows the merchants and keeps the filters in the link to the next page', async () => {
    stubApi(merchantPage([ME.merchant], 'cursor/2'));

    const html = toHtml(await openConsole({ status: 'active', q: 'acme & co' }));

    expect(html).toContain(ME.merchant.legal_name);
    expect(html).toContain(ME.merchant.document);
    expect(html).toContain(
      'href="/en/admin?status=active&amp;q=acme+%26+co&amp;cursor=cursor%2F2"',
    );
    expect(html).not.toContain(messages.admin.merchants.first_page);
  });

  it('links back to the first page and drops the cursor', async () => {
    stubApi(merchantPage([ME.merchant]));

    const html = toHtml(await openConsole({ status: 'active', cursor: 'fake-cursor' }));

    expect(html).toContain('href="/en/admin?status=active"');
    expect(html).not.toContain(messages.admin.merchants.next_page);
  });

  it('says so when nothing matches', async () => {
    stubApi(merchantPage([]));

    expect(toHtml(await openConsole({ q: 'nobody' }))).toContain(messages.admin.merchants.empty);
  });

  it('leaves an API failure to error.tsx', async () => {
    stubApi({ [LIST_ROUTE]: apiDown });

    await expect(openConsole()).rejects.toThrow('fetch failed');
  });
});

describe('admin login page', () => {
  it('opens the console when the API accepts the session', async () => {
    stubApi(merchantPage([]));

    await expect(redirectOf(() => openLogin())).resolves.toBe('/en/admin');
    await expect(redirectOf(() => openLogin({ next: '/pt/admin?q=acme' }))).resolves.toBe(
      '/pt/admin?q=acme',
    );
  });

  it('explains why the session ended and keeps next', async () => {
    startRequest();

    const html = toHtml(await openLogin({ reason: 'session_ended', next: '/en/admin?q=acme' }));

    expect(html).toContain(messages.session.ended);
    expect(html).toContain('value="/en/admin?q=acme"');
  });
});
