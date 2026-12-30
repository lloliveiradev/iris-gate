import { IrisApiError } from '@iris-gate/sdk-web';

export interface ActionFailure {
  ok: false;
  code: string;
  retryAfterSeconds?: number;
}

/** What a Server Action returns to the client. It carries an error code, never an error message. */
export type ActionResult<T = undefined> = { ok: true; data: T } | ActionFailure;

/** The merchant is suspended or, on a route closed to pending merchants, pending. */
export const MERCHANT_NOT_ACTIVE = 'merchant_not_active';

/** Wait shown for a 429 without a usable `Retry-After`. */
export const DEFAULT_RETRY_SECONDS = 60;

/** Code of every failure the API did not name: a network error, a bug, an answer without a code. */
const UNKNOWN_FAILURE_CODE = 'unknown';

const SESSION_ENDED_CODES: ReadonlySet<string> = new Set([
  'invalid_token',
  'missing_credentials',
  'no_principal',
]);

/**
 * Tells whether the API refused the session itself. It reads the code because the status is
 * ambiguous: a 401 `invalid_credentials` means "wrong password", not "session ended".
 */
export function isSessionEnded(err: unknown): boolean {
  const code = apiErrorCode(err);
  return code !== undefined && SESSION_ENDED_CODES.has(code);
}

/** Maps any thrown value to a failure that is safe to send to the browser. */
export function toFailure(err: unknown): ActionFailure {
  const failure: ActionFailure = { ok: false, code: apiErrorCode(err) ?? UNKNOWN_FAILURE_CODE };
  const retryAfterSeconds = apiErrorRetryAfter(err);
  return retryAfterSeconds === undefined ? failure : { ...failure, retryAfterSeconds };
}

/** Returns the stable code of an API error, or `undefined` when there is none. */
export function apiErrorCode(err: unknown): string | undefined {
  if (!(err instanceof IrisApiError)) return undefined;
  // The SDK exposes `code` from task 09.1 on; until then it is only in the problem body.
  const parsed = (err as { code?: unknown }).code;
  if (typeof parsed === 'string' && parsed !== '') return parsed;
  const problemCode = (err.problem as { code?: unknown } | null)?.code;
  return typeof problemCode === 'string' && problemCode !== '' ? problemCode : undefined;
}

function apiErrorRetryAfter(err: unknown): number | undefined {
  if (!(err instanceof IrisApiError)) return undefined;
  const seconds = (err as { retryAfterSeconds?: unknown }).retryAfterSeconds;
  return typeof seconds === 'number' && Number.isFinite(seconds) && seconds >= 0
    ? seconds
    : undefined;
}
