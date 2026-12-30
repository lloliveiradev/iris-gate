import 'server-only';
import { cookies } from 'next/headers';
import { sealData, unsealData } from 'iron-session';
import { parseDashboardSession, type DashboardSession } from './auth/token-session';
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
  return sealData(session, { password: sessionPassword(), ttl: SESSION_TTL_SECONDS });
}

/** Decrypts a cookie value. An expired, tampered or phase 08 cookie is no session. */
export async function unsealDashboardSession(sealed: string): Promise<DashboardSession | null> {
  const raw = await unsealData<unknown>(sealed, {
    password: sessionPassword(),
    ttl: SESSION_TTL_SECONDS,
  });
  return parseDashboardSession(raw);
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
