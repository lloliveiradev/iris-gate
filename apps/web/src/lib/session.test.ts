import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { dashboardSession } from '@/test-support/fakes';
import { startRequest } from '@/test-support/next-request';
import { clearDashboardSession, readDashboardSession, writeDashboardSession } from './session';

vi.mock('next/headers', () => import('@/test-support/next-request'));

const DEV_PASSWORD = 'dev-only-do-not-use-in-prod-32+chars-iris-gate-secret';
const FAKE_SESSION_PASSWORD = 'fake-session-password-for-unit-tests';

beforeEach(() => {
  startRequest();
});

afterEach(() => {
  vi.unstubAllEnvs();
});

describe('dashboard session cookie', () => {
  it('reads back what it wrote, until it is cleared', async () => {
    const session = dashboardSession();

    await writeDashboardSession(session);
    await expect(readDashboardSession()).resolves.toEqual(session);

    await clearDashboardSession();
    await expect(readDashboardSession()).resolves.toBeNull();
  });
});

describe('ENV1 session password in production', () => {
  it.each([
    ['is missing', undefined],
    ['is the development value', DEV_PASSWORD],
    ['is shorter than 32 characters', 'too-short-password'],
  ])('refuses to seal or read when it %s', async (_case, password) => {
    await writeDashboardSession(dashboardSession());
    vi.stubEnv('NODE_ENV', 'production');
    vi.stubEnv('IRIS_SESSION_PASSWORD', password);

    await expect(writeDashboardSession(dashboardSession())).rejects.toThrow(
      'IRIS_SESSION_PASSWORD',
    );
    await expect(readDashboardSession()).rejects.toThrow('IRIS_SESSION_PASSWORD');
  });

  it('accepts a private password', async () => {
    vi.stubEnv('NODE_ENV', 'production');
    vi.stubEnv('IRIS_SESSION_PASSWORD', FAKE_SESSION_PASSWORD);

    await writeDashboardSession(dashboardSession());

    await expect(readDashboardSession()).resolves.not.toBeNull();
  });

  // `next build` runs with NODE_ENV=production and no password in CI.
  it('does not check the password when the modules load', async () => {
    vi.stubEnv('NODE_ENV', 'production');
    vi.stubEnv('IRIS_SESSION_PASSWORD', undefined);
    vi.resetModules();

    await expect(import('./session')).resolves.toBeDefined();
  });
});
