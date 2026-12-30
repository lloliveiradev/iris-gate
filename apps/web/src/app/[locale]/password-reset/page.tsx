import { getTranslations } from 'next-intl/server';
import { Link } from '@/i18n/routing';
import { RequestForm } from './request-form';

export default async function RequestPasswordResetPage() {
  const t = await getTranslations('password_reset');

  return (
    <>
      <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
        {t('title')}
      </h1>

      <RequestForm />

      <Link
        href="/login"
        className="text-xs font-medium text-foreground underline-offset-4 hover:underline"
      >
        {t('request.back_to_login')}
      </Link>
    </>
  );
}
