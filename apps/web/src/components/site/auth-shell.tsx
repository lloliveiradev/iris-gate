import type { ReactNode } from 'react';
import Image from 'next/image';
import { LocaleSwitcher } from '@/components/i18n/locale-switcher';
import { ThemeToggle } from '@/components/theme/theme-toggle';
import { Link } from '@/i18n/routing';

interface AuthShellProps {
  title: string;
  description?: string;
  children: ReactNode;
}

/** Frame of the public account pages: the logo, the language and theme controls, one column. */
export function AuthShell({ title, description, children }: AuthShellProps) {
  return (
    <div className="flex min-h-screen flex-col bg-background">
      <header className="flex items-center justify-between px-6 py-6 lg:px-10">
        <Link href="/" className="flex items-center gap-2 text-sm font-semibold tracking-tight">
          <Image
            src="/icon.png"
            alt=""
            width={56}
            height={56}
            className="size-7 rounded object-contain"
          />
          <span>IrisGate</span>
        </Link>
        <div className="flex items-center gap-1">
          <LocaleSwitcher />
          <ThemeToggle />
        </div>
      </header>
      <main className="flex flex-1 items-center justify-center px-6 pb-12 lg:px-10">
        <div className="w-full max-w-md space-y-8">
          <div className="space-y-2">
            <h1 className="font-serif text-3xl font-normal tracking-tight text-foreground">
              {title}
            </h1>
            {description && <p className="text-sm text-muted-foreground">{description}</p>}
          </div>
          {children}
        </div>
      </main>
    </div>
  );
}
