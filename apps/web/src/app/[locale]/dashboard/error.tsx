'use client';

import { useEffect } from 'react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { MERCHANT_SUSPENDED_DIGEST } from '@/lib/auth/merchant-suspended';

interface DashboardErrorProps {
  error: Error & { digest?: string };
  retry: () => void;
}

/** Shown when a page cannot load. The session is kept, so a retry is enough. */
export default function DashboardError({ error, retry }: DashboardErrorProps) {
  const t = useTranslations('session.unavailable');
  const suspended = error.digest === MERCHANT_SUSPENDED_DIGEST;

  useEffect(() => {
    // After a client navigation the old layout is still on screen. Loading it again brings the
    // suspended screen, or the page when the merchant was reactivated.
    if (suspended) retry();
  }, [suspended, retry]);

  return (
    <div role="alert" className="container max-w-2xl space-y-4 px-6 py-16 text-center">
      <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
        {t('title')}
      </h1>
      <p className="text-sm text-muted-foreground">{t('body')}</p>
      <Button onClick={retry}>{t('retry')}</Button>
    </div>
  );
}
