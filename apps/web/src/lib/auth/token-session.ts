/** Mirrors the `AccessToken` schema of `libs/contracts/http/identity.openapi.yaml`. */
export interface AccessToken {
  access_token: string;
  token_type: 'Bearer';
  /** Access token lifetime in seconds. */
  expires_in: number;
  auth_time: string;
}

/** Mirrors the `TokenPair` schema of `libs/contracts/http/identity.openapi.yaml`. */
export interface TokenPair extends AccessToken {
  refresh_token: string;
}

/** What the platform console cookie holds. */
export interface PlatformSession {
  accessToken: string;
  refreshToken: string;
  /** Epoch milliseconds. */
  accessTokenExpiresAt: number;
}

/** What the merchant dashboard cookie holds. */
export interface DashboardSession extends PlatformSession {
  merchantId: string;
}

const MILLISECONDS_PER_SECOND = 1_000;
const REFRESH_MARGIN_MS = 60_000;

/**
 * Reads an unsealed cookie as an allow-list: only the known fields are copied, so an API key left
 * by a phase 08 cookie is never sealed again. Anything malformed is no session.
 */
export function parsePlatformSession(raw: unknown): PlatformSession | null {
  if (!isPlainObject(raw)) return null;
  const accessToken = ownField(raw, 'accessToken');
  const refreshToken = ownField(raw, 'refreshToken');
  const accessTokenExpiresAt = ownField(raw, 'accessTokenExpiresAt');
  if (!isNonEmptyString(accessToken) || !isNonEmptyString(refreshToken)) return null;
  if (!isPositiveNumber(accessTokenExpiresAt)) return null;
  return { accessToken, refreshToken, accessTokenExpiresAt };
}

/** Same allow-list as {@link parsePlatformSession}, plus a required `merchantId`. */
export function parseDashboardSession(raw: unknown): DashboardSession | null {
  if (!isPlainObject(raw)) return null;
  const session = parsePlatformSession(raw);
  if (!session) return null;
  const merchantId = ownField(raw, 'merchantId');
  return isNonEmptyString(merchantId) ? { ...session, merchantId } : null;
}

/** Returns the session with both tokens replaced, after a refresh. */
export function withTokenPair<S extends PlatformSession>(
  session: S,
  pair: TokenPair,
  now: number,
): S {
  return { ...withAccessToken(session, pair, now), refreshToken: pair.refresh_token };
}

/** Returns the session with only the access token replaced, after a reauthentication. */
export function withAccessToken<S extends PlatformSession>(
  session: S,
  token: AccessToken,
  now: number,
): S {
  if (!isPositiveNumber(token.expires_in)) {
    throw new RangeError('access token expires_in must be a positive finite number');
  }
  return {
    ...session,
    accessToken: token.access_token,
    accessTokenExpiresAt: now + token.expires_in * MILLISECONDS_PER_SECOND,
  };
}

/** Tells whether the access token has expired or expires within 60 seconds. */
export function needsRefresh(session: PlatformSession, now: number): boolean {
  return now >= session.accessTokenExpiresAt - REFRESH_MARGIN_MS;
}

/** Tells whether the access token no longer works. */
export function isExpired(session: PlatformSession, now: number): boolean {
  return now >= session.accessTokenExpiresAt;
}

/** Builds the session of a new login. It takes nothing from a previous one. */
export function newDashboardSession(
  pair: TokenPair,
  merchantId: string,
  now: number,
): DashboardSession {
  return { ...newPlatformSession(pair, now), merchantId };
}

/** Same as {@link newDashboardSession}, for the platform console. */
export function newPlatformSession(pair: TokenPair, now: number): PlatformSession {
  return withTokenPair({ accessToken: '', refreshToken: '', accessTokenExpiresAt: 0 }, pair, now);
}

/**
 * Reads the active merchant (`mid`) of an access token that came straight from the API. The
 * signature is not checked, so never use it on a token that anyone else supplied.
 */
export function merchantClaim(accessToken: string): string | undefined {
  try {
    const payload = Buffer.from(accessToken.split('.')[1] ?? '', 'base64url').toString('utf8');
    const claims: unknown = JSON.parse(payload);
    const merchantId = isPlainObject(claims) ? ownField(claims, 'mid') : undefined;
    return isNonEmptyString(merchantId) ? merchantId : undefined;
  } catch {
    return undefined;
  }
}

/** Tells whether an API answer really carries a usable token pair. */
export function isTokenPair(value: unknown): value is TokenPair {
  if (!isPlainObject(value)) return false;
  const accessToken = ownField(value, 'access_token');
  const refreshToken = ownField(value, 'refresh_token');
  const tokenType = ownField(value, 'token_type');
  const expiresIn = ownField(value, 'expires_in');
  const authTime = ownField(value, 'auth_time');
  return (
    isNonEmptyString(accessToken) &&
    isNonEmptyString(refreshToken) &&
    tokenType === 'Bearer' &&
    isPositiveNumber(expiresIn) &&
    isNonEmptyString(authTime)
  );
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const proto: unknown = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

function ownField(record: Record<string, unknown>, key: string): unknown {
  return Object.hasOwn(record, key) ? record[key] : undefined;
}

function isNonEmptyString(value: unknown): value is string {
  return typeof value === 'string' && value !== '';
}

function isPositiveNumber(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0;
}
