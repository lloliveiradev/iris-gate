import type { ActionFailure } from './api-outcome';

const FALLBACK_KEY = 'unknown';

/** Translator of the `api_errors` namespace, from `useTranslations` or `getTranslations`. */
interface ApiErrorTranslator {
  (key: string, values: { seconds: number }): string;
  has(key: string): boolean;
}

/** Text for a failed action. A code without a translation gets a generic message, never the code. */
export function apiErrorMessage(t: ApiErrorTranslator, failure: ActionFailure): string {
  const key = t.has(failure.code) ? failure.code : FALLBACK_KEY;
  return t(key, { seconds: failure.retryAfterSeconds ?? 0 });
}
