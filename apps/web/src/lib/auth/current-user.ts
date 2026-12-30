import 'server-only';
import { cache } from 'react';
import { refresh } from 'next/cache';
import { unstable_rethrow } from 'next/navigation';
import type { CurrentPrincipal } from '@iris-gate/sdk-web';
import { authenticatedClient, publicClient } from '../api-client';
import { clearDashboardSession, readDashboardSession } from '../session';
import { apiErrorCode, isSessionEnded, MERCHANT_NOT_ACTIVE } from './api-outcome';
import { redirectToLogin, SESSION_ENDED } from './login-redirect';
import { MerchantSuspendedError } from './merchant-suspended';
import { isExpired } from './token-session';

const WRONG_AUDIENCE = 'wrong_audience';
const INSUFFICIENT_SCOPE = 'insufficient_scope';

export type DashboardAccess = { kind: 'ready'; me: CurrentPrincipal } | { kind: 'suspended' };

/**
 * Resolves the caller through `GET /v1/me`, once per request. It redirects to login when there is
 * no session or the API refuses it, and throws on any other failure, which keeps the session.
 */
export const loadDashboardAccess = cache(async (): Promise<DashboardAccess> => {
  const client = await authenticatedClient();
  try {
    return { kind: 'ready', me: await client.me() };
  } catch (err) {
    // This route is open to pending merchants, so here the code can only mean "suspended".
    if (apiErrorCode(err) === MERCHANT_NOT_ACTIVE) return { kind: 'suspended' };
    if (endsSession(err)) return redirectToLogin(SESSION_ENDED);
    throw err;
  }
});

/**
 * Guard of every dashboard page. The layout is not one: it does not run again on a client
 * navigation, and Next.js renders the page even when the layout leaves it out.
 */
export async function requireDashboardUser(): Promise<CurrentPrincipal> {
  const access = await loadDashboardAccess();
  if (access.kind === 'suspended') throw new MerchantSuspendedError();
  return access.me;
}

/** Decides what the UI offers. The API is the only authority on what the caller may do. */
export function can(me: CurrentPrincipal, permission: string): boolean {
  return me.permissions.some((granted) => granted === permission);
}

/** The payment routes answer 403 `merchant_not_active` until the merchant is approved. */
export function isPendingMerchant(me: CurrentPrincipal): boolean {
  return me.merchant.status === 'pending';
}

/**
 * Waits for the API call of a page. It gives `null` when the caller's role does not allow the call,
 * and the page then renders `NoAccess`. Any other failure goes on to `error.tsx`.
 */
export async function unlessForbidden<T>(call: Promise<T>): Promise<T | null> {
  try {
    return await call;
  } catch (err) {
    if (apiErrorCode(err) === INSUFFICIENT_SCOPE) return null;
    throw err;
  }
}

/** For the login page: a cookie alone proves nothing, and trusting it would loop with the dashboard. */
export async function isSignedIn(): Promise<boolean> {
  const session = await readDashboardSession();
  if (!session || isExpired(session, Date.now())) return false;
  try {
    await (await publicClient()).withAccessToken(session.accessToken).me();
    return true;
  } catch {
    return false;
  }
}

/**
 * First call in every `catch` around an API call of a dashboard Server Action. It returns only when
 * the failure is left for the action to report. When the merchant is not active it also refreshes
 * the page, and `/v1/me` decides whether the suspended screen appears.
 */
export async function settleAccessFailure(err: unknown): Promise<void> {
  unstable_rethrow(err);
  if (endsSession(err)) {
    await clearDashboardSession();
    await redirectToLogin(SESSION_ENDED);
  }
  if (apiErrorCode(err) === MERCHANT_NOT_ACTIVE) refresh();
}

function endsSession(err: unknown): boolean {
  return isSessionEnded(err) || apiErrorCode(err) === WRONG_AUDIENCE;
}
