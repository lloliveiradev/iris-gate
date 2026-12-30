import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const FORWARDED_CHAIN = '203.0.113.7, 198.51.100.2';

// `env` is read once, at import, so each case loads the module again.
async function forwardedForWith(flag: string | undefined, incoming: HeadersInit) {
  vi.stubEnv('IRIS_TRUST_FORWARDED_FOR', flag);
  const { forwardedForHeader } = await import('./client-ip');
  return forwardedForHeader(new Headers(incoming));
}

describe('IP1: forwardedForHeader', () => {
  beforeEach(() => {
    vi.resetModules();
  });

  afterEach(() => {
    vi.unstubAllEnvs();
  });

  it('forwards the header unchanged when the flag is true', async () => {
    await expect(forwardedForWith('true', { 'x-forwarded-for': FORWARDED_CHAIN })).resolves.toEqual(
      { 'X-Forwarded-For': FORWARDED_CHAIN },
    );
  });

  it.each([undefined, '', 'false', '1', 'TRUE'])(
    'forwards nothing when the flag is %j',
    async (flag) => {
      await expect(forwardedForWith(flag, { 'x-forwarded-for': FORWARDED_CHAIN })).resolves.toEqual(
        {},
      );
    },
  );

  it.each([
    ['missing', {}],
    ['empty', { 'x-forwarded-for': '' }],
  ])('forwards nothing when the header is %s', async (_case, incoming) => {
    await expect(forwardedForWith('true', incoming)).resolves.toEqual({});
  });
});
