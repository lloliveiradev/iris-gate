import 'server-only';

/** Minimum password length required by iron-session. */
const MIN_SESSION_PASSWORD_LENGTH = 32;

/** Public value, for localhost only. */
const DEV_SESSION_PASSWORD = 'dev-only-do-not-use-in-prod-32+chars-iris-gate-secret';

function required(key: string, fallback?: string): string {
  const v = process.env[key] ?? fallback;
  if (!v) throw new Error(`missing required env var: ${key}`);
  return v;
}

export const env = {
  apiBaseUrl: required('IRIS_API_BASE_URL', 'http://localhost:8080'),
  sessionCookieName: process.env.IRIS_SESSION_COOKIE ?? 'iris_session',
  adminSessionCookieName: process.env.IRIS_ADMIN_SESSION_COOKIE ?? 'iris_admin_session',
  trustForwardedFor: process.env.IRIS_TRUST_FORWARDED_FOR === 'true',
};

/**
 * Password that seals the session cookie, which holds refresh tokens. Production refuses the
 * development value. It is a function, not a field of `env`, because `next build` loads this module
 * with NODE_ENV=production and has no password to give.
 */
export function sessionPassword(): string {
  const password = required('IRIS_SESSION_PASSWORD', DEV_SESSION_PASSWORD);
  if (password.length < MIN_SESSION_PASSWORD_LENGTH) {
    throw new Error(
      `IRIS_SESSION_PASSWORD must be at least ${MIN_SESSION_PASSWORD_LENGTH} characters long`,
    );
  }
  if (process.env.NODE_ENV === 'production' && password === DEV_SESSION_PASSWORD) {
    throw new Error('IRIS_SESSION_PASSWORD must be set to a private value in production');
  }
  return password;
}
