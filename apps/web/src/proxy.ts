import { NextResponse, type NextRequest } from 'next/server';
import createMiddleware from 'next-intl/middleware';
import { IrisClient } from '@iris-gate/sdk-web';
import { isLocale } from './i18n/config';
import { routing } from './i18n/routing';
import { loginPath, PATH_HEADER, SESSION_ENDED } from './lib/auth/login-redirect';
import { createRefresher } from './lib/auth/refresh';
import { needsRefresh, withTokenPair, type PlatformSession } from './lib/auth/token-session';
import { env } from './lib/env';
import {
  clearSessionCookieOptions,
  sealDashboardSession,
  sealPlatformSession,
  sessionCookieOptions,
  unsealDashboardSession,
  unsealPlatformSession,
} from './lib/session';

/** Sections of the app that use the dashboard session. */
const DASHBOARD = 'dashboard';
const INVITATIONS = 'invitations';
/** Section of the platform console, which uses its own session. */
const ADMIN = 'admin';
/** Login page of the dashboard, and of the console under {@link ADMIN}. */
const LOGIN = 'login';

/** Sections that send a refused session to login. */
const PRIVATE_SECTIONS: ReadonlySet<string> = new Set([DASHBOARD, ADMIN]);

/** Header Next.js sends with a Server Action. */
const SERVER_ACTION_HEADER = 'next-action';

const SEE_OTHER = 303;

/** What happens to the session cookie, on the request and on the response. */
type CookieChange =
  { kind: 'keep' } | { kind: 'replace'; sealed: string } | { kind: 'delete'; rejected: boolean };

interface SessionCookie<S extends PlatformSession> {
  name: string;
  seal: (session: S) => Promise<string>;
  unseal: (sealed: string) => Promise<S | null>;
}

const dashboardCookie = {
  name: env.sessionCookieName,
  seal: sealDashboardSession,
  unseal: unsealDashboardSession,
};

const adminCookie = {
  name: env.adminSessionCookieName,
  seal: sealPlatformSession,
  unseal: unsealPlatformSession,
};

const handleLocale = createMiddleware(routing);

// Nothing else calls this route: a render cannot store the rotated token (ADR-0007).
const refreshTokens = createRefresher((refreshToken) =>
  new IrisClient({ baseUrl: env.apiBaseUrl }).refresh({ refresh_token: refreshToken }),
);

/**
 * Runs before every page and Server Action: refreshes the session, tells the page its own path, and
 * applies the locale prefix.
 */
export default async function proxy(request: NextRequest): Promise<NextResponse> {
  const { pathname, search } = request.nextUrl;
  const [, prefix = '', root = '', child = ''] = pathname.split('/');
  // next-intl redirects `/EN/...` to `/en/...`, so the prefix may come in any case.
  const locale = prefix.toLowerCase();
  const path = `/${locale}${pathname.slice(prefix.length + 1)}${search}`;

  // Always set, so a value sent by the client never reaches the page.
  request.headers.set(PATH_HEADER, path);

  // Each path reads and writes one cookie: the console never touches the dashboard session.
  const onAdmin = root === ADMIN;
  const cookieName = onAdmin ? adminCookie.name : dashboardCookie.name;
  const page = onAdmin && child === LOGIN ? LOGIN : root;
  const section = isLocale(locale) ? page : '';
  const change = onAdmin
    ? await reviewSession(request, section, adminCookie)
    : await reviewSession(request, section, dashboardCookie);
  if (change.kind === 'replace') request.cookies.set(cookieName, change.sealed);
  if (change.kind === 'delete') request.cookies.delete(cookieName);

  const goesToLogin =
    change.kind === 'delete' &&
    change.rejected &&
    PRIVATE_SECTIONS.has(section) &&
    !request.headers.has(SERVER_ACTION_HEADER);

  const loginPage = onAdmin ? 'admin/login' : 'login';
  const response = goesToLogin
    ? // 303, so that a form is not posted again to the login page.
      NextResponse.redirect(
        new URL(loginPath(locale, path, SESSION_ENDED, loginPage), request.url),
        SEE_OTHER,
      )
    : handleLocale(request);

  if (change.kind === 'replace') {
    response.cookies.set(cookieName, change.sealed, sessionCookieOptions);
  }
  if (change.kind === 'delete') {
    response.cookies.set(cookieName, '', clearSessionCookieOptions);
  }
  if (!goesToLogin && !response.headers.has('location')) {
    ensurePathHeader(response, path);
  }
  return response;
}

/**
 * Ensures the page never sees a client-sent `x-iris-path`, even when next-intl returns a bare
 * `NextResponse.next()` (for example on a malformed URI path).
 */
function ensurePathHeader(response: NextResponse, path: string): void {
  const overrideHeader = `x-middleware-request-${PATH_HEADER}`;
  if (response.headers.get(overrideHeader) === path) return;
  response.headers.set(overrideHeader, path);
  const existing = response.headers.get('x-middleware-override-headers');
  const names = existing
    ? existing
        .split(',')
        .map((name) => name.trim())
        .filter(Boolean)
    : [];
  if (!names.includes(PATH_HEADER)) {
    names.push(PATH_HEADER);
    response.headers.set('x-middleware-override-headers', names.join(','));
  }
}

async function reviewSession<S extends PlatformSession>(
  request: NextRequest,
  section: string,
  cookie: SessionCookie<S>,
): Promise<CookieChange> {
  const sealed = request.cookies.get(cookie.name)?.value;
  if (sealed === undefined) return { kind: 'keep' };

  if (section === LOGIN) {
    // Only on GET: the login action posts to this same URL, and it writes the new session.
    const ended = request.nextUrl.searchParams.get('reason') === SESSION_ENDED;
    return ended && request.method === 'GET'
      ? { kind: 'delete', rejected: false }
      : { kind: 'keep' };
  }
  if (!PRIVATE_SECTIONS.has(section) && section !== INVITATIONS) return { kind: 'keep' };

  const session = await cookie.unseal(sealed);
  if (!session) return { kind: 'delete', rejected: false };
  if (!needsRefresh(session, Date.now())) return { kind: 'keep' };

  const outcome = await refreshTokens(session.refreshToken);
  switch (outcome.kind) {
    case 'refreshed': {
      const next = withTokenPair(session, outcome.pair, outcome.issuedAt);
      return { kind: 'replace', sealed: await cookie.seal(next) };
    }
    case 'rejected':
      return { kind: 'delete', rejected: true };
    case 'transient':
      return { kind: 'keep' };
  }
}

export const config = {
  // Skip API routes, _next assets, _vercel internals, and any path with a dot
  // (so static files at /icon.png, /favicon.ico, /opengraph-image.png pass through).
  matcher: ['/((?!api|_next|_vercel|.*\\..*).*)'],
};
