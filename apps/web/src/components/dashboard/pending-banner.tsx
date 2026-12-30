import { Clock } from 'lucide-react';
import { getTranslations } from 'next-intl/server';

/** Shown above every dashboard page while the merchant waits for approval. */
export async function PendingBanner() {
  const t = await getTranslations('dashboard.pending');

  return (
    <p
      role="status"
      className="flex items-center gap-2 border-b border-amber-500/35 bg-amber-500/10 px-6 py-3 text-sm text-amber-800 dark:bg-amber-500/15 dark:text-amber-300"
    >
      <Clock className="size-4 shrink-0" aria-hidden />
      {t('banner')}
    </p>
  );
}

/** Takes the place of a payment page, because the payment routes refuse a pending merchant. */
export async function PendingPayments() {
  const t = await getTranslations('dashboard.pending');

  return (
    <div className="container mx-auto max-w-2xl space-y-4 px-6 py-16 text-center">
      <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
        {t('payments_title')}
      </h1>
      <p className="text-sm text-muted-foreground">{t('payments_body')}</p>
    </div>
  );
}
