'use client';

import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';

/** Shown when a console page cannot load. The session is kept, so a retry is enough. */
export default function ConsoleError({ retry }: { retry: () => void }) {
  const t = useTranslations('session.unavailable');

  return (
    <div role="alert" className="container mx-auto max-w-2xl space-y-4 px-6 py-16 text-center">
      <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
        {t('title')}
      </h1>
      <p className="text-sm text-muted-foreground">{t('body')}</p>
      <Button onClick={retry}>{t('retry')}</Button>
    </div>
  );
}
