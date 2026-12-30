import { getTranslations } from 'next-intl/server';
import { logoutAction } from '@/app/[locale]/login/actions';
import { Button } from '@/components/ui/button';

/** Replaces the whole dashboard while the active merchant is suspended. */
export async function SuspendedMerchant() {
  const t = await getTranslations('suspended');

  return (
    <main className="flex min-h-screen items-center justify-center px-6">
      <div className="max-w-md space-y-4 text-center">
        <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
          {t('title')}
        </h1>
        <p className="text-sm text-muted-foreground">{t('body')}</p>
        <p className="text-sm text-muted-foreground">{t('support')}</p>
        <form action={logoutAction}>
          <Button type="submit" variant="outline">
            {t('sign_out')}
          </Button>
        </form>
      </div>
    </main>
  );
}
