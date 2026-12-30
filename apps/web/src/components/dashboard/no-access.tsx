import { getTranslations } from 'next-intl/server';

/** Takes the place of a page the caller's role does not include. */
export async function NoAccess() {
  const t = await getTranslations('dashboard.no_access');

  return (
    <div className="container mx-auto max-w-2xl space-y-4 px-6 py-16 text-center">
      <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
        {t('title')}
      </h1>
      <p className="text-sm text-muted-foreground">{t('body')}</p>
    </div>
  );
}
