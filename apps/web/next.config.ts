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

const config: NextConfig = {
  reactStrictMode: true,
  poweredByHeader: false,
  typedRoutes: true,
  // `next dev` logs Server Function arguments by default, and ours carry passwords and API keys.
  logging: { serverFunctions: false },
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
