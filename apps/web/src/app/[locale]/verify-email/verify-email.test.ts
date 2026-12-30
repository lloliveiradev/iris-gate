import { createElement, type ComponentType, type ReactNode } from 'react';
import { NextIntlClientProvider } from 'next-intl';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiDown, FAKE_EMAIL, problem, stubApi } from '@/test-support/fakes';
import { startRequest } from '@/test-support/next-request';
import messages from '../../../../messages/en.json';
import CheckEmailPage from '../signup/check-email/page';
import { verifyEmailAction } from './[token]/actions';
import VerifyEmailPage from './[token]/page';
import { resendVerificationAction } from './resend-action';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));
// It needs the App Router context, which only exists inside Next.js.
vi.mock('@/components/i18n/locale-switcher', () => ({ LocaleSwitcher: () => null }));

const VERIFY_ROUTE = 'POST /v1/auth/verify-email';
const RESEND_ROUTE = 'POST /v1/auth/resend-verification';
const FAKE_TOKEN = 'fake-verification-token';

const { errors } = messages.verify_email.resend;

function render(page: ReactNode): string {
  const Provider = NextIntlClientProvider as ComponentType<{
    locale: string;
    messages: typeof messages;
    children?: ReactNode;
  }>;
  return renderToStaticMarkup(createElement(Provider, { locale: 'en', messages }, page));
}

function confirm() {
  const form = new FormData();
  form.set('token', FAKE_TOKEN);
  return verifyEmailAction({}, form);
}

function resend(email: string) {
  const form = new FormData();
  form.set('email', email);
  return resendVerificationAction({}, form);
}

beforeEach(() => {
  startRequest();
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('VER1 opening the link', () => {
  it('shows a confirm button and makes no API call', async () => {
    const calls = stubApi({});

    const html = render(await VerifyEmailPage({ params: Promise.resolve({ token: FAKE_TOKEN }) }));

    expect(html).toContain(messages.verify_email.confirm.submit);
    expect(html).toContain('<form');
    expect(calls).toHaveLength(0);
  });

  it('keeps the button disabled until the page can post it with an origin', async () => {
    stubApi({});

    const html = render(await VerifyEmailPage({ params: Promise.resolve({ token: FAKE_TOKEN }) }));

    expect(html).toMatch(
      /<button[^>]* type="submit"[^>]* disabled=""|<button[^>]* disabled=""[^>]* type="submit"/,
    );
    expect(html).toContain('<noscript>');
    expect(html).toContain(messages.verify_email.confirm.javascript_required);
  });
});

describe('VER2 confirming', () => {
  it.each([
    ['204', () => new Response(null, { status: 204 }), 'verified'],
    ['410', () => problem(410, 'token_invalid'), 'expired'],
    ['400', () => problem(400, 'validation_error'), 'invalid'],
    ['500', () => problem(500, 'internal'), 'unavailable'],
    ['no answer', apiDown, 'unavailable'],
  ])('maps %s and never returns the token', async (_case, answer, outcome) => {
    const calls = stubApi({ [VERIFY_ROUTE]: answer });

    await expect(confirm()).resolves.toEqual({ outcome });

    expect(calls).toHaveLength(1);
    expect(calls[0]?.body).toEqual({ token: FAKE_TOKEN });
  });
});

describe('resend', () => {
  it('reports an accepted request without naming the address', async () => {
    const calls = stubApi({ [RESEND_ROUTE]: () => new Response(null, { status: 202 }) });

    await expect(resend(` ${FAKE_EMAIL} `)).resolves.toEqual({ sent: true });

    expect(calls[0]?.body).toEqual({ email: FAKE_EMAIL });
  });

  it.each([
    ['malformed email', () => problem(400, 'validation_error'), errors.email],
    [
      'rate limit',
      () => problem(429, 'rate_limited', { 'Retry-After': '42' }),
      expect.stringMatching(/Try again in 42 seconds/),
    ],
    [
      'rate limit without Retry-After',
      () => problem(429, 'rate_limited'),
      expect.stringMatching(/Try again in 60 seconds/),
    ],
    ['server error', () => problem(500, 'internal'), errors.unavailable],
    ['API down', apiDown, errors.unavailable],
  ])('explains a %s', async (_case, answer, error) => {
    stubApi({ [RESEND_ROUTE]: answer });

    await expect(resend(FAKE_EMAIL)).resolves.toEqual({ error, email: FAKE_EMAIL });
  });

  it('does not call the API without an email', async () => {
    const calls = stubApi({});

    await expect(resend(' ')).resolves.toEqual({ error: errors.email, email: '' });
    expect(calls).toHaveLength(0);
  });

  it('is offered on the check-email page, which makes no API call', async () => {
    const calls = stubApi({});

    const html = render(await CheckEmailPage());

    expect(html).toContain(messages.verify_email.resend.submit);
    expect(calls).toHaveLength(0);
  });
});
