import 'server-only';
import { headers } from 'next/headers';
import { IrisClient } from '@iris-gate/sdk-web';
import { redirectToLogin } from './auth/login-redirect';
import { isExpired } from './auth/token-session';
import { forwardedForHeader } from './client-ip';
import { env } from './env';
import { readDashboardSession } from './session';

export async function publicClient(): Promise<IrisClient> {
  return new IrisClient({
    baseUrl: env.apiBaseUrl,
    headers: forwardedForHeader(await headers()),
  });
}

/**
 * Client of the signed-in user. Without a session it redirects to login. With an expired access
 * token it throws: the proxy could not refresh it for a transient reason, and the 401 of the API
 * would look like the end of a session that is still good.
 */
export async function authenticatedClient(): Promise<IrisClient> {
  const session = await readDashboardSession();
  if (!session) return redirectToLogin();
  if (isExpired(session, Date.now())) {
    throw new Error('the access token has expired and could not be refreshed');
  }
  return (await publicClient()).withAccessToken(session.accessToken);
}
