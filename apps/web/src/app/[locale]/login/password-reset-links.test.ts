import { createElement, type ComponentType, type ReactNode } from 'react';
import { NextIntlClientProvider } from 'next-intl';
import { renderToStaticMarkup } from 'react-dom/server';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { startRequest } from '@/test-support/next-request';
import messages from '../../../../messages/en.json';
import LoginPage from './page';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));
// It needs the App Router, which a static render does not mount.
vi.mock('@/components/i18n/locale-switcher', () => ({ LocaleSwitcher: () => null }));

async function renderLogin(reason?: string): Promise<string> {
  const Provider = NextIntlClientProvider as ComponentType<{
    locale: string;
    timeZone: string;
    messages: typeof messages;
    children?: ReactNode;
  }>;
  const page = await LoginPage({ searchParams: Promise.resolve({ reason }) });
  return renderToStaticMarkup(
    createElement(Provider, { locale: 'en', timeZone: 'UTC', messages }, page),
  );
}

beforeEach(() => startRequest());

describe('password reset on the login page', () => {
  it('links to the reset request', async () => {
    expect(await renderLogin()).toContain('href="/en/password-reset"');
  });

  it('confirms the new password and points platform staff to their login', async () => {
    const html = await renderLogin('password_changed');

    expect(html).toContain(messages.password_reset.login.changed);
    expect(html).toContain('href="/en/admin/login"');
  });

  it('shows no notice without a reset', async () => {
    const html = await renderLogin();

    expect(html).not.toContain('role="status"');
    expect(html).not.toContain('href="/en/admin/login"');
  });
});
