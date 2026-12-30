'use client';

import { useActionState } from 'react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { platformLoginAction, type PlatformLoginFormState } from './actions';

const initialState: PlatformLoginFormState = {};

export function PlatformLoginForm({ next }: { next?: string }) {
  const t = useTranslations('admin.login');
  const [state, formAction, pending] = useActionState(platformLoginAction, initialState);
  const errorProps = {
    'aria-invalid': !!state.error,
    'aria-describedby': state.error ? 'login-error' : undefined,
  };

  return (
    <form action={formAction} className="flex flex-col gap-5">
      {next && <input type="hidden" name="next" value={next} />}
      <div className="flex flex-col gap-2">
        <Label htmlFor="email">{t('email_label')}</Label>
        <Input
          id="email"
          name="email"
          type="email"
          defaultValue={state.email}
          autoComplete="username"
          autoCapitalize="off"
          spellCheck={false}
          required
          disabled={pending}
          className="h-11"
          {...errorProps}
        />
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="password">{t('password_label')}</Label>
        <Input
          id="password"
          name="password"
          type="password"
          autoComplete="current-password"
          maxLength={128}
          required
          disabled={pending}
          className="h-11"
          {...errorProps}
        />
      </div>

      {state.error && (
        <p
          id="login-error"
          role="alert"
          className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive"
        >
          {state.error}
        </p>
      )}

      <Button type="submit" size="lg" disabled={pending} className="w-full">
        {pending ? t('submit_pending') : t('submit')}
      </Button>
    </form>
  );
}
