'use server';

import { unstable_rethrow } from 'next/navigation';
import { publicClient } from '@/lib/api-client';
import { toFailure } from '@/lib/auth/api-outcome';

type VerifyFailure = 'expired' | 'invalid' | 'unavailable';

/** Never carries the token. */
export interface VerifyFormState {
  outcome?: 'verified' | VerifyFailure;
}

export async function verifyEmailAction(
  _prev: VerifyFormState,
  formData: FormData,
): Promise<VerifyFormState> {
  const token = String(formData.get('token') ?? '');
  try {
    await (await publicClient()).verifyEmail({ token });
    return { outcome: 'verified' };
  } catch (err) {
    unstable_rethrow(err);
    return { outcome: failureOutcome(err) };
  }
}

function failureOutcome(err: unknown): VerifyFailure {
  switch (toFailure(err).code) {
    case 'token_invalid':
      return 'expired';
    case 'validation_error':
      return 'invalid';
    default:
      return 'unavailable';
  }
}
