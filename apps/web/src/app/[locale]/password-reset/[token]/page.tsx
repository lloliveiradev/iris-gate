import type { Route } from 'next';
import { getTranslations } from 'next-intl/server';
import { Link } from '@/i18n/routing';
import { ConfirmForm } from './confirm-form';

export const dynamic = 'force-dynamic';

/**
 * Opening the link changes nothing: mail scanners open it too, and the token works once. The page
 * never reads the token, so it cannot tell which console the token belongs to and links to both.
 */
export default async function ConfirmPasswordResetPage() {
  const t = await getTranslations('password_reset.confirm');
  const linkClass = 'font-medium text-foreground underline-offset-4 hover:underline';

  return (
    <>
      <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
        {t('title')}
      </h1>

      <ConfirmForm />

      <ul className="space-y-2 text-xs">
        <li>
          <Link href="/login" prefetch={false} className={linkClass}>
            {t('dashboard_login')}
          </Link>
        </li>
        <li>
          {/* Task 09.10 adds this page. */}
          <Link href={'/admin/login' as Route} prefetch={false} className={linkClass}>
            {t('platform_login')}
          </Link>
        </li>
      </ul>
    </>
  );
}
