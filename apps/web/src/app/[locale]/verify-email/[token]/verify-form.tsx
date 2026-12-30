'use client';

import { useActionState, useSyncExternalStore } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Link } from '@/i18n/routing';
import { ResendForm } from '../resend-form';
import { verifyEmailAction, type VerifyFormState } from './actions';

const initialState: VerifyFormState = {};

const subscribeToNothing = () => () => {};

/**
 * False on the server and until React takes over the page. A form posted before that is a browser
 * navigation, which `Referrer-Policy: no-referrer` turns into `Origin: null`, and Next.js refuses
 * a Server Action with that origin.
 */
function useHydrated(): boolean {
  return useSyncExternalStore(
    subscribeToNothing,
    () => true,
    () => false,
  );
}

export function VerifyForm({ token }: { token: string }) {
  const t = useTranslations('verify_email');
  const [{ outcome }, formAction, pending] = useActionState(verifyEmailAction, initialState);
  const hydrated = useHydrated();

  if (outcome === 'verified') {
    return (
      <div className="flex flex-col gap-5">
        <p role="status" className="text-sm">
          {t('verified')}
        </p>
        <SignInLink label={t('sign_in')} />
      </div>
    );
  }

  if (outcome === 'expired' || outcome === 'invalid') {
    return (
      <div className="flex flex-col gap-5">
        <p role="alert" className="text-sm text-destructive">
          {t(outcome)}
        </p>
        <SignInLink label={t('sign_in')} />
        <ResendForm />
      </div>
    );
  }

  return (
    <form action={formAction} className="flex flex-col gap-5">
      <input type="hidden" name="token" value={token} />
      <p className="text-sm text-muted-foreground">{t('confirm.description')}</p>
      {outcome === 'unavailable' && (
        <p role="alert" className="text-sm text-destructive">
          {t('unavailable')}
        </p>
      )}
      <Button type="submit" size="lg" disabled={!hydrated || pending} className="w-full">
        {pending && <LoaderCircle className="size-4 animate-spin" aria-hidden="true" />}
        {pending ? t('confirm.submit_pending') : t('confirm.submit')}
      </Button>
      <noscript>
        <p className="text-sm text-muted-foreground">{t('confirm.javascript_required')}</p>
      </noscript>
    </form>
  );
}

function SignInLink({ label }: { label: string }) {
  return (
    <Button asChild size="lg" className="w-full">
      <Link href="/login">{label}</Link>
    </Button>
  );
}
