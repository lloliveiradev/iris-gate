import type { Metadata } from 'next';
import { getTranslations } from 'next-intl/server';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { requireDashboardUser } from '@/lib/auth/current-user';
import { PasswordForm } from './password-form';

export async function generateMetadata(): Promise<Metadata> {
  const t = await getTranslations('profile');
  return { title: t('title') };
}

/** Open to every role and to a pending merchant: it is about the user, not the merchant. */
export default async function ProfilePage() {
  const { principal } = await requireDashboardUser();
  const t = await getTranslations('profile');

  return (
    <div className="container max-w-2xl space-y-6 px-6 py-8">
      <header className="space-y-1">
        <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
          {t('title')}
        </h1>
        <p className="text-sm text-muted-foreground">{t('description')}</p>
      </header>
      <Card>
        <CardContent className="pt-6">
          <dl className="space-y-1">
            <dt className="text-sm text-muted-foreground">{t('name_label')}</dt>
            <dd className="break-words font-medium">{principal.name ?? t('name_missing')}</dd>
          </dl>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t('password.title')}</CardTitle>
          <CardDescription>{t('password.description')}</CardDescription>
        </CardHeader>
        <CardContent>
          <PasswordForm />
        </CardContent>
      </Card>
    </div>
  );
}
