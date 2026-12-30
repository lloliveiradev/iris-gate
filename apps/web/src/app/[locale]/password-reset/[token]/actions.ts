'use server';

import { redirect, unstable_rethrow } from 'next/navigation';
import { getLocale, getTranslations } from 'next-intl/server';
import { IrisApiError } from '@iris-gate/sdk-web';
import { publicClient } from '@/lib/api-client';
import { DEFAULT_RETRY_SECONDS } from '@/lib/auth/api-outcome';
import { loginPath, PASSWORD_CHANGED } from '@/lib/auth/login-redirect';
import { clearDashboardSession } from '@/lib/session';
import { PASSWORD_LENGTH } from '../limits';

/** Never carries the password or the token. */
export interface ConfirmResetState {
  error?: string;
  /** The link expired or was already used, so sending the form again cannot work. */
  linkUnavailable?: true;
}

const GONE = 410;

/** Sets the new password and sends the user to login. It does not sign them in. */
export async function confirmPasswordResetAction(
  _prev: ConfirmResetState | undefined,
  formData: FormData,
): Promise<ConfirmResetState> {
  const token = readField(formData, 'token');
  const newPassword = readField(formData, 'new_password');
  if (!hasValidLength(newPassword)) {
    const t = await getTranslations('password_reset.errors');
    return { error: t('refused', PASSWORD_LENGTH) };
  }

  try {
    await (await publicClient()).confirmPasswordReset({ token, new_password: newPassword });
  } catch (err) {
    unstable_rethrow(err);
    if (err instanceof IrisApiError && err.status === GONE) return { linkUnavailable: true };
    return { error: await describeFailure(err) };
  }

  // The API revoked every session of the user, so a cookie left here would only fail later.
  await clearDashboardSession();
  redirect(loginPath(await getLocale(), null, PASSWORD_CHANGED));
}

function readField(formData: FormData, name: string): string {
  const value = formData.get(name);
  return typeof value === 'string' ? value : '';
}

/** Counts code points, as the API does. */
function hasValidLength(password: string): boolean {
  const length = Array.from(password).length;
  return length >= PASSWORD_LENGTH.min && length <= PASSWORD_LENGTH.max;
}

async function describeFailure(err: unknown): Promise<string> {
  const t = await getTranslations('password_reset.errors');
  if (!(err instanceof IrisApiError)) return t('unavailable');
  switch (err.status) {
    case 400:
      return t('refused', PASSWORD_LENGTH);
    case 429:
      return t('rate_limited', { seconds: err.retryAfterSeconds ?? DEFAULT_RETRY_SECONDS });
    default:
      return t('unavailable');
  }
}
