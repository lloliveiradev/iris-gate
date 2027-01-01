'use client';

import { useActionState } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { PASSWORD_LENGTH } from '@/app/[locale]/password-reset/limits';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { changePasswordAction, type ChangePasswordState } from './actions';

const initialState: ChangePasswordState = {};

const ERROR_ID = 'password-error';
const HINT_ID = 'new-password-hint';

export function PasswordForm() {
  const t = useTranslations('profile.password');
  const [state, formAction, pending] = useActionState(changePasswordAction, initialState);
  const currentInvalid = state.invalidField === 'current_password';
  const newInvalid = state.invalidField === 'new_password';

  return (
    <form action={formAction}>
      <fieldset disabled={pending} className="flex min-w-0 flex-col gap-5">
        <div className="flex flex-col gap-2">
          <Label htmlFor="current_password">{t('current_label')}</Label>
          <Input
            id="current_password"
            name="current_password"
            type="password"
            autoComplete="current-password"
            required
            aria-invalid={currentInvalid}
            aria-describedby={currentInvalid ? ERROR_ID : undefined}
          />
        </div>
        <div className="flex flex-col gap-2">
          <Label htmlFor="new_password">{t('new_label')}</Label>
          {/* No `maxLength`: the browser would cut a long pasted password without a word. */}
          <Input
            id="new_password"
            name="new_password"
            type="password"
            autoComplete="new-password"
            minLength={PASSWORD_LENGTH.min}
            required
            aria-invalid={newInvalid}
            aria-describedby={newInvalid ? `${HINT_ID} ${ERROR_ID}` : HINT_ID}
          />
          <p id={HINT_ID} className="text-sm text-muted-foreground">
            {t('new_hint', PASSWORD_LENGTH)}
          </p>
        </div>

        {state.error && (
          <p
            id={ERROR_ID}
            role="alert"
            className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive"
          >
            {state.error}
          </p>
        )}

        <Button type="submit" className="w-fit">
          {pending && <LoaderCircle className="size-4 animate-spin" />}
          {pending ? t('submit_pending') : t('submit')}
        </Button>
      </fieldset>
    </form>
  );
}
