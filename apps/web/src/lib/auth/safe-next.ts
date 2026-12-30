import { isLocale } from '../../i18n/config';

/** Only used to resolve relative values. `.invalid` can never be a real host (RFC 2606). */
const BASE_ORIGIN = 'http://next.invalid';

/** A value still encoded after this many rounds is hiding something. */
const MAX_DECODE_ROUNDS = 3;

/** Control, format (bidi, zero-width), surrogate, and line or paragraph separator characters. */
const INVISIBLE_CHARACTERS = /[\p{Cc}\p{Cf}\p{Cs}\p{Zl}\p{Zp}]/u;

/** Leading or trailing whitespace that WHATWG URL parsing strips before resolving the path. */
const EDGE_WHITESPACE = /^\s|\s$/;

/** Raw ASCII whitespace inside the path part. */
const ASCII_WHITESPACE = /[\t\n\v\f\r ]/;

/** Backslash, empty segment, dot segment, or the encoded form of a slash, backslash or dot. */
const PATH_BYPASS = /\\|\/\/|\/\.{1,2}(?:\/|$)|%2f|%5c|%2e/i;

const LOGIN_PATHS: ReadonlySet<string> = new Set(['login', 'admin/login']);

/**
 * Returns `raw` when it is a page of this app to go to after login, and `fallback` otherwise.
 * Accepted: a path under `/<locale>/` that is not a login page. The result is percent-encoded, so
 * it can be written to a `Location` header.
 */
export function safeNext(raw: string | null | undefined, fallback: string): string {
  if (!raw?.startsWith('/') || EDGE_WHITESPACE.test(raw)) return fallback;

  const rawForms = decodedForms(raw);
  if (!rawForms || rawForms.some((form) => INVISIBLE_CHARACTERS.test(form))) return fallback;

  const [path = ''] = raw.split(/[?#]/, 1);
  if (ASCII_WHITESPACE.test(path)) return fallback;

  const pathForms = decodedForms(path);
  if (!pathForms || pathForms.some((form) => PATH_BYPASS.test(form))) return fallback;
  if (!isAppPage(path) || pathForms.some(isLoginPage)) return fallback;

  const url = URL.parse(raw, BASE_ORIGIN);
  if (url?.origin !== BASE_ORIGIN) return fallback;

  const resolvedForms = decodedForms(url.pathname);
  if (!resolvedForms || !isAppPage(url.pathname) || resolvedForms.some(isLoginPage)) {
    return fallback;
  }

  return `${url.pathname}${url.search}${url.hash}`;
}

/** Returns the value and each percent-decoded form of it, or `null` when it cannot be decoded. */
function decodedForms(value: string): string[] | null {
  const forms = [value];
  let current = value;
  for (let round = 0; round < MAX_DECODE_ROUNDS; round += 1) {
    const decoded = decodeOnce(current);
    if (decoded === null) return null;
    if (decoded === current) return forms;
    forms.push(decoded);
    current = decoded;
  }
  return decodeOnce(current) === current ? forms : null;
}

function decodeOnce(value: string): string | null {
  try {
    return decodeURIComponent(value);
  } catch {
    return null;
  }
}

function isAppPage(path: string): boolean {
  const [, locale, ...rest] = path.split('/');
  return isLocale(locale) && rest.length > 0;
}

function isLoginPage(path: string): boolean {
  const [, , ...rest] = path.replace(/\/$/, '').split('/');
  return LOGIN_PATHS.has(rest.join('/'));
}
