import { createElement, type ComponentType, type ReactNode } from 'react';
import { NextIntlClientProvider } from 'next-intl';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readDashboardSession, writeDashboardSession } from '@/lib/session';
import {
  apiDown,
  dashboardSession,
  FAKE_ACCESS,
  FAKE_ACCESS_NEXT,
  FAKE_EMAIL,
  FAKE_PASSWORD,
  FAKE_REFRESH_NEXT,
  FIFTEEN_MINUTES_MS,
  ME,
  MERCHANT_ID,
  NEXT_PAIR,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import messages from '../../../../../messages/en.json';
import { acceptInvitationAction, type AcceptChoice } from './actions';
import AcceptInvitationPage from './page';

const { FAKE_INVITATION } = vi.hoisted(() => ({ FAKE_INVITATION: 'fake-invitation-token-one' }));

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));
vi.mock('next/navigation', async (importOriginal) => ({
  ...(await importOriginal<typeof import('next/navigation')>()),
  useParams: () => ({ token: FAKE_INVITATION }),
}));

const ACCEPT_ROUTE = `POST /v1/invitations/${FAKE_INVITATION}/accept`;
const LOGOUT_ROUTE = 'POST /v1/auth/logout';
const ME_ROUTE = 'GET /v1/me';
const NOW = Date.UTC(2026, 11, 30, 12, 0, 0);
const FAKE_NAME = 'Ana Souza';
const PREVIOUS_MERCHANT_ID = 'fake-previous-merchant';

const CHOICES: AcceptChoice[] = ['new', 'existing', 'session'];

function submit(choice: string, fields: Record<string, string> = {}) {
  const form = new FormData();
  const values = {
    token: FAKE_INVITATION,
    choice,
    name: FAKE_NAME,
    password: FAKE_PASSWORD,
    ...fields,
  };
  for (const [name, value] of Object.entries(values)) form.set(name, value);
  return acceptInvitationAction({}, form);
}

function signIn(overrides = {}) {
  return writeDashboardSession(
    dashboardSession({ merchantId: PREVIOUS_MERCHANT_ID, ...overrides }),
  );
}

beforeEach(() => {
  vi.useFakeTimers({ now: NOW, toFake: ['Date'] });
  startRequest({ 'x-iris-path': `/en/invitations/${FAKE_INVITATION}` });
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('INV1 request of each choice', () => {
  // Every case runs with a session in the browser: only "accept as" may use it.
  it.each([
    ['new', { name: FAKE_NAME, password: FAKE_PASSWORD }, null],
    ['existing', { password: FAKE_PASSWORD }, null],
    ['session', {}, `Bearer ${FAKE_ACCESS}`],
  ])('sends the body and the header of "%s"', async (choice, body, authorization) => {
    await signIn();
    const calls = stubApi({ [ACCEPT_ROUTE]: () => problem(410, 'invitation_unavailable') });

    await submit(choice);

    expect(calls).toHaveLength(1);
    expect(calls[0]?.body).toEqual(body);
    expect(calls[0]?.headers.get('authorization')).toBe(authorization);
  });

  it.each([
    ['new', { name: '  ' }, /name/],
    ['new', { name: 'a'.repeat(121) }, /120 characters/],
    ['new', { password: 'a'.repeat(11) }, /12 to 128/],
    ['new', { password: 'a'.repeat(129) }, /12 to 128/],
    ['existing', { password: '' }, /current password/],
    ['existing', { password: 'a'.repeat(129) }, /128 characters/],
  ])('refuses "%s" with %o before calling the API', async (choice, fields, message) => {
    const calls = stubApi({});

    await expect(submit(choice, fields)).resolves.toMatchObject({
      choice,
      error: expect.stringMatching(message),
    });
    expect(calls).toHaveLength(0);
  });

  it('counts code points, as the API does', async () => {
    const calls = stubApi({ [ACCEPT_ROUTE]: () => problem(410, 'invitation_unavailable') });

    await submit('new', { name: '😀'.repeat(120) });

    expect(calls).toHaveLength(1);
  });

  it('does not accept without a proof when the session is gone', async () => {
    const calls = stubApi({});

    await expect(submit('session')).resolves.toMatchObject({
      error: expect.stringMatching(/no longer signed in.*I already have an account/),
    });
    expect(calls).toHaveLength(0);
  });

  it('asks to try again, and keeps the session, when its access token could not be refreshed', async () => {
    await signIn({ accessTokenExpiresAt: NOW });
    const calls = stubApi({});

    await expect(submit('session')).resolves.toMatchObject({
      error: expect.stringMatching(/try again/i),
    });
    expect(calls).toHaveLength(0);
    await expect(readDashboardSession()).resolves.not.toBeNull();
  });
});

describe('INV2 refused proof', () => {
  it.each([
    ['new', 'invalid_credentials', /already has an account.*I already have an account/],
    ['existing', 'invalid_credentials', /password is incorrect/],
    ['session', 'authentication_required', /current session.*I already have an account/],
    ['session', 'invalid_credentials', /current session.*I already have an account/],
  ])('keeps the session after "%s" answers %s', async (choice, code, message) => {
    await signIn();
    const before = await readDashboardSession();
    const calls = stubApi({ [ACCEPT_ROUTE]: () => problem(401, code) });

    const state = await submit(choice);

    expect(state).toMatchObject({ choice, error: expect.stringMatching(message) });
    expect(state.unavailable).toBeUndefined();
    expect(calls.map(({ route }) => route)).toEqual([ACCEPT_ROUTE]);
    await expect(readDashboardSession()).resolves.toEqual(before);
  });
});

describe('INV3 other failures', () => {
  it.each(CHOICES)('ends with one message on 410 for "%s"', async (choice) => {
    await signIn();
    stubApi({ [ACCEPT_ROUTE]: () => problem(410, 'invitation_unavailable') });

    await expect(submit(choice)).resolves.toEqual({ unavailable: true });
    await expect(readDashboardSession()).resolves.toMatchObject({ accessToken: FAKE_ACCESS });
  });

  it.each([
    ['new', /Enter your name/],
    ['existing', /may not have an account yet.*I am new/],
    ['session', /may not have an account yet.*I am new/],
  ])('explains 400 for "%s"', async (choice, message) => {
    await signIn();
    stubApi({ [ACCEPT_ROUTE]: () => problem(400, 'validation_error') });

    await expect(submit(choice)).resolves.toMatchObject({
      choice,
      error: expect.stringMatching(message),
    });
  });

  it.each([
    ['429', () => problem(429, 'rate_limited', { 'Retry-After': '42' }), /in 42 seconds/],
    ['429 without a delay', () => problem(429, 'rate_limited'), /in 60 seconds/],
    ['500', () => problem(500, 'internal_error'), /could not be accepted right now/],
    ['an answer without tokens', () => Response.json({}), /could not be accepted right now/],
    ['no answer', apiDown, /could not be accepted right now/],
  ])('explains %s and keeps the session', async (_case, answer, message) => {
    await signIn();
    const calls = stubApi({ [ACCEPT_ROUTE]: answer });

    const state = await submit('new');

    expect(state).toMatchObject({ name: FAKE_NAME, error: expect.stringMatching(message) });
    expect(JSON.stringify(state)).not.toContain(FAKE_PASSWORD);
    expect(JSON.stringify(state)).not.toContain(FAKE_INVITATION);
    expect(calls).toHaveLength(1);
    await expect(readDashboardSession()).resolves.toMatchObject({ accessToken: FAKE_ACCESS });
  });
});

describe('INV4 success', () => {
  const joined = {
    accessToken: FAKE_ACCESS_NEXT,
    refreshToken: FAKE_REFRESH_NEXT,
    accessTokenExpiresAt: NOW + FIFTEEN_MINUTES_MS,
    merchantId: MERCHANT_ID,
  };

  it.each(CHOICES)('replaces the session and logs the old one out for "%s"', async (choice) => {
    await signIn();
    const calls = stubApi({
      [ACCEPT_ROUTE]: () => Response.json(NEXT_PAIR),
      [LOGOUT_ROUTE]: () => new Response(null, { status: 204 }),
    });

    await expect(redirectOf(() => submit(choice))).resolves.toBe('/en/dashboard');

    expect(calls.map(({ route }) => route)).toEqual([ACCEPT_ROUTE, LOGOUT_ROUTE]);
    expect(calls[1]?.headers.get('authorization')).toBe(`Bearer ${FAKE_ACCESS}`);
    await expect(readDashboardSession()).resolves.toEqual(joined);
  });

  it.each([
    ['refuses the old token', () => problem(401, 'invalid_token')],
    ['is down', apiDown],
  ])('keeps the new session when the logout %s', async (_case, answer) => {
    await signIn();
    stubApi({ [ACCEPT_ROUTE]: () => Response.json(NEXT_PAIR), [LOGOUT_ROUTE]: answer });

    await expect(redirectOf(() => submit('existing'))).resolves.toBe('/en/dashboard');
    await expect(readDashboardSession()).resolves.toEqual(joined);
  });

  it('opens a session in a browser that had none', async () => {
    const calls = stubApi({ [ACCEPT_ROUTE]: () => Response.json(NEXT_PAIR) });

    await expect(redirectOf(() => submit('new'))).resolves.toBe('/en/dashboard');

    expect(calls).toHaveLength(1);
    await expect(readDashboardSession()).resolves.toEqual(joined);
  });
});

describe('INV5 opening the link', () => {
  async function open(): Promise<string> {
    const Provider = NextIntlClientProvider as ComponentType<{
      locale: string;
      messages: typeof messages;
      children?: ReactNode;
    }>;
    return renderToStaticMarkup(
      createElement(Provider, { locale: 'en', messages }, await AcceptInvitationPage()),
    );
  }

  it('makes no API call without a session', async () => {
    const calls = stubApi({});

    const html = await open();

    expect(calls).toHaveLength(0);
    expect(html).toContain('I am new');
    expect(html).toContain('I already have an account');
    expect(html).not.toContain('Accept as');
  });

  it('only asks who is signed in, and offers that account first', async () => {
    await signIn();
    const calls = stubApi({ [ME_ROUTE]: () => Response.json(ME) });

    const html = await open();

    expect(calls.map(({ route }) => route)).toEqual([ME_ROUTE]);
    expect(html.indexOf(`Accept as ${FAKE_EMAIL}`)).toBeGreaterThan(-1);
    expect(html.indexOf(`Accept as ${FAKE_EMAIL}`)).toBeLessThan(html.indexOf('I am new'));
  });

  // A redirect to login would carry the path of this page, and with it the token, in `next`.
  it.each([
    ['refuses the session', () => problem(401, 'invalid_token')],
    ['reports a suspended merchant', () => problem(403, 'merchant_not_active')],
    ['is down', apiDown],
  ])('still offers both forms, without a redirect, when /v1/me %s', async (_case, answer) => {
    await signIn();
    stubApi({ [ME_ROUTE]: answer });

    const html = await open();

    expect(html).toContain('I am new');
    expect(html).not.toContain('Accept as');
    await expect(readDashboardSession()).resolves.not.toBeNull();
  });

  it('never submits natively: the button waits for React', async () => {
    stubApi({});

    expect(await open()).toMatch(/<fieldset[^>]* disabled=""/);
  });
});
