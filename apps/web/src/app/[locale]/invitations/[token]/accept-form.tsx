'use client';

import { useActionState, useState, useSyncExternalStore, type ReactNode } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useParams } from 'next/navigation';
import { useTranslations } from 'next-intl';
import { useFormStatus } from 'react-dom';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Link } from '@/i18n/routing';
import { acceptInvitationAction, type AcceptChoice, type AcceptFormState } from './actions';

const ACCOUNT_CHOICES = ['new', 'existing'] as const;
const ERROR_ID = 'accept-error';

const initialState: AcceptFormState = {};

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

export function AcceptForm({ signedInEmail }: { signedInEmail?: string }) {
  const t = useTranslations('invitation');
  const [state, formAction, pending] = useActionState(acceptInvitationAction, initialState);
  const [account, setAccount] = useState<(typeof ACCOUNT_CHOICES)[number]>('new');
  const locked = !useHydrated() || pending;

  if (state.unavailable) {
    return (
      <div className="space-y-5">
        <div role="alert" className="space-y-2 rounded-md border bg-muted/40 p-4 text-sm">
          <p className="font-medium">{t('unavailable.title')}</p>
          <p className="text-muted-foreground">{t('unavailable.body')}</p>
        </div>
        <Button asChild size="lg" className="w-full">
          <Link href="/login" prefetch={false}>
            {t('unavailable.sign_in')}
          </Link>
        </Button>
      </div>
    );
  }

  const errorOf = (choice: AcceptChoice) => (state.choice === choice ? state.error : undefined);
  const error = errorOf(account);
  const errorProps = { 'aria-invalid': !!error, 'aria-describedby': error ? ERROR_ID : undefined };

  return (
    <div className="space-y-6">
      <noscript>
        <p role="alert" className="rounded-md border bg-muted/40 p-3 text-sm">
          {t('javascript_required')}
        </p>
      </noscript>

      {/* It stays after a failure even if the session is gone, so that its error is still shown. */}
      {(signedInEmail || errorOf('session')) && (
        <>
          <ChoiceForm choice="session" action={formAction} locked={locked}>
            <FormError message={errorOf('session')} />
            {signedInEmail && (
              <SubmitButton label={t('session.submit', { email: signedInEmail })} />
            )}
          </ChoiceForm>
          {signedInEmail && <p className="text-sm text-muted-foreground">{t('session.or')}</p>}
        </>
      )}

      <div role="group" aria-label={t('account.label')} className="grid grid-cols-2 gap-2">
        {ACCOUNT_CHOICES.map((choice) => (
          <Button
            key={choice}
            type="button"
            variant={choice === account ? 'secondary' : 'outline'}
            aria-pressed={choice === account}
            disabled={locked}
            onClick={() => setAccount(choice)}
            className="h-auto min-h-10 whitespace-normal"
          >
            {t(`account.${choice}`)}
          </Button>
        ))}
      </div>

      {/* The key drops a typed password when the user changes form. */}
      <ChoiceForm key={account} choice={account} action={formAction} locked={locked}>
        <p className="text-sm text-muted-foreground">{t(`${account}.description`)}</p>
        {account === 'new' && (
          <div className="flex flex-col gap-2">
            <Label htmlFor="name">{t('new.name_label')}</Label>
            <Input
              id="name"
              name="name"
              autoComplete="name"
              defaultValue={state.name}
              required
              className="h-11"
              {...errorProps}
            />
          </div>
        )}
        <div className="flex flex-col gap-2">
          <Label htmlFor="password">{t(`${account}.password_label`)}</Label>
          {/* No `maxLength`: the browser would cut a long pasted password without a word. */}
          <Input
            id="password"
            name="password"
            type="password"
            autoComplete={account === 'new' ? 'new-password' : 'current-password'}
            required
            className="h-11"
            {...errorProps}
          />
        </div>
        <FormError message={error} />
        <SubmitButton label={t('submit')} />
      </ChoiceForm>
    </div>
  );
}

interface ChoiceFormProps {
  choice: AcceptChoice;
  action: (formData: FormData) => void;
  locked: boolean;
  children: ReactNode;
}

function ChoiceForm({ choice, action, locked, children }: ChoiceFormProps) {
  // Read from the address bar, so that no server component passes the token down as a prop.
  const { token } = useParams<{ token: string }>();
  return (
    <form action={action}>
      <fieldset disabled={locked} className="flex min-w-0 flex-col gap-5">
        <input type="hidden" name="token" value={token} />
        <input type="hidden" name="choice" value={choice} />
        {children}
      </fieldset>
    </form>
  );
}

function FormError({ message }: { message?: string }) {
  if (!message) return null;
  return (
    <p
      id={ERROR_ID}
      role="alert"
      className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive"
    >
      {message}
    </p>
  );
}

function SubmitButton({ label }: { label: string }) {
  const { pending } = useFormStatus();
  const t = useTranslations('invitation');
  return (
    <Button
      type="submit"
      size="lg"
      className="h-auto min-h-11 w-full whitespace-normal wrap-anywhere"
    >
      {pending && <LoaderCircle className="size-4 animate-spin" aria-hidden="true" />}
      {pending ? t('submit_pending') : label}
    </Button>
  );
}
