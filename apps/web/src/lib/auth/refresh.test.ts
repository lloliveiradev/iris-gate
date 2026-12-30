import { createHash } from 'node:crypto';
import { IrisApiError } from '@iris-gate/sdk-web';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createRefresher, type KeptPairs } from './refresh';
import type { TokenPair } from './token-session';

const FAKE_REFRESH = 'fake-refresh-one';
const FAKE_REFRESH_OTHER = 'fake-refresh-other';
const FAKE_REFRESH_THIRD = 'fake-refresh-third';
const FAKE_REFRESH_NEXT = 'fake-refresh-two';
const FAKE_ACCESS_NEXT = 'fake-access-two';
const KEEP_MS = 60_000;
const TIMEOUT_MS = 5_000;

const PAIR: TokenPair = {
  access_token: FAKE_ACCESS_NEXT,
  token_type: 'Bearer',
  expires_in: 900,
  auth_time: '2026-12-30T12:00:00Z',
  refresh_token: FAKE_REFRESH_NEXT,
};
const NOW = Date.UTC(2026, 11, 30, 12, 0, 0);
const REFRESHED = { kind: 'refreshed', pair: PAIR, issuedAt: NOW };
const REJECTED = { kind: 'rejected' };
const TRANSIENT = { kind: 'transient' };

function apiError(status: number, code?: string): IrisApiError {
  return new IrisApiError(status, {
    type: 'about:blank',
    title: `refused ${FAKE_REFRESH}`,
    status,
    code,
  });
}

function succeed() {
  return vi.fn(async (_refreshToken: string) => PAIR);
}

beforeEach(() => {
  vi.useFakeTimers({ now: NOW });
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe('REF1 single flight', () => {
  it('makes one request for 20 concurrent callers', async () => {
    const call = succeed();
    const refresh = createRefresher(call);

    const outcomes = await Promise.all(Array.from({ length: 20 }, () => refresh(FAKE_REFRESH)));

    expect(call).toHaveBeenCalledExactlyOnceWith(FAKE_REFRESH);
    expect(outcomes).toStrictEqual(Array(20).fill(REFRESHED));
  });

  it('does not share a request between different tokens', async () => {
    const call = succeed();
    const refresh = createRefresher(call);

    await Promise.all([refresh(FAKE_REFRESH), refresh(FAKE_REFRESH_OTHER)]);

    expect(call).toHaveBeenCalledTimes(2);
  });

  it('shares a failure between concurrent callers', async () => {
    const call = vi.fn().mockRejectedValue(apiError(409, 'concurrent_refresh'));
    const refresh = createRefresher(call);

    const outcomes = await Promise.all([refresh(FAKE_REFRESH), refresh(FAKE_REFRESH)]);

    expect(call).toHaveBeenCalledTimes(1);
    expect(outcomes).toStrictEqual([TRANSIENT, TRANSIENT]);
  });

  it('joins the still-running call after an earlier caller timed out', async () => {
    let answer: (pair: TokenPair) => void = () => {};
    const call = vi.fn(() => new Promise<TokenPair>((resolve) => (answer = resolve)));
    const refresh = createRefresher(call);

    const first = refresh(FAKE_REFRESH);
    await vi.advanceTimersByTimeAsync(TIMEOUT_MS);
    expect(await first).toStrictEqual(TRANSIENT);

    await vi.advanceTimersByTimeAsync(1_000);
    const second = refresh(FAKE_REFRESH);
    expect(call).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(1_000);
    answer(PAIR);
    expect(await second).toStrictEqual(REFRESHED);
    expect(call).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);
  });
});

describe('REF2 outcome table', () => {
  it('answers refreshed on success', async () => {
    expect(await createRefresher(succeed())(FAKE_REFRESH)).toStrictEqual(REFRESHED);
  });

  it.each([
    ['401 invalid_token', apiError(401, 'invalid_token'), REJECTED],
    ['401 refresh_token_reused', apiError(401, 'refresh_token_reused'), REJECTED],
    ['400 validation_error', apiError(400, 'validation_error'), REJECTED],
    ['400 without a code', new IrisApiError(400, null), REJECTED],
    ['401 not issued by the API', new IrisApiError(401, { detail: 'proxy' }), TRANSIENT],
    ['409 concurrent_refresh', apiError(409, 'concurrent_refresh'), TRANSIENT],
    ['429 rate_limited', apiError(429, 'rate_limited'), TRANSIENT],
    ['500', apiError(500, 'internal_error'), TRANSIENT],
    ['503 without a body', new IrisApiError(503, null), TRANSIENT],
    ['network error', new TypeError('fetch failed'), TRANSIENT],
    ['aborted request', new DOMException('aborted', 'TimeoutError'), TRANSIENT],
  ])('%s', async (_name, error, expected) => {
    const refresh = createRefresher(() => Promise.reject(error));

    expect(await refresh(FAKE_REFRESH)).toStrictEqual(expected);
  });

  it('answers transient when the call throws synchronously', async () => {
    const refresh = createRefresher(() => {
      throw new Error('boom');
    });

    expect(await refresh(FAKE_REFRESH)).toStrictEqual(TRANSIENT);
  });

  it.each([
    ['no body', undefined],
    ['no refresh token', { ...PAIR, refresh_token: undefined }],
    ['no access token', { ...PAIR, access_token: '' }],
    ['no lifetime', { ...PAIR, expires_in: undefined }],
  ])('answers transient on a 200 with %s', async (_name, body) => {
    const refresh = createRefresher(async () => body as TokenPair);

    expect(await refresh(FAKE_REFRESH)).toStrictEqual(TRANSIENT);
  });

  it('answers transient after 5 s without an answer', async () => {
    const settled = vi.fn();
    const refresh = createRefresher(() => new Promise<TokenPair>(() => {}));

    void refresh(FAKE_REFRESH).then(settled);
    await vi.advanceTimersByTimeAsync(TIMEOUT_MS - 1);
    expect(settled).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);

    expect(settled).toHaveBeenCalledExactlyOnceWith(TRANSIENT);
  });

  it('leaves no timer running once the call settles', async () => {
    await createRefresher(succeed())(FAKE_REFRESH);

    expect(vi.getTimerCount()).toBe(0);
  });
});

describe('REF3 kept results', () => {
  it('reuses a refreshed result for 60 s, then drops it', async () => {
    const call = succeed();
    const refresh = createRefresher(call);
    await refresh(FAKE_REFRESH);

    vi.advanceTimersByTime(KEEP_MS - 1);
    expect(await refresh(FAKE_REFRESH)).toStrictEqual(REFRESHED);
    expect(call).toHaveBeenCalledTimes(1);

    vi.advanceTimersByTime(1);
    await refresh(FAKE_REFRESH);
    expect(call).toHaveBeenCalledTimes(2);
  });

  it.each([
    ['rejected', apiError(401, 'invalid_token'), REJECTED],
    ['transient', apiError(409, 'concurrent_refresh'), TRANSIENT],
  ])('never keeps a %s result', async (_name, error, first) => {
    const call = succeed().mockRejectedValueOnce(error);
    const refresh = createRefresher(call);

    expect(await refresh(FAKE_REFRESH)).toStrictEqual(first);
    expect(await refresh(FAKE_REFRESH)).toStrictEqual(REFRESHED);
  });

  it('keeps a pair that arrives after the timeout', async () => {
    let answer: (pair: TokenPair) => void = () => {};
    const call = vi.fn(() => new Promise<TokenPair>((resolve) => (answer = resolve)));
    const refresh = createRefresher(call);

    const timedOut = refresh(FAKE_REFRESH);
    await vi.advanceTimersByTimeAsync(TIMEOUT_MS);
    expect(await timedOut).toStrictEqual(TRANSIENT);
    answer(PAIR);
    await vi.advanceTimersByTimeAsync(0);

    expect(await refresh(FAKE_REFRESH)).toStrictEqual(REFRESHED);
    expect(call).toHaveBeenCalledTimes(1);
  });

  it('drops expired results on insert', async () => {
    const kept: KeptPairs = new Map();
    const refresh = createRefresher(succeed(), { kept });
    await refresh(FAKE_REFRESH);

    vi.advanceTimersByTime(KEEP_MS);
    await refresh(FAKE_REFRESH_OTHER);

    expect([...kept.keys()]).toStrictEqual([sha256(FAKE_REFRESH_OTHER)]);
  });

  it('evicts the oldest kept entry when the map reaches its cap', async () => {
    const kept: KeptPairs = new Map();
    const call = succeed();
    const refresh = createRefresher(call, { kept, maxKeptEntries: 2 });

    await refresh(FAKE_REFRESH);
    await refresh(FAKE_REFRESH_OTHER);
    await refresh(FAKE_REFRESH_THIRD);

    expect([...kept.keys()]).toStrictEqual([
      sha256(FAKE_REFRESH_OTHER),
      sha256(FAKE_REFRESH_THIRD),
    ]);
    await refresh(FAKE_REFRESH);
    expect(call).toHaveBeenCalledTimes(4);
  });

  it('prunes expired head entries before enforcing the cap', async () => {
    const kept: KeptPairs = new Map();
    const refresh = createRefresher(succeed(), { kept, maxKeptEntries: 2 });

    await refresh(FAKE_REFRESH);
    vi.advanceTimersByTime(KEEP_MS / 2);
    await refresh(FAKE_REFRESH_OTHER);
    vi.advanceTimersByTime(KEEP_MS / 2);
    await refresh(FAKE_REFRESH_THIRD);

    expect([...kept.keys()]).toStrictEqual([
      sha256(FAKE_REFRESH_OTHER),
      sha256(FAKE_REFRESH_THIRD),
    ]);
  });

  it('evicts an expired entry on read even when the follow-up refresh fails', async () => {
    const kept: KeptPairs = new Map();
    const call = succeed()
      .mockResolvedValueOnce(PAIR)
      .mockRejectedValueOnce(apiError(401, 'invalid_token'));
    const refresh = createRefresher(call, { kept });

    expect(await refresh(FAKE_REFRESH)).toStrictEqual(REFRESHED);
    expect(kept.has(sha256(FAKE_REFRESH))).toBe(true);

    vi.advanceTimersByTime(KEEP_MS);
    expect(await refresh(FAKE_REFRESH)).toStrictEqual(REJECTED);
    expect(kept.size).toBe(0);
  });
});

describe('REF4 no token leaks', () => {
  it('keys kept results by digest, never by the token', async () => {
    const kept: KeptPairs = new Map();

    await createRefresher(succeed(), { kept })(FAKE_REFRESH);

    expect([...kept.keys()]).toStrictEqual([sha256(FAKE_REFRESH)]);
  });

  it.each([
    ['API error', apiError(401, 'invalid_token')],
    ['unexpected error', new Error(`failed for ${FAKE_REFRESH}`)],
  ])('neither logs nor returns the token on an %s', async (_name, error) => {
    const consoleSpies = (['debug', 'error', 'info', 'log', 'warn'] as const).map((method) =>
      vi.spyOn(console, method).mockImplementation(() => {}),
    );
    const stdout = vi.spyOn(process.stdout, 'write').mockReturnValue(true);
    const stderr = vi.spyOn(process.stderr, 'write').mockReturnValue(true);

    const outcome = await createRefresher(() => Promise.reject(error))(FAKE_REFRESH);

    const written = [...consoleSpies, stdout, stderr].flatMap((spy) => spy.mock.calls);
    expect(JSON.stringify(outcome)).not.toContain(FAKE_REFRESH);
    expect(JSON.stringify(written)).not.toContain(FAKE_REFRESH);
  });
});

function sha256(value: string): string {
  return createHash('sha256').update(value).digest('hex');
}
