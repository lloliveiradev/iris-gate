import { useTranslations } from 'next-intl';

/** Takes the place of a console page when the API answers 403. The layout keeps Sign out. */
export function NoAccess() {
  const t = useTranslations('admin.no_access');

  return (
    <div className="container mx-auto max-w-2xl space-y-4 px-6 py-16 text-center">
      <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
        {t('title')}
      </h1>
      <p className="text-sm text-muted-foreground">{t('body')}</p>
    </div>
  );
}
