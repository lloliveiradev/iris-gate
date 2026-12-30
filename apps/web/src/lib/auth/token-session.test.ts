import { sealData } from 'iron-session';
import { describe, expect, it } from 'vitest';
import {
  isTokenPair,
  needsRefresh,
  parseDashboardSession,
  parsePlatformSession,
  withAccessToken,
  withTokenPair,
  type AccessToken,
  type DashboardSession,
  type PlatformSession,
  type TokenPair,
} from './token-session';

const NOW = Date.UTC(2026, 11, 30, 12, 0, 0);
const FIFTEEN_MINUTES_IN_SECONDS = 900;
const FAKE_ACCESS = 'fake-access-one';
const FAKE_ACCESS_NEXT = 'fake-access-two';
const FAKE_REFRESH = 'fake-refresh-one';
const FAKE_REFRESH_NEXT = 'fake-refresh-two';
const FAKE_API_KEY = 'fake-api-key';
const MERCHANT_ID = '11111111-1111-4111-8111-111111111111';

const PLATFORM_SESSION: PlatformSession = {
  accessToken: FAKE_ACCESS,
  refreshToken: FAKE_REFRESH,
  accessTokenExpiresAt: NOW,
};
const DASHBOARD_SESSION: DashboardSession = { ...PLATFORM_SESSION, merchantId: MERCHANT_ID };

const ACCESS_TOKEN: AccessToken = {
  access_token: FAKE_ACCESS_NEXT,
  token_type: 'Bearer',
  expires_in: FIFTEEN_MINUTES_IN_SECONDS,
  auth_time: '2026-12-30T12:00:00Z',
};
const TOKEN_PAIR: TokenPair = { ...ACCESS_TOKEN, refresh_token: FAKE_REFRESH_NEXT };

const PHASE_08_COOKIE = {
  apiKey: FAKE_API_KEY,
  merchant: { id: MERCHANT_ID, legalName: 'Acme', status: 'active' },
};

class NonPlainBox {
  readonly label = 'box';
}

describe('SES1 session allow-list', () => {
  it('copies only the platform fields', () => {
    const raw = { ...DASHBOARD_SESSION, ...PHASE_08_COOKIE };

    expect(parsePlatformSession(raw)).toStrictEqual(PLATFORM_SESSION);
  });

  it('copies only the dashboard fields', () => {
    const raw = { ...DASHBOARD_SESSION, ...PHASE_08_COOKIE };

    expect(parseDashboardSession(raw)).toStrictEqual(DASHBOARD_SESSION);
  });

  it('treats a phase 08 cookie as no session', () => {
    expect(parsePlatformSession(PHASE_08_COOKIE)).toBeNull();
    expect(parseDashboardSession(PHASE_08_COOKIE)).toBeNull();
  });

  it.each([
    ['undefined', undefined],
    ['null', null],
    ['a string', FAKE_ACCESS],
    ['an array', [DASHBOARD_SESSION]],
    ['an array with session fields', Object.assign([], DASHBOARD_SESSION)],
    ['a Date with session fields', Object.assign(new Date(), DASHBOARD_SESSION)],
    ['a class instance with session fields', Object.assign(new NonPlainBox(), DASHBOARD_SESSION)],
    ['an object inheriting session fields', Object.create(DASHBOARD_SESSION) as unknown],
    ['an empty object', {}],
    ['a missing access token', { ...DASHBOARD_SESSION, accessToken: undefined }],
    ['an empty access token', { ...DASHBOARD_SESSION, accessToken: '' }],
    ['an empty refresh token', { ...DASHBOARD_SESSION, refreshToken: '' }],
    ['a non-string refresh token', { ...DASHBOARD_SESSION, refreshToken: 42 }],
    ['a string expiry', { ...DASHBOARD_SESSION, accessTokenExpiresAt: String(NOW) }],
    ['a NaN expiry', { ...DASHBOARD_SESSION, accessTokenExpiresAt: Number.NaN }],
    ['an infinite expiry', { ...DASHBOARD_SESSION, accessTokenExpiresAt: Infinity }],
    ['a zero expiry', { ...DASHBOARD_SESSION, accessTokenExpiresAt: 0 }],
    ['a negative expiry', { ...DASHBOARD_SESSION, accessTokenExpiresAt: -1 }],
  ])('rejects %s', (_name, raw) => {
    expect(parsePlatformSession(raw)).toBeNull();
    expect(parseDashboardSession(raw)).toBeNull();
  });

  it.each([
    ['missing', undefined],
    ['empty', ''],
    ['not a string', 42],
  ])('rejects a dashboard session whose merchantId is %s', (_name, merchantId) => {
    expect(parseDashboardSession({ ...PLATFORM_SESSION, merchantId })).toBeNull();
  });
});

describe('SES2 access token expiry', () => {
  it('turns expires_in seconds into an epoch in milliseconds', () => {
    expect(withTokenPair(DASHBOARD_SESSION, TOKEN_PAIR, NOW)).toStrictEqual({
      accessToken: FAKE_ACCESS_NEXT,
      refreshToken: FAKE_REFRESH_NEXT,
      accessTokenExpiresAt: NOW + 900_000,
      merchantId: MERCHANT_ID,
    });
  });

  it('does not change the session it receives', () => {
    const session = { ...DASHBOARD_SESSION };

    withTokenPair(session, TOKEN_PAIR, NOW);

    expect(session).toStrictEqual(DASHBOARD_SESSION);
  });

  it.each([
    ['60.001 s before expiry', NOW - 60_001, false],
    ['60 s before expiry', NOW - 60_000, true],
    ['at expiry', NOW, true],
    ['after expiry', NOW + 1, true],
  ])('%s, needsRefresh is %s', (_name, now, expected) => {
    expect(needsRefresh(PLATFORM_SESSION, now)).toBe(expected);
  });

  it.each([0, -1, Number.NaN, Infinity, -Infinity])(
    'throws a clean RangeError in withTokenPair when expires_in is %s',
    (expires_in) => {
      let caught: unknown;
      try {
        withTokenPair(DASHBOARD_SESSION, { ...TOKEN_PAIR, expires_in }, NOW);
      } catch (err) {
        caught = err;
      }

      expect(caught).toBeInstanceOf(RangeError);
      expect(String(caught)).not.toContain(FAKE_ACCESS);
      expect(String(caught)).not.toContain(FAKE_ACCESS_NEXT);
      expect(String(caught)).not.toContain(FAKE_REFRESH);
      expect(String(caught)).not.toContain(FAKE_REFRESH_NEXT);
    },
  );
});

describe('SES3 access token replacement', () => {
  it('keeps the refresh token and the merchant', () => {
    expect(withAccessToken(DASHBOARD_SESSION, ACCESS_TOKEN, NOW)).toStrictEqual({
      accessToken: FAKE_ACCESS_NEXT,
      refreshToken: FAKE_REFRESH,
      accessTokenExpiresAt: NOW + 900_000,
      merchantId: MERCHANT_ID,
    });
  });

  it.each([0, -1, Number.NaN, Infinity, -Infinity])(
    'throws a clean RangeError when expires_in is %s',
    (expires_in) => {
      let caught: unknown;
      try {
        withAccessToken(DASHBOARD_SESSION, { ...ACCESS_TOKEN, expires_in }, NOW);
      } catch (err) {
        caught = err;
      }

      expect(caught).toBeInstanceOf(RangeError);
      expect(String(caught)).not.toContain(FAKE_ACCESS);
      expect(String(caught)).not.toContain(FAKE_ACCESS_NEXT);
      expect(String(caught)).not.toContain(FAKE_REFRESH);
    },
  );
});

describe('SES4 cookie size', () => {
  const MAX_COOKIE_BYTES = 4096;
  const COOKIE_ATTRIBUTES =
    'iris_admin_session=; Max-Age=604740; Path=/; HttpOnly; Secure; SameSite=lax';

  it('seals a session with a 1 KB access token into one cookie', async () => {
    const session: DashboardSession = {
      ...DASHBOARD_SESSION,
      accessToken: 'a'.repeat(1024),
      refreshToken: 'r'.repeat(128),
    };

    const seal = await sealData(session, { password: 'p'.repeat(32) });

    expect(Buffer.byteLength(seal + COOKIE_ATTRIBUTES)).toBeLessThan(MAX_COOKIE_BYTES);
  });
});

describe('SES5 token pair validation', () => {
  it('accepts a valid token pair', () => {
    expect(isTokenPair(TOKEN_PAIR)).toBe(true);
  });

  it('accepts a null-prototype plain object with valid fields', () => {
    const raw = Object.assign(Object.create(null) as Record<string, unknown>, TOKEN_PAIR);

    expect(isTokenPair(raw)).toBe(true);
  });

  it.each([
    ['undefined', undefined],
    ['null', null],
    ['a string', FAKE_ACCESS],
    ['an array', [TOKEN_PAIR]],
    ['an array with token fields', Object.assign([], TOKEN_PAIR)],
    ['a Date with token fields', Object.assign(new Date(), TOKEN_PAIR)],
    ['a class instance with token fields', Object.assign(new NonPlainBox(), TOKEN_PAIR)],
    ['an object inheriting token fields', Object.create(TOKEN_PAIR) as unknown],
    ['an empty access_token', { ...TOKEN_PAIR, access_token: '' }],
    ['an empty refresh_token', { ...TOKEN_PAIR, refresh_token: '' }],
    ['a missing token_type', { ...TOKEN_PAIR, token_type: undefined }],
    ['a wrong token_type', { ...TOKEN_PAIR, token_type: 'Basic' }],
    ['a lowercase token_type', { ...TOKEN_PAIR, token_type: 'bearer' }],
    ['a missing auth_time', { ...TOKEN_PAIR, auth_time: undefined }],
    ['an empty auth_time', { ...TOKEN_PAIR, auth_time: '' }],
    ['a non-string auth_time', { ...TOKEN_PAIR, auth_time: NOW }],
    ['a zero expires_in', { ...TOKEN_PAIR, expires_in: 0 }],
    ['a negative expires_in', { ...TOKEN_PAIR, expires_in: -1 }],
    ['a NaN expires_in', { ...TOKEN_PAIR, expires_in: Number.NaN }],
    ['an infinite expires_in', { ...TOKEN_PAIR, expires_in: Infinity }],
    ['a negative infinite expires_in', { ...TOKEN_PAIR, expires_in: -Infinity }],
    ['a string expires_in', { ...TOKEN_PAIR, expires_in: '900' }],
  ])('rejects %s', (_name, value) => {
    expect(isTokenPair(value)).toBe(false);
  });
});
