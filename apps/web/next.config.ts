import type { NextConfig } from 'next';
import path from 'node:path';
import createNextIntlPlugin from 'next-intl/plugin';

const withNextIntl = createNextIntlPlugin('./src/i18n/request.ts');

/** Pages opened from an email link, with a single-use token in the path. */
const TOKEN_PAGES = [
  '/:locale/verify-email/:token',
  '/:locale/password-reset/:token',
  '/:locale/invitations/:token',
];
const TOKEN_PAGE_URL = /^\/(?:(?:pt|en|es)\/)?(?:verify-email|password-reset|invitations)\/[^/?#]/;

const config: NextConfig = {
  reactStrictMode: true,
  poweredByHeader: false,
  typedRoutes: true,
  // `next dev` logs Server Function arguments by default, and ours carry passwords and API keys.
  // It also logs the URL of every request, and the URL of a token page holds the token.
  logging: { serverFunctions: false, incomingRequests: { ignore: [TOKEN_PAGE_URL] } },
  async headers() {
    return TOKEN_PAGES.map((source) => ({
      source,
      headers: [{ key: 'Referrer-Policy', value: 'no-referrer' }],
    }));
  },
  turbopack: {
    root: path.resolve(__dirname, '../..'),
  },
};

export default withNextIntl(config);
