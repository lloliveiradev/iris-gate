'use client';

import { useActionState, useSyncExternalStore } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useParams } from 'next/navigation';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Link } from '@/i18n/routing';
import { PASSWORD_LENGTH } from '../limits';
import { confirmPasswordResetAction, type ConfirmResetState } from './actions';

const initialState: ConfirmResetState = {};

const subscribeNoop = () => () => {};
const isClientHydrated = (): boolean => true;
const isServerHydrated = (): boolean => false;

export function ConfirmForm() {
  const t = useTranslations('password_reset.confirm');
  // Read from the address bar, so that no server component passes the token down as a prop.
  const { token } = useParams<{ token: string }>();
  const [state, formAction, pending] = useActionState(confirmPasswordResetAction, initialState);
  // Served with `Referrer-Policy: no-referrer`, so a pre-hydration POST sends `Origin: null`
  // and Next.js rejects the Server Action. Gate submission until React hydrates.
  const hydrated = useSyncExternalStore(subscribeNoop, isClientHydrated, isServerHydrated);

  if (state.linkUnavailable) {
    return (
      <div role="alert" className="space-y-3 rounded-md border bg-muted/40 p-4 text-sm">
        <p className="font-medium">{t('unavailable_title')}</p>
        <p className="text-muted-foreground">{t('unavailable_body')}</p>
        <Link
          href="/password-reset"
          className="inline-block font-medium text-foreground underline underline-offset-4"
        >
          {t('request_new')}
        </Link>
      </div>
    );
  }

  return (
    <div>
      <noscript>
        <p role="alert" className="mb-5 rounded-md border bg-muted/40 p-3 text-sm">
          {t('javascript_required')}
        </p>
      </noscript>
      {/* Keep action={formAction}: Next.js emits POST; React 19 rejects an explicit method. */}
      <form action={formAction}>
        <fieldset disabled={pending || !hydrated} className="flex min-w-0 flex-col gap-5">
          <input type="hidden" name="token" value={token} />
          <p id="password-hint" className="text-sm text-muted-foreground">
            {t('description', PASSWORD_LENGTH)}
          </p>
          <div className="flex flex-col gap-2">
            <Label htmlFor="new_password" className="text-sm">
              {t('password_label')}
            </Label>
            {/* No `maxLength`: the browser would cut a long pasted password without a word. */}
            <Input
              id="new_password"
              name="new_password"
              type="password"
              autoComplete="new-password"
              minLength={PASSWORD_LENGTH.min}
              required
              className="h-11"
              aria-invalid={!!state.error}
              aria-describedby={state.error ? 'password-hint confirm-error' : 'password-hint'}
            />
          </div>

          {state.error && (
            <p
              id="confirm-error"
              role="alert"
              className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive"
            >
              {state.error}
            </p>
          )}

          <Button type="submit" size="lg" className="w-full">
            {pending && <LoaderCircle className="size-4 animate-spin" />}
            {pending ? t('submit_pending') : t('submit')}
          </Button>
        </fieldset>
      </form>
    </div>
  );
}
