import { describe, expect, it } from 'vitest';
import { safeNext } from './safe-next';

const FALLBACK = '/en/dashboard';

describe('NXT1 accepted next values', () => {
  it.each([
    '/en/',
    '/en/dashboard/team',
    '/pt/dashboard/payment-intents',
    '/es/admin/merchants',
    '/en/dashboard/team?cursor=abc&limit=20',
    '/en/dashboard/team?cursor=a%2Fb%3D%3D',
    '/en/dashboard/team?ref=https://example.com/',
    '/en/dashboard/team#members',
    '/en/invitations/fake-invitation',
    '/en/dashboard/caf%C3%A9',
    '/en/login-history',
    '/en/dashboard/login',
  ])('%j', (next) => {
    expect(safeNext(next, FALLBACK)).toBe(next);
  });

  it('percent-encodes characters a Location header cannot carry', () => {
    expect(safeNext('/en/dashboard/日本', FALLBACK)).toBe('/en/dashboard/%E6%97%A5%E6%9C%AC');
  });
});

describe('NXT1 rejected next values', () => {
  it.each([
    ['null', null],
    ['undefined', undefined],
    ['empty', ''],
    ['root', '/'],
    ['no leading slash', 'en/dashboard'],
    ['leading space', ' /en/dashboard'],
    ['trailing space', '/en/dashboard '],
    ['leading and trailing spaces', ' /en/dashboard '],
    ['trailing space after query', '/en/dashboard?a=1 '],
    ['space in path', '/en/dashboard /team'],
    ['locale without a trailing slash', '/en'],
    ['unknown locale', '/fr/dashboard'],
    ['uppercase locale', '/EN/dashboard'],
    ['locale used as a prefix', '/english/dashboard'],
    ['no locale', '/dashboard'],

    ['absolute https URL', 'https://evil.example/en/dashboard'],
    ['absolute URL without slashes', 'https:evil.example'],
    ['javascript URL', 'javascript:alert(1)'],
    ['data URL', 'data:text/html,x'],
    ['protocol-relative', '//evil.example/en/dashboard'],
    ['protocol-relative with a locale host', '//en/dashboard'],
    ['three slashes', '///evil.example'],
    ['slash and backslash', '/\\evil.example'],
    ['two backslashes', '\\\\evil.example'],
    ['backslash after the locale', '/en\\evil.example'],
    ['backslash in the path', '/en/\\evil.example'],
    ['double slash in the path', '/en//evil.example'],

    ['encoded slash', '/%2fevil.example'],
    ['uppercase encoded slash', '/%2Fevil.example'],
    ['encoded backslash', '/%5cevil.example'],
    ['encoded slash after the locale', '/en/%2fevil.example'],
    ['encoded backslash after the locale', '/en/%5Cevil.example'],
    ['double-encoded slash', '/en/%252fevil.example'],
    ['triple-encoded slash', '/en/%25252fevil.example'],
    ['encoding nested too deep', `/en/%${'25'.repeat(20)}2fevil.example`],
    ['malformed encoding', '/en/%zz'],
    ['invalid UTF-8', '/en/%ff'],

    ['CRLF', '/en/dashboard\r\nSet-Cookie: a=b'],
    ['tab between slashes', '/\t/evil.example'],
    ['newline between slashes', '/\n/evil.example'],
    ['null byte', '/en/\u0000dashboard'],
    ['DEL', '/en/\u007fdashboard'],
    ['C1 control', '/en/\u0085dashboard'],
    ['right-to-left override', '/en/\u202edashboard'],
    ['bidi isolate', '/en/\u2066dashboard'],
    ['zero-width space', '/en/\u200bdashboard'],
    ['line separator', '/en/\u2028dashboard'],
    ['encoded CRLF', '/en/dashboard%0d%0aSet-Cookie:a=b'],
    ['encoded CRLF in the query', '/en/dashboard?a=%0D%0Ab'],
    ['double-encoded newline', '/en/dashboard%250a'],
    ['encoded null byte', '/en/dashboard%00'],
    ['encoded right-to-left override', '/en/%E2%80%AEdashboard'],

    ['traversal out of the locale', '/en/../api/keys'],
    ['traversal to another host', '/en/..//evil.example'],
    ['trailing traversal', '/en/..'],
    ['trailing traversal with space', '/en/.. '],
    ['traversal with space before query', '/en/.. ?a=1'],
    ['traversal back to a locale', '/en/../pt/dashboard'],
    ['encoded traversal', '/en/%2e%2e/api/keys'],
    ['half-encoded traversal', '/en/.%2E/api/keys'],
    ['double-encoded traversal', '/en/%252e%252e/api/keys'],
    ['dot segment before login', '/en/./login'],

    ['dashboard login', '/en/login'],
    ['login in another locale', '/pt/login'],
    ['login with a trailing slash', '/es/login/'],
    ['login with a query', '/en/login?next=/en/dashboard'],
    ['login with a trailing slash and a query', '/en/login/?reason=session_ended'],
    ['login with a fragment', '/en/login#form'],
    ['encoded login', '/en/%6cogin'],
    ['double-encoded login', '/en/%256cogin'],
    ['admin login', '/en/admin/login'],
    ['admin login with a trailing slash and a query', '/pt/admin/login/?a=b'],
    ['login with trailing space', '/en/login '],
    ['login with trailing slash and space', '/en/login/ '],
    ['login with space before query', '/en/login ?a=1'],
    ['admin login with trailing space', '/en/admin/login '],
    ['admin login with trailing slash and space', '/en/admin/login/ '],
  ])('%s', (_name, next) => {
    expect(safeNext(next, FALLBACK)).toBe(FALLBACK);
  });
});
