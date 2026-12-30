import { getTranslations } from 'next-intl/server';
import { AuthShell } from '@/components/site/auth-shell';
import { Link } from '@/i18n/routing';
import { SignUpForm } from './signup-form';

export default async function SignUpPage() {
  const t = await getTranslations('signup');

  return (
    <AuthShell title={t('title')} description={t('description')}>
      <SignUpForm />
      <p className="text-sm text-muted-foreground">
        {t('sign_in_prompt')}{' '}
        <Link
          href="/login"
          className="font-medium text-foreground underline-offset-4 hover:underline"
        >
          {t('sign_in_link')}
        </Link>
      </p>
    </AuthShell>
  );
}
