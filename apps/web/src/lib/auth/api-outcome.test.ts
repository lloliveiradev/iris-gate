import { IrisApiError } from '@iris-gate/sdk-web';
import { describe, expect, it } from 'vitest';
import { isSessionEnded, toFailure } from './api-outcome';

const FAKE_ACCESS = 'fake-access-one';

function problemError(status: number, code?: string): IrisApiError {
  return new IrisApiError(status, {
    type: 'about:blank',
    title: 'refused',
    status,
    detail: `refused ${FAKE_ACCESS}`,
    code,
  });
}

/** The shape `IrisApiError` gets in task 09.1: parsed fields next to the problem body. */
function parsedError(status: number, fields: { code?: string; retryAfterSeconds?: unknown }) {
  return Object.assign(new IrisApiError(status, null), fields);
}

describe('ERR1 isSessionEnded', () => {
  it.each(['invalid_token', 'missing_credentials', 'no_principal'])('is true for %s', (code) => {
    expect(isSessionEnded(problemError(401, code))).toBe(true);
    expect(isSessionEnded(parsedError(401, { code }))).toBe(true);
  });

  it('reads the code, not the status', () => {
    expect(isSessionEnded(problemError(403, 'invalid_token'))).toBe(true);
  });

  it.each([
    ['401 invalid_credentials', problemError(401, 'invalid_credentials')],
    ['401 without a code', problemError(401)],
    ['401 without a body', new IrisApiError(401, null)],
    ['403 merchant_not_active', problemError(403, 'merchant_not_active')],
    ['403 reauthentication_required', problemError(403, 'reauthentication_required')],
    ['a network error', new TypeError('fetch failed')],
    ['an error of another origin', Object.assign(new Error('x'), { code: 'invalid_token' })],
    ['undefined', undefined],
  ])('is false for %s', (_name, err) => {
    expect(isSessionEnded(err)).toBe(false);
  });
});

describe('ERR1 toFailure', () => {
  it('keeps the code of the problem body', () => {
    expect(toFailure(problemError(401, 'invalid_credentials'))).toStrictEqual({
      ok: false,
      code: 'invalid_credentials',
    });
  });

  it('keeps the parsed code and the retry delay', () => {
    const err = parsedError(429, { code: 'rate_limited', retryAfterSeconds: 30 });

    expect(toFailure(err)).toStrictEqual({
      ok: false,
      code: 'rate_limited',
      retryAfterSeconds: 30,
    });
  });

  it('keeps a zero retry delay', () => {
    const err = parsedError(429, { code: 'rate_limited', retryAfterSeconds: 0 });

    expect(toFailure(err)).toStrictEqual({
      ok: false,
      code: 'rate_limited',
      retryAfterSeconds: 0,
    });
  });

  it('falls back to the problem code when the parsed code is empty', () => {
    const err = Object.assign(problemError(401, 'invalid_token'), { code: '' });

    expect(isSessionEnded(err)).toBe(true);
    expect(toFailure(err)).toStrictEqual({ ok: false, code: 'invalid_token' });
  });

  it.each([undefined, Number.NaN, Infinity, -Infinity, -1, '30'])(
    'omits the retry delay %j',
    (retryAfterSeconds) => {
      expect(
        toFailure(parsedError(429, { code: 'rate_limited', retryAfterSeconds })),
      ).toStrictEqual({
        ok: false,
        code: 'rate_limited',
      });
    },
  );

  it.each([
    ['an API error without a code', problemError(500)],
    ['an API error with an empty code', problemError(500, '')],
    ['a network error', new TypeError(`fetch failed ${FAKE_ACCESS}`)],
    ['a system error', Object.assign(new Error('x'), { code: 'ECONNREFUSED' })],
    ['a thrown string', FAKE_ACCESS],
    ['undefined', undefined],
  ])('answers the generic code for %s', (_name, err) => {
    expect(toFailure(err)).toStrictEqual({ ok: false, code: 'unknown' });
  });
});
