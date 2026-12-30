'use server';

import { unstable_rethrow } from 'next/navigation';
import { getTranslations } from 'next-intl/server';
import { IrisApiError } from '@iris-gate/sdk-web';
import { publicClient } from '@/lib/api-client';
import { DEFAULT_RETRY_SECONDS } from '@/lib/auth/api-outcome';

/** `sent` never says whether the email belongs to an account. The email fills the form after a failure. */
export interface RequestResetState {
  sent?: true;
  error?: string;
  email?: string;
}

export async function requestPasswordResetAction(
  _prev: RequestResetState | undefined,
  formData: FormData,
): Promise<RequestResetState> {
  const email = readField(formData, 'email').trim();
  if (!email) {
    const t = await getTranslations('password_reset.errors');
    return { error: t('invalid_email'), email };
  }

  try {
    await (await publicClient()).requestPasswordReset({ email });
  } catch (err) {
    unstable_rethrow(err);
    return { error: await describeFailure(err), email };
  }
  return { sent: true };
}

function readField(formData: FormData, name: string): string {
  const value = formData.get(name);
  return typeof value === 'string' ? value : '';
}

async function describeFailure(err: unknown): Promise<string> {
  const t = await getTranslations('password_reset.errors');
  if (!(err instanceof IrisApiError)) return t('unavailable');
  switch (err.status) {
    case 400:
      return t('invalid_email');
    case 429:
      return t('rate_limited', { seconds: err.retryAfterSeconds ?? DEFAULT_RETRY_SECONDS });
    default:
      return t('unavailable');
  }
}
