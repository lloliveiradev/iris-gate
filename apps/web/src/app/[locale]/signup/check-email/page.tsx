import { getTranslations } from 'next-intl/server';
import { AuthShell } from '@/components/site/auth-shell';
import { Link } from '@/i18n/routing';
import { ResendForm } from '../../verify-email/resend-form';

export default async function CheckEmailPage() {
  const t = await getTranslations('signup');

  return (
    <AuthShell title={t('check_email.title')} description={t('check_email.body')}>
      <ResendForm />
      <Link
        href="/login"
        className="text-sm font-medium text-foreground underline-offset-4 hover:underline"
      >
        {t('sign_in_link')}
      </Link>
    </AuthShell>
  );
}
