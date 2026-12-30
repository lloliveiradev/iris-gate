'use server';

import type { Route } from 'next';
import { redirect, unstable_rethrow } from 'next/navigation';
import { getLocale, getTranslations } from 'next-intl/server';
import { IrisApiError } from '@iris-gate/sdk-web';
import { publicClient } from '@/lib/api-client';
import { safeNext } from '@/lib/auth/safe-next';
import { newPlatformSession, type PlatformSession } from '@/lib/auth/token-session';
import { clearPlatformSession, readPlatformSession, writePlatformSession } from '@/lib/session';

/** Never carries the password. The email fills the form again after a failure. */
export interface PlatformLoginFormState {
  error?: string;
  email?: string;
}

const DEFAULT_RETRY_SECONDS = 60;

export async function platformLoginAction(
  _prev: PlatformLoginFormState | undefined,
  formData: FormData,
): Promise<PlatformLoginFormState> {
  const email = String(formData.get('email') ?? '').trim();
  const password = String(formData.get('password') ?? '');
  if (!email || !password) {
    const t = await getTranslations('admin.errors');
    return { error: t('missing'), email };
  }

  let session: PlatformSession;
  try {
    const client = await publicClient();
    const pair = await client.login({ email, password, audience: 'iris-platform' });
    session = newPlatformSession(pair, Date.now());
  } catch (err) {
    unstable_rethrow(err);
    return { error: await describeFailure(err), email };
  }

  await writePlatformSession(session);
  const next = String(formData.get('next') ?? '');
  redirect(safeNext(next, `/${await getLocale()}/admin`) as Route);
}

/** Signs out of the console only, even when the API is down or refuses the token. */
export async function platformLogoutAction(): Promise<void> {
  const session = await readPlatformSession();
  if (session) {
    try {
      await (await publicClient()).withAccessToken(session.accessToken).logout();
    } catch (err) {
      unstable_rethrow(err);
      // Best effort: without this call the refresh family lives until it expires.
    }
  }
  await clearPlatformSession();
  redirect(`/${await getLocale()}/admin/login` as Route);
}

/** A merchant user gets the answer of a wrong password, so it reveals nothing about the account. */
async function describeFailure(err: unknown): Promise<string> {
  const t = await getTranslations('admin.errors');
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
