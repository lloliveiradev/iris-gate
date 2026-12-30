import { getTranslations } from 'next-intl/server';
import { AuthShell } from '@/components/site/auth-shell';
import { Link } from '@/i18n/routing';
import { RequestForm } from './request-form';

export default async function RequestPasswordResetPage() {
  const t = await getTranslations('password_reset');

  return (
    <AuthShell title={t('title')}>
      <RequestForm />

      <Link
        href="/login"
        className="text-xs font-medium text-foreground underline-offset-4 hover:underline"
      >
        {t('request.back_to_login')}
      </Link>
    </AuthShell>
  );
}
