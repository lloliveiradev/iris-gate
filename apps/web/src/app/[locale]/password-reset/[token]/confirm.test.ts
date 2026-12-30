import { createElement, type ComponentType, type ReactNode } from 'react';
import { PathParamsContext } from 'next/dist/shared/lib/hooks-client-context.shared-runtime';
import { NextIntlClientProvider } from 'next-intl';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readDashboardSession, writeDashboardSession } from '@/lib/session';
import { apiDown, dashboardSession, FAKE_PASSWORD, problem, stubApi } from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import messages from '../../../../../messages/en.json';
import { confirmPasswordResetAction } from './actions';
import ConfirmPasswordResetPage, { dynamic } from './page';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));
// It needs the App Router context, which only exists inside Next.js.
vi.mock('@/components/i18n/locale-switcher', () => ({ LocaleSwitcher: () => null }));

const CONFIRM_ROUTE = 'POST /v1/auth/password-reset/confirm';
const FAKE_RESET_TOKEN = 'fake-reset-token-one';
const MIN_LENGTH = 12;
const MAX_LENGTH = 128;

const changed = () => new Response(null, { status: 204 });

function submit(password = FAKE_PASSWORD) {
  const form = new FormData();
  form.set('token', FAKE_RESET_TOKEN);
  form.set('new_password', password);
  return confirmPasswordResetAction(undefined, form);
}

beforeEach(() => startRequest());

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('RST2 set the new password', () => {
  it('sends the user to login with a notice and without the token', async () => {
    const calls = stubApi({ [CONFIRM_ROUTE]: changed });

    await expect(redirectOf(() => submit())).resolves.toBe('/en/login?reason=password_changed');

    expect(calls).toHaveLength(1);
    expect(calls[0]?.body).toEqual({ token: FAKE_RESET_TOKEN, new_password: FAKE_PASSWORD });
  });

  it('clears the dashboard session of this browser', async () => {
    stubApi({ [CONFIRM_ROUTE]: changed });
    await writeDashboardSession(dashboardSession());

    await redirectOf(() => submit());

    await expect(readDashboardSession()).resolves.toBeNull();
  });

  it('reports a used or expired link as such', async () => {
    stubApi({ [CONFIRM_ROUTE]: () => problem(410, 'token_unavailable') });

    await expect(submit()).resolves.toEqual({ linkUnavailable: true });
  });

  it.each([
    ['a refused request', () => problem(400, 'validation_error'), /12 to 128 characters/],
    [
      'the rate limit',
      () => problem(429, 'rate_limited', { 'Retry-After': '42' }),
      /Try again in 42 seconds/,
    ],
    [
      'a rate limit without a wait time',
      () => problem(429, 'rate_limited'),
      /Try again in 60 seconds/,
    ],
    ['an API failure', () => problem(500, 'internal_error'), /unavailable/],
    ['a network failure', apiDown, /unavailable/],
  ])('explains %s, keeps the session and echoes no secret', async (_case, answer, message) => {
    stubApi({ [CONFIRM_ROUTE]: answer });
    await writeDashboardSession(dashboardSession());

    const state = await submit();

    expect(state.error).toMatch(message);
    expect(JSON.stringify(state)).not.toContain(FAKE_PASSWORD);
    expect(JSON.stringify(state)).not.toContain(FAKE_RESET_TOKEN);
    await expect(readDashboardSession()).resolves.not.toBeNull();
  });

  it.each([
    ['short', 'a'.repeat(MIN_LENGTH - 1)],
    ['long', 'a'.repeat(MAX_LENGTH + 1)],
    // Six code points, although `length` counts twelve.
    ['short in characters', '🔑'.repeat(MIN_LENGTH / 2)],
  ])('refuses a %s password without spending a request', async (_case, password) => {
    const calls = stubApi({});

    await expect(submit(password)).resolves.toEqual({
      error: expect.stringMatching(/12 to 128 characters/),
    });
    expect(calls).toHaveLength(0);
  });

  it.each([MIN_LENGTH, MAX_LENGTH])('accepts a password of %i characters', async (length) => {
    const calls = stubApi({ [CONFIRM_ROUTE]: changed });

    await redirectOf(() => submit('a'.repeat(length)));

    expect(calls).toHaveLength(1);
  });

  it('treats a non-string password field as empty without calling the API', async () => {
    const calls = stubApi({});
    const form = new FormData();
    form.set('token', FAKE_RESET_TOKEN);
    form.set('new_password', new File([FAKE_PASSWORD], 'password.txt'));

    await expect(confirmPasswordResetAction(undefined, form)).resolves.toEqual({
      error: expect.stringMatching(/12 to 128 characters/),
    });
    expect(calls).toHaveLength(0);
  });

  it('treats a non-string token field as empty', async () => {
    const calls = stubApi({ [CONFIRM_ROUTE]: () => problem(400, 'validation_error') });
    const form = new FormData();
    form.set('token', new File([FAKE_RESET_TOKEN], 'token.txt'));
    form.set('new_password', FAKE_PASSWORD);

    await confirmPasswordResetAction(undefined, form);

    expect(calls).toHaveLength(1);
    expect(calls[0]?.body).toEqual({ token: '', new_password: FAKE_PASSWORD });
  });
});

describe('RST3 open the link', () => {
  it('forces dynamic rendering', () => {
    expect(dynamic).toBe('force-dynamic');
  });

  it('renders the form and both logins without an API call', async () => {
    const calls = stubApi({});

    const html = await renderPage();

    expect(calls).toHaveLength(0);
    expect(html).toContain('name="new_password"');
    expect(html).toContain(`name="token" value="${FAKE_RESET_TOKEN}"`);
    expect(html).toContain('href="/en/login"');
    expect(html).toContain('href="/en/admin/login"');
  });

  it('disables submission until hydrated and renders a noscript note', async () => {
    stubApi({});

    const html = await renderPage();

    expect(html).toMatch(
      /<fieldset\b[^>]*\bdisabled\b[^>]*>[\s\S]*name="new_password"[\s\S]*type="submit"[\s\S]*<\/fieldset>/,
    );
    expect(html).toMatch(/<form\b[^>]*action="[^"]+"/);
    expect(html).toContain('<noscript>');
    expect(html).toContain(messages.password_reset.confirm.javascript_required);
  });

  it('puts the token in no link', async () => {
    stubApi({});

    const hrefs = (await renderPage()).match(/href="[^"]*"/g) ?? [];

    expect(hrefs.length).toBeGreaterThan(0);
    expect(hrefs.join()).not.toContain(FAKE_RESET_TOKEN);
  });
});

async function renderPage(): Promise<string> {
  const Provider = NextIntlClientProvider as ComponentType<{
    locale: string;
    timeZone: string;
    messages: typeof messages;
    children?: ReactNode;
  }>;
  return renderToStaticMarkup(
    createElement(
      PathParamsContext.Provider,
      { value: { locale: 'en', token: FAKE_RESET_TOKEN } },
      createElement(
        Provider,
        { locale: 'en', timeZone: 'UTC', messages },
        await ConfirmPasswordResetPage(),
      ),
    ),
  );
}
