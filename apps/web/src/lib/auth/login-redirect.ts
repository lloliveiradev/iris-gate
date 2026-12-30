import 'server-only';
import type { Route } from 'next';
import { headers } from 'next/headers';
import { redirect } from 'next/navigation';
import { getLocale } from 'next-intl/server';
import { safeNext } from './safe-next';

/** Request header in which the proxy tells a Server Component the path it renders. */
export const PATH_HEADER = 'x-iris-path';

/** `reason` of a login page opened because the API refused the session. */
export const SESSION_ENDED = 'session_ended';

/** `reason` of a login page opened after a password reset. */
export const PASSWORD_CHANGED = 'password_changed';

/** Login page that comes back to `next`, or to the dashboard when `next` is not a page to visit. */
export function loginPath(locale: string, next: string | null, reason?: string): Route {
  const params = new URLSearchParams();
  if (reason) params.set('reason', reason);
  const target = safeNext(next, '');
  if (target) params.set('next', target);
  const query = params.toString();
  return `/${locale}/login${query ? `?${query}` : ''}` as Route;
}

/** Sends the user to login and then back to the current page. */
export async function redirectToLogin(reason?: string): Promise<never> {
  const next = (await headers()).get(PATH_HEADER);
  redirect(loginPath(await getLocale(), next, reason));
}
