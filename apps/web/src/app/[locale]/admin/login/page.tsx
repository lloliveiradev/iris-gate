import type { Route } from 'next';
import { redirect } from 'next/navigation';
import { getLocale, getTranslations } from 'next-intl/server';
import { LocaleSwitcher } from '@/components/i18n/locale-switcher';
import { ThemeToggle } from '@/components/theme/theme-toggle';
import { Link } from '@/i18n/routing';
import { SESSION_ENDED } from '@/lib/auth/login-redirect';
import { isPlatformSignedIn } from '@/lib/auth/platform-user';
import { safeNext } from '@/lib/auth/safe-next';
import { PlatformLoginForm } from './login-form';

export const dynamic = 'force-dynamic';

interface PlatformLoginPageProps {
  searchParams: Promise<{ next?: string | string[]; reason?: string | string[] }>;
}

export default async function PlatformLoginPage({ searchParams }: PlatformLoginPageProps) {
  const { next, reason } = await searchParams;
  const target = safeNext(typeof next === 'string' ? next : null, '');
  if (await isPlatformSignedIn()) {
    redirect((target || `/${await getLocale()}/admin`) as Route);
  }

  const t = await getTranslations('admin');
  const tSession = await getTranslations('session');

  return (
    <div className="flex min-h-screen flex-col">
      <div className="flex justify-end gap-1 px-6 py-6">
        <LocaleSwitcher />
        <ThemeToggle />
      </div>
      <main className="flex flex-1 items-center justify-center px-6 pb-12">
        <div className="w-full max-w-md space-y-8">
          <div className="space-y-2">
            <p className="text-sm font-medium uppercase tracking-wider text-secondary">
              {t('title')}
            </p>
            <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
              {t('login.title')}
            </h1>
            <p className="text-sm text-muted-foreground">{t('login.description')}</p>
          </div>

          {reason === SESSION_ENDED && (
            <p role="status" className="rounded-md border bg-muted/40 p-3 text-sm">
              {tSession('ended')}
            </p>
          )}

          <PlatformLoginForm next={target || undefined} />

          <Link
            href="/login"
            prefetch={false}
            className="text-xs font-medium text-foreground underline-offset-4 hover:underline"
          >
            {t('login.dashboard_link')}
          </Link>
        </div>
      </main>
    </div>
  );
}
