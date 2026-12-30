import 'server-only';
import { unstable_rethrow } from 'next/navigation';
import { IrisApiError, type IrisClient } from '@iris-gate/sdk-web';
import { publicClient, requirePlatformClient } from '../api-client';
import { clearPlatformSession, readPlatformSession } from '../session';
import { isSessionEnded, toFailure, type ActionResult } from './api-outcome';
import { redirectToPlatformLogin, SESSION_ENDED } from './login-redirect';
import { isExpired } from './token-session';

const FORBIDDEN = 403;

export type PlatformData<T> = { kind: 'ready'; data: T } | { kind: 'forbidden' };

/**
 * Loads what a console page shows, and is its guard. `/v1/me` refuses platform tokens, so the
 * answer of the platform route itself decides: a refused session goes to login, and a 403 is
 * `forbidden`, never a redirect, which would loop with the login page. Any other failure is thrown
 * and keeps the session.
 */
export async function loadPlatformData<T>(
  load: (client: IrisClient) => Promise<T>,
): Promise<PlatformData<T>> {
  const client = await requirePlatformClient();
  try {
    return { kind: 'ready', data: await load(client) };
  } catch (err) {
    unstable_rethrow(err);
    if (isSessionEnded(err)) return redirectToPlatformLogin(SESSION_ENDED);
    if (err instanceof IrisApiError && err.status === FORBIDDEN) return { kind: 'forbidden' };
    throw err;
  }
}

/**
 * Runs a mutation of the platform console. It does not check the role: the API does. It redirects
 * to the admin login when the session has ended.
 */
export async function runPlatformAction<T>(
  run: (client: IrisClient) => Promise<T>,
): Promise<ActionResult<T>> {
  try {
    return { ok: true, data: await run(await requirePlatformClient()) };
  } catch (err) {
    unstable_rethrow(err);
    if (isSessionEnded(err)) {
      await clearPlatformSession();
      return redirectToPlatformLogin(SESSION_ENDED);
    }
    return toFailure(err);
  }
}

/** For the admin login page: only a session the API accepts skips the form. */
export async function isPlatformSignedIn(): Promise<boolean> {
  const session = await readPlatformSession();
  if (!session || isExpired(session, Date.now())) return false;
  try {
    const client = (await publicClient()).withAccessToken(session.accessToken);
    await client.listPlatformMerchants({ limit: 1 });
    return true;
  } catch {
    return false;
  }
}
