'use server';

import { redirect } from 'next/navigation';
import { getLocale, getTranslations } from 'next-intl/server';
import { IrisApiError } from '@iris-gate/sdk-web';
import { PASSWORD_LENGTH } from '@/app/[locale]/password-reset/limits';
import { authenticatedClient } from '@/lib/api-client';
import { apiErrorCode, DEFAULT_RETRY_SECONDS } from '@/lib/auth/api-outcome';
import { settleAccessFailure } from '@/lib/auth/current-user';
import { loginPath, PASSWORD_CHANGED } from '@/lib/auth/login-redirect';
import { clearDashboardSession } from '@/lib/session';

/** Never carries a password. */
export interface ChangePasswordState {
  error?: string;
  /** Field the error is about. Absent when it is about the request as a whole. */
  invalidField?: 'current_password' | 'new_password';
}

const WRONG_PASSWORD = 'invalid_credentials';

/** Changes the password of the signed-in user, which also signs them out. */
export async function changePasswordAction(
  _prev: ChangePasswordState | undefined,
  formData: FormData,
): Promise<ChangePasswordState> {
  try {
    const client = await authenticatedClient();
    const t = await getTranslations('profile.password.errors');
    const currentPassword = readField(formData, 'current_password');
    const newPassword = readField(formData, 'new_password');
    if (!currentPassword) {
      return { error: t('missing_current'), invalidField: 'current_password' };
    }
    if (Array.from(currentPassword).length > PASSWORD_LENGTH.max) {
      return { error: t('refused', PASSWORD_LENGTH) };
    }
    if (!hasValidLength(newPassword)) {
      return { error: t('invalid_new', PASSWORD_LENGTH), invalidField: 'new_password' };
    }
    await client.changePassword({ current_password: currentPassword, new_password: newPassword });
  } catch (err) {
    await settleAccessFailure(err);
    return describeFailure(err);
  }

  // The API revoked every refresh family, so a cookie left here would only delay the sign-out.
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

async function describeFailure(err: unknown): Promise<ChangePasswordState> {
  const t = await getTranslations('profile.password.errors');
  if (apiErrorCode(err) === WRONG_PASSWORD) {
    return { error: t('wrong_current'), invalidField: 'current_password' };
  }
  if (!(err instanceof IrisApiError)) return { error: t('unavailable') };
  switch (err.status) {
    case 400:
      return { error: t('refused', PASSWORD_LENGTH) };
    case 429:
      return {
        error: t('rate_limited', { seconds: err.retryAfterSeconds ?? DEFAULT_RETRY_SECONDS }),
      };
    default:
      return { error: t('unavailable') };
  }
}
