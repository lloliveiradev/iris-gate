import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiDown, FAKE_EMAIL, problem, stubApi } from '@/test-support/fakes';
import { startRequest } from '@/test-support/next-request';
import { requestPasswordResetAction } from './actions';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const RESET_ROUTE = 'POST /v1/auth/password-reset';
const UNKNOWN_EMAIL = 'nobody@example.com';

const accepted = () => new Response(null, { status: 202 });

function submit(email: string) {
  const form = new FormData();
  form.set('email', email);
  return requestPasswordResetAction(undefined, form);
}

beforeEach(() => startRequest());

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('RST1 request a password reset', () => {
  it('gives the same state for a known and an unknown email', async () => {
    const calls = stubApi({ [RESET_ROUTE]: accepted });

    const known = await submit(FAKE_EMAIL);
    const unknown = await submit(UNKNOWN_EMAIL);

    expect(known).toEqual({ sent: true });
    expect(unknown).toEqual(known);
    expect(calls.map(({ body }) => body)).toEqual([
      { email: FAKE_EMAIL },
      { email: UNKNOWN_EMAIL },
    ]);
  });

  it('trims the email before sending it', async () => {
    const calls = stubApi({ [RESET_ROUTE]: accepted });

    await submit(`  ${FAKE_EMAIL} `);

    expect(calls[0]?.body).toEqual({ email: FAKE_EMAIL });
  });

  it.each([
    ['a malformed email', () => problem(400, 'validation_error'), /valid email/],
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
  ])('explains %s and keeps the email in the form', async (_case, answer, message) => {
    stubApi({ [RESET_ROUTE]: answer });

    await expect(submit(FAKE_EMAIL)).resolves.toEqual({
      error: expect.stringMatching(message),
      email: FAKE_EMAIL,
    });
  });

  it('does not call the API without an email', async () => {
    const calls = stubApi({});

    await expect(submit('  ')).resolves.toHaveProperty('error');
    expect(calls).toHaveLength(0);
  });

  it('treats a non-string email field as empty without calling the API', async () => {
    const calls = stubApi({});
    const form = new FormData();
    form.set('email', new File([FAKE_EMAIL], 'email.txt'));

    await expect(requestPasswordResetAction(undefined, form)).resolves.toEqual({
      error: expect.stringMatching(/valid email/),
      email: '',
    });
    expect(calls).toHaveLength(0);
  });
});
