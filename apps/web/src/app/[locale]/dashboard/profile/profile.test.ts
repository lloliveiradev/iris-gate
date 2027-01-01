import type { CurrentPrincipal } from '@iris-gate/sdk-web';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readDashboardSession, writeDashboardSession } from '@/lib/session';
import {
  apiDown,
  dashboardSession,
  FAKE_ACCESS,
  FAKE_PASSWORD,
  ME,
  problem,
  stubApi,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { renderToHtml } from '@/test-support/render';
import messages from '../../../../../messages/en.json';
import DashboardLayout from '../layout';
import { changePasswordAction } from './actions';
import ProfilePage from './page';

vi.mock('next/cache', () => ({ refresh: vi.fn(), revalidatePath: vi.fn() }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const ME_ROUTE = 'GET /v1/me';
const CHANGE_ROUTE = 'POST /v1/auth/password-change';
const PROFILE_PATH = '/en/dashboard/profile';
const FAKE_NEW_PASSWORD = 'fake-password-two';
const FAKE_NAME = 'Ana Souza';
const MIN_LENGTH = 12;
const MAX_LENGTH = 128;

const text = messages.profile;
const changed = () => new Response(null, { status: 204 });

function submit(currentPassword = FAKE_PASSWORD, newPassword = FAKE_NEW_PASSWORD) {
  const form = new FormData();
  form.set('current_password', currentPassword);
  form.set('new_password', newPassword);
  return changePasswordAction(undefined, form);
}

function named(name?: string): CurrentPrincipal {
  return { ...ME, principal: { ...ME.principal, name } };
}

beforeEach(async () => {
  startRequest({ 'x-iris-path': PROFILE_PATH });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('PRO1 change the password', () => {
  it('sends both passwords as the signed-in user', async () => {
    const calls = stubApi({ [CHANGE_ROUTE]: changed });

    await redirectOf(() => submit());

    expect(calls).toHaveLength(1);
    expect(calls[0]?.body).toEqual({
      current_password: FAKE_PASSWORD,
      new_password: FAKE_NEW_PASSWORD,
    });
    expect(calls[0]?.headers.get('authorization')).toBe(`Bearer ${FAKE_ACCESS}`);
  });

  it('clears the session and goes to login with the notice', async () => {
    stubApi({ [CHANGE_ROUTE]: changed });

    await expect(redirectOf(() => submit())).resolves.toBe('/en/login?reason=password_changed');

    await expect(readDashboardSession()).resolves.toBeNull();
  });
});

describe('PRO2 wrong current password', () => {
  it('names the field and keeps the session', async () => {
    stubApi({ [CHANGE_ROUTE]: () => problem(401, 'invalid_credentials') });

    await expect(submit()).resolves.toEqual({
      error: text.password.errors.wrong_current,
      invalidField: 'current_password',
    });

    await expect(readDashboardSession()).resolves.not.toBeNull();
  });

  it('is not confused with a 401 that ends the session', async () => {
    stubApi({ [CHANGE_ROUTE]: () => problem(401, 'invalid_token') });

    await expect(redirectOf(() => submit())).resolves.toBe(
      `/en/login?reason=session_ended&next=${encodeURIComponent(PROFILE_PATH)}`,
    );

    await expect(readDashboardSession()).resolves.toBeNull();
  });
});

describe('PRO3 refused requests', () => {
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
    ['an API failure', () => problem(500, 'internal_error'), /could not confirm/],
    ['a network failure', apiDown, /could not confirm/],
  ])('explains %s, keeps the session and echoes no password', async (_case, answer, message) => {
    stubApi({ [CHANGE_ROUTE]: answer });

    const state = await submit();

    expect(state.error).toMatch(message);
    expect(JSON.stringify(state)).not.toContain(FAKE_PASSWORD);
    expect(JSON.stringify(state)).not.toContain(FAKE_NEW_PASSWORD);
    await expect(readDashboardSession()).resolves.not.toBeNull();
  });

  it.each([
    ['short', 'a'.repeat(MIN_LENGTH - 1)],
    ['long', 'a'.repeat(MAX_LENGTH + 1)],
    // Six code points, although `length` counts twelve.
    ['short in characters', '🔑'.repeat(MIN_LENGTH / 2)],
  ])('stops a %s new password before the API', async (_case, newPassword) => {
    const calls = stubApi({});

    await expect(submit(FAKE_PASSWORD, newPassword)).resolves.toEqual({
      error: expect.stringMatching(/12 to 128 characters/),
      invalidField: 'new_password',
    });
    expect(calls).toHaveLength(0);
  });

  it.each([MIN_LENGTH, MAX_LENGTH])('accepts a new password of %i characters', async (length) => {
    const calls = stubApi({ [CHANGE_ROUTE]: changed });

    await redirectOf(() => submit(FAKE_PASSWORD, 'a'.repeat(length)));

    expect(calls).toHaveLength(1);
  });

  it.each([
    ['empty', ''],
    ['non-string', new File([FAKE_PASSWORD], 'password.txt')],
  ])('asks for the current password when it is %s', async (_case, currentPassword) => {
    const calls = stubApi({});
    const form = new FormData();
    form.set('current_password', currentPassword);
    form.set('new_password', FAKE_NEW_PASSWORD);

    await expect(changePasswordAction(undefined, form)).resolves.toEqual({
      error: text.password.errors.missing_current,
      invalidField: 'current_password',
    });
    expect(calls).toHaveLength(0);
  });

  it('stops a current password longer than 128 characters before the API', async () => {
    const calls = stubApi({});

    await expect(submit('a'.repeat(MAX_LENGTH + 1), FAKE_NEW_PASSWORD)).resolves.toEqual({
      error: text.password.errors.refused
        .replace('{min}', String(MIN_LENGTH))
        .replace('{max}', String(MAX_LENGTH)),
    });
    expect(calls).toHaveLength(0);
  });

  it.each([
    ['valid passwords', FAKE_PASSWORD, FAKE_NEW_PASSWORD],
    ['invalid lengths', '', 'short'],
  ])('sends a request without a session to login (%s)', async (_case, current, next) => {
    startRequest({ 'x-iris-path': PROFILE_PATH });
    const calls = stubApi({});

    await expect(redirectOf(() => submit(current, next))).resolves.toBe(
      `/en/login?next=${encodeURIComponent(PROFILE_PATH)}`,
    );
    expect(calls).toHaveLength(0);
  });
});

describe('profile page', () => {
  async function renderPage(me: CurrentPrincipal): Promise<string> {
    stubApi({ [ME_ROUTE]: () => Response.json(me) });
    return renderToHtml(await DashboardLayout({ children: await ProfilePage() }));
  }

  it('shows the name as text and offers only the password fields', async () => {
    const html = await renderPage(named(FAKE_NAME));
    const main = html.slice(html.indexOf('<main'));

    expect(main).toContain(FAKE_NAME);
    expect([...main.matchAll(/<input[^>]* name="([^"]*)"/g)].map(([, name]) => name)).toEqual([
      'current_password',
      'new_password',
    ]);
  });

  it('says so when the user has no name', async () => {
    await expect(renderPage(named())).resolves.toContain(text.name_missing);
  });

  it('is linked from the sidebar footer for any role', async () => {
    const html = await renderPage({ ...named(FAKE_NAME), permissions: [] });
    const footer = html.slice(html.indexOf('</nav>'), html.indexOf('</aside>'));

    expect(footer).toContain(`href="${PROFILE_PATH}"`);
    expect(footer).toContain(text.title);
  });

  it('sends an anonymous visitor to login', async () => {
    startRequest({ 'x-iris-path': PROFILE_PATH });

    await expect(redirectOf(() => ProfilePage())).resolves.toBe(
      `/en/login?next=${encodeURIComponent(PROFILE_PATH)}`,
    );
  });
});
