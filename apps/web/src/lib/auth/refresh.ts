import { createHash } from 'node:crypto';
import { IrisApiError } from '@iris-gate/sdk-web';
import { apiErrorCode } from './api-outcome';
import { isTokenPair, type TokenPair } from './token-session';

/**
 * - `refreshed`: store the new pair.
 * - `rejected`: the API refused the refresh token, the session is over.
 * - `transient`: nothing is known about the token, keep the session. Never retry in a loop: past
 *   the API's grace window the same retry becomes token reuse and revokes the family.
 */
export type RefreshOutcome =
  | { kind: 'refreshed'; pair: TokenPair; issuedAt: number }
  | { kind: 'rejected' }
  | { kind: 'transient' };

/** Refreshed pairs by SHA-256 digest of the refresh token they replaced. */
export type KeptPairs = Map<string, { pair: TokenPair; issuedAt: number; expiresAt: number }>;

/** Options for {@link createRefresher}. */
export interface RefresherOptions {
  kept?: KeptPairs;
  maxKeptEntries?: number;
}

const KEEP_REFRESHED_MS = 60_000;
const REFRESH_TIMEOUT_MS = 5_000;
const MAX_KEPT_ENTRIES = 10_000;

const BAD_REQUEST = 400;
const UNAUTHORIZED = 401;
const REFUSED_TOKEN_CODES: ReadonlySet<string> = new Set(['invalid_token', 'refresh_token_reused']);

/**
 * Wraps the refresh call so that one refresh token is spent once per process: concurrent callers
 * share the request, and a refreshed pair is kept for 60 s for a browser that aborted the response
 * carrying it and comes back with the old token. The returned function never rejects, and no
 * outcome, key or log holds the refresh token it was given.
 */
export function createRefresher(
  call: (refreshToken: string) => Promise<TokenPair>,
  { kept = new Map(), maxKeptEntries = MAX_KEPT_ENTRIES }: RefresherOptions = {},
): (refreshToken: string) => Promise<RefreshOutcome> {
  const inFlight = new Map<string, Promise<RefreshOutcome>>();

  async function run(key: string, refreshToken: string): Promise<RefreshOutcome> {
    try {
      const issuedAt = Date.now();
      const pair = await call(refreshToken);
      if (!isTokenPair(pair)) return { kind: 'transient' };
      // This also runs when the answer arrives after the timeout: the API has already rotated the
      // token, so the pair must stay reachable for the next request.
      keep(kept, key, pair, issuedAt, maxKeptEntries);
      return { kind: 'refreshed', pair, issuedAt };
    } catch (err) {
      return { kind: isRefusal(err) ? 'rejected' : 'transient' };
    }
  }

  return async (refreshToken) => {
    const key = createHash('sha256').update(refreshToken).digest('hex');

    const keptPair = kept.get(key);
    if (keptPair) {
      if (keptPair.expiresAt > Date.now()) {
        return { kind: 'refreshed', pair: keptPair.pair, issuedAt: keptPair.issuedAt };
      }
      kept.delete(key);
    }

    let running = inFlight.get(key);
    if (!running) {
      running = run(key, refreshToken).finally(() => inFlight.delete(key));
      inFlight.set(key, running);
    }

    return withTimeout(running);
  };
}

/** Stores a pair after pruning expired head entries and enforcing the entry cap (FIFO). */
function keep(
  kept: KeptPairs,
  key: string,
  pair: TokenPair,
  issuedAt: number,
  maxEntries: number,
): void {
  const now = Date.now();
  for (const [otherKey, { expiresAt }] of kept) {
    if (expiresAt > now) break;
    kept.delete(otherKey);
  }
  kept.delete(key);
  if (!(maxEntries > 0)) return;
  while (kept.size >= maxEntries) {
    const oldest = kept.keys().next();
    if (oldest.done) break;
    kept.delete(oldest.value);
  }
  kept.set(key, { pair, issuedAt, expiresAt: now + KEEP_REFRESHED_MS });
}

/** A 401 without an API code comes from something in front of the API and says nothing about the token. */
function isRefusal(err: unknown): boolean {
  if (!(err instanceof IrisApiError)) return false;
  if (err.status === BAD_REQUEST) return true;
  const code = apiErrorCode(err);
  return err.status === UNAUTHORIZED && code !== undefined && REFUSED_TOKEN_CODES.has(code);
}

function withTimeout(outcome: Promise<RefreshOutcome>): Promise<RefreshOutcome> {
  let timer: NodeJS.Timeout;
  const timeout = new Promise<RefreshOutcome>((resolve) => {
    timer = setTimeout(() => resolve({ kind: 'transient' }), REFRESH_TIMEOUT_MS);
  });
  return Promise.race([outcome, timeout]).finally(() => clearTimeout(timer));
}
