import type { CurrentPrincipal } from '@iris-gate/sdk-web';
import { vi } from 'vitest';
import type { DashboardSession, PlatformSession, TokenPair } from '@/lib/auth/token-session';

export const MERCHANT_ID = '11111111-1111-4111-8111-111111111111';
export const OTHER_MERCHANT_ID = '33333333-3333-4333-8333-333333333333';
export const USER_ID = '22222222-2222-4222-8222-222222222222';
export const FAKE_EMAIL = 'ana@example.com';
export const FAKE_PASSWORD = 'fake-password-one';
export const FAKE_REFRESH = 'fake-refresh-one';
export const FAKE_REFRESH_NEXT = 'fake-refresh-two';
export const FAKE_LEGACY_CREDENTIAL = 'fake-legacy-credential';
export const FIFTEEN_MINUTES_MS = 900_000;

/** Unsigned token with the shape of an access token, for code that reads its `mid` claim. */
function fakeAccessToken(id: string): string {
  const segment = (value: object) => Buffer.from(JSON.stringify(value)).toString('base64url');
  return `${segment({ alg: 'EdDSA' })}.${segment({ jti: id, mid: MERCHANT_ID })}.fake-signature`;
}

export const FAKE_ACCESS = fakeAccessToken('one');
export const FAKE_ACCESS_NEXT = fakeAccessToken('two');

export const NEXT_PAIR: TokenPair = {
  access_token: FAKE_ACCESS_NEXT,
  token_type: 'Bearer',
  expires_in: FIFTEEN_MINUTES_MS / 1_000,
  auth_time: '2026-12-30T12:00:00Z',
  refresh_token: FAKE_REFRESH_NEXT,
};

export const ME: CurrentPrincipal = {
  principal: { type: 'user', id: USER_ID, email: FAKE_EMAIL, audience: 'iris-dashboard' },
  merchant: {
    id: MERCHANT_ID,
    legal_name: 'Acme Pagamentos LTDA',
    document: '12345678000100',
    contact_email: 'ops@acme.example.com',
    status: 'active',
    created_at: '2026-12-30T12:00:00Z',
  },
  permissions: ['payments.read'],
};

export function dashboardSession(overrides: Partial<DashboardSession> = {}): DashboardSession {
  return {
    accessToken: FAKE_ACCESS,
    refreshToken: FAKE_REFRESH,
    accessTokenExpiresAt: Date.now() + FIFTEEN_MINUTES_MS,
    merchantId: MERCHANT_ID,
    ...overrides,
  };
}

export function platformSession(overrides: Partial<PlatformSession> = {}): PlatformSession {
  return {
    accessToken: FAKE_ACCESS,
    refreshToken: FAKE_REFRESH,
    accessTokenExpiresAt: Date.now() + FIFTEEN_MINUTES_MS,
    ...overrides,
  };
}

export function problem(status: number, code: string, headers: HeadersInit = {}): Response {
  return Response.json({ type: 'about:blank', title: code, status, code }, { status, headers });
}

type Answer = () => Response | Promise<Response>;

/** Replaces `fetch` with an API that knows only `routes`, keyed by `METHOD /path`. */
export function stubApi(routes: Record<string, Answer>) {
  const calls: {
    route: string;
    query: Record<string, string>;
    headers: Headers;
    body: unknown;
  }[] = [];
  vi.stubGlobal('fetch', async (input: string | URL, init: RequestInit = {}) => {
    const url = new URL(input);
    const route = `${init.method ?? 'GET'} ${url.pathname}`;
    calls.push({
      route,
      query: Object.fromEntries(url.searchParams),
      headers: new Headers(init.headers),
      body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined,
    });
    const answer = routes[route];
    if (!answer) throw new Error(`unexpected API call: ${route}`);
    return answer();
  });
  return calls;
}

export function apiDown(): never {
  throw new TypeError('fetch failed');
}
