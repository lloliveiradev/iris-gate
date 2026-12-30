import { createTranslator } from 'next-intl';
import { ResponseCookies } from 'next/dist/server/web/spec-extension/cookies';
import messages from '../../messages/en.json';

/**
 * Stands in for `next/headers` and `next-intl/server`, which only work inside a Next.js request:
 *
 *   vi.mock('next/headers', () => import('@/test-support/next-request'));
 *   vi.mock('next-intl/server', () => import('@/test-support/next-request'));
 */
let jar = new ResponseCookies(new Headers());
let incoming = new Headers();

export function startRequest(headers: HeadersInit = {}): void {
  jar = new ResponseCookies(new Headers());
  incoming = new Headers(headers);
}

export async function cookies() {
  return jar;
}

export async function headers() {
  return incoming;
}

export async function getLocale() {
  return 'en';
}

export async function getTranslations(namespace: string) {
  return createTranslator({ locale: 'en', messages, namespace: namespace as never });
}

/** Path a thrown `redirect()` goes to, or `undefined` when `err` is not a redirect. */
export function redirectTarget(err: unknown): string | undefined {
  const digest = (err as { digest?: unknown } | null)?.digest;
  if (typeof digest !== 'string' || !digest.startsWith('NEXT_REDIRECT;')) return undefined;
  return digest.split(';')[2];
}

/** Runs `action` and returns the path it redirects to. */
export async function redirectOf(action: () => Promise<unknown>): Promise<string | undefined> {
  return action().then(() => undefined, redirectTarget);
}
