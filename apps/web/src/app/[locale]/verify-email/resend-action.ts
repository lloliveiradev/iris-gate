'use server';

import { unstable_rethrow } from 'next/navigation';
import { getTranslations } from 'next-intl/server';
import { publicClient } from '@/lib/api-client';
import { DEFAULT_RETRY_SECONDS, toFailure } from '@/lib/auth/api-outcome';

/** `sent` means "accepted": the API answers the same for an unknown or already verified email. */
export interface ResendFormState {
  sent?: boolean;
  error?: string;
  email?: string;
}

export async function resendVerificationAction(
  _prev: ResendFormState,
  formData: FormData,
): Promise<ResendFormState> {
  const email = String(formData.get('email') ?? '').trim();
  if (!email) {
    const t = await getTranslations('verify_email.resend.errors');
    return { error: t('email'), email };
  }

  try {
    await (await publicClient()).resendVerification({ email });
    return { sent: true };
  } catch (err) {
    unstable_rethrow(err);
    return { error: await describeFailure(err), email };
  }
}

/** None of these depends on the account, so they reveal nothing about it. */
async function describeFailure(err: unknown): Promise<string> {
  const t = await getTranslations('verify_email.resend.errors');
  const { code, retryAfterSeconds = DEFAULT_RETRY_SECONDS } = toFailure(err);
  switch (code) {
    case 'validation_error':
      return t('email');
    case 'rate_limited':
      return t('rate_limited', { seconds: retryAfterSeconds });
    default:
      return t('unavailable');
  }
}
