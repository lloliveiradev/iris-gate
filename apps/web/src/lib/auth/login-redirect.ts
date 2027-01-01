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

/** `reason` of a login page opened after a password reset or change. */
export const PASSWORD_CHANGED = 'password_changed';

/** Login page that comes back to `next`, or to the dashboard when `next` is not a page to visit. */
export function loginPath(
  locale: string,
  next: string | null,
  reason?: string,
  page: LoginPage = 'login',
): Route {
  const params = new URLSearchParams();
  if (reason) params.set('reason', reason);
  const target = safeNext(next, '');
  if (target) params.set('next', target);
  const query = params.toString();
  return `/${locale}/${page}${query ? `?${query}` : ''}` as Route;
}

/** Sends the user to login and then back to the current page. */
export async function redirectToLogin(reason?: string, page?: LoginPage): Promise<never> {
  const next = (await headers()).get(PATH_HEADER);
  redirect(loginPath(await getLocale(), next, reason, page));
}

/** Login pages, under the locale: one for the dashboard and one for the platform console. */
export type LoginPage = 'login' | 'admin/login';

/** Same as {@link redirectToLogin}, for the platform console. */
export function redirectToPlatformLogin(reason?: string): Promise<never> {
  return redirectToLogin(reason, 'admin/login');
}
