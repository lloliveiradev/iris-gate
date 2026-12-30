'use server';

import type { Route } from 'next';
import { redirect, unstable_rethrow } from 'next/navigation';
import { getLocale, getTranslations } from 'next-intl/server';
import { IrisApiError, type IrisClient } from '@iris-gate/sdk-web';
import { publicClient } from '@/lib/api-client';
import { apiErrorCode, MERCHANT_NOT_ACTIVE } from '@/lib/auth/api-outcome';
import { safeNext } from '@/lib/auth/safe-next';
import {
  merchantClaim,
  newDashboardSession,
  type DashboardSession,
} from '@/lib/auth/token-session';
import { clearDashboardSession, readDashboardSession, writeDashboardSession } from '@/lib/session';

/** Never carries the password. The email fills the form again after a failure. */
export interface LoginFormState {
  error?: string;
  email?: string;
}

const DEFAULT_RETRY_SECONDS = 60;

export async function loginAction(
  _prev: LoginFormState | undefined,
  formData: FormData,
): Promise<LoginFormState> {
  const email = String(formData.get('email') ?? '').trim();
  const password = String(formData.get('password') ?? '');
  if (!email || !password) {
    const t = await getTranslations('login.errors');
    return { error: t('missing'), email };
  }

  let session: DashboardSession;
  try {
    session = await signIn(await publicClient(), email, password);
  } catch (err) {
    unstable_rethrow(err);
    return { error: await describeFailure(err), email };
  }

  await writeDashboardSession(session);
  const next = String(formData.get('next') ?? '');
  redirect(safeNext(next, `/${await getLocale()}/dashboard`) as Route);
}

/** Signs the browser out even when the API is down or refuses the token. */
export async function logoutAction(): Promise<void> {
  const session = await readDashboardSession();
  if (session) {
    try {
      await (await publicClient()).withAccessToken(session.accessToken).logout();
    } catch (err) {
      unstable_rethrow(err);
      // Best effort: without this call the refresh family lives until it expires.
    }
  }
  await clearDashboardSession();
  redirect(`/${await getLocale()}/login`);
}

async function signIn(
  client: IrisClient,
  email: string,
  password: string,
): Promise<DashboardSession> {
  const pair = await client.login({ email, password, audience: 'iris-dashboard' });
  const merchantId = await activeMerchantId(client, pair.access_token);
  return newDashboardSession(pair, merchantId, Date.now());
}

async function activeMerchantId(client: IrisClient, accessToken: string): Promise<string> {
  try {
    return (await client.withAccessToken(accessToken).me()).merchant.id;
  } catch (err) {
    // Suspended right after the login: `/v1/me` no longer names the merchant, but the token does.
    const merchantId =
      apiErrorCode(err) === MERCHANT_NOT_ACTIVE ? merchantClaim(accessToken) : undefined;
    if (!merchantId) throw err;
    return merchantId;
  }
}

async function describeFailure(err: unknown): Promise<string> {
  const t = await getTranslations('login.errors');
  if (!(err instanceof IrisApiError)) return t('unavailable');
  switch (err.status) {
    case 400:
    case 401:
      return t('invalid');
    case 429:
      return t('rate_limited', { seconds: err.retryAfterSeconds ?? DEFAULT_RETRY_SECONDS });
    default:
      return t('unavailable');
  }
}
