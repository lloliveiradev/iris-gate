import 'server-only';
import { cookies } from 'next/headers';
import { sealData, unsealData } from 'iron-session';
import {
  parseDashboardSession,
  parsePlatformSession,
  type DashboardSession,
  type PlatformSession,
} from './auth/token-session';
import { env, sessionPassword } from './env';

/** Lifetime of a refresh token: `REFRESH_TOKEN_TTL` in apps/api. */
const SESSION_TTL_SECONDS = 7 * 24 * 60 * 60;

export const sessionCookieOptions = {
  secure: process.env.NODE_ENV === 'production',
  httpOnly: true,
  // `strict` would drop the session when the user arrives from an email link.
  sameSite: 'lax',
  path: '/',
  maxAge: SESSION_TTL_SECONDS,
} as const;

/** Attributes used when clearing the session cookie, matching {@link sessionCookieOptions}. */
export const clearSessionCookieOptions = {
  ...sessionCookieOptions,
  maxAge: 0,
} as const;

/** Encrypts a session into a cookie value. */
export function sealDashboardSession(session: DashboardSession): Promise<string> {
  return seal(session);
}

/** Decrypts a cookie value. An expired, tampered or phase 08 cookie is no session. */
export async function unsealDashboardSession(sealed: string): Promise<DashboardSession | null> {
  return parseDashboardSession(await unseal(sealed));
}

export async function readDashboardSession(): Promise<DashboardSession | null> {
  const sealed = (await cookies()).get(env.sessionCookieName)?.value;
  return sealed ? unsealDashboardSession(sealed) : null;
}

/** Replaces the whole session. Only a Server Action may call it: a render cannot write cookies. */
export async function writeDashboardSession(session: DashboardSession): Promise<void> {
  const sealed = await sealDashboardSession(session);
  (await cookies()).set(env.sessionCookieName, sealed, sessionCookieOptions);
}

/** Only a Server Action may call it: a render cannot write cookies. */
export async function clearDashboardSession(): Promise<void> {
  (await cookies()).set(env.sessionCookieName, '', clearSessionCookieOptions);
}

/** Encrypts a platform console session into a cookie value. */
export function sealPlatformSession(session: PlatformSession): Promise<string> {
  return seal(session);
}

/**
 * Decrypts a platform console cookie value. It cannot tell whose token is inside, so a dashboard
 * cookie copied here is a session too: the API refuses its audience.
 */
export async function unsealPlatformSession(sealed: string): Promise<PlatformSession | null> {
  return parsePlatformSession(await unseal(sealed));
}

export async function readPlatformSession(): Promise<PlatformSession | null> {
  const sealed = (await cookies()).get(env.adminSessionCookieName)?.value;
  return sealed ? unsealPlatformSession(sealed) : null;
}

/** Replaces the whole session. Only a Server Action may call it: a render cannot write cookies. */
export async function writePlatformSession(session: PlatformSession): Promise<void> {
  const sealed = await sealPlatformSession(session);
  (await cookies()).set(env.adminSessionCookieName, sealed, sessionCookieOptions);
}

/** Only a Server Action may call it: a render cannot write cookies. */
export async function clearPlatformSession(): Promise<void> {
  (await cookies()).set(env.adminSessionCookieName, '', clearSessionCookieOptions);
}

function seal(session: PlatformSession): Promise<string> {
  return sealData(session, { password: sessionPassword(), ttl: SESSION_TTL_SECONDS });
}

function unseal(sealed: string): Promise<unknown> {
  return unsealData(sealed, { password: sessionPassword(), ttl: SESSION_TTL_SECONDS });
}
