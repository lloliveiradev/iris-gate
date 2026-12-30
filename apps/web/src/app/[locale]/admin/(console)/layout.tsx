import type { ReactNode } from 'react';
import type { Route } from 'next';
import { getTranslations } from 'next-intl/server';
import { LocaleSwitcher } from '@/components/i18n/locale-switcher';
import { ThemeToggle } from '@/components/theme/theme-toggle';
import { Button } from '@/components/ui/button';
import { Link } from '@/i18n/routing';
import { platformLogoutAction } from '../login/actions';

export const dynamic = 'force-dynamic';

/** Frame of the console. It is not a guard: every page loads its data through loadPlatformData(). */
export default async function ConsoleLayout({ children }: { children: ReactNode }) {
  const t = await getTranslations('admin');

  return (
    <div className="min-h-screen">
      <header className="flex items-center justify-between gap-4 border-b bg-muted/20 px-6 py-4">
        <Link href={'/admin' as Route} prefetch={false} className="font-semibold tracking-tight">
          IrisGate · {t('title')}
        </Link>
        <div className="flex items-center gap-1">
          <LocaleSwitcher />
          <ThemeToggle />
          <form action={platformLogoutAction}>
            <Button type="submit" variant="outline" size="sm">
              {t('sign_out')}
            </Button>
          </form>
        </div>
      </header>
      <main>{children}</main>
    </div>
  );
}
