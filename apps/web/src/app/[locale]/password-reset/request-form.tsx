'use client';

import { useActionState } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { requestPasswordResetAction, type RequestResetState } from './actions';

const initialState: RequestResetState = {};

export function RequestForm() {
  const t = useTranslations('password_reset.request');
  const [state, formAction, pending] = useActionState(requestPasswordResetAction, initialState);

  if (state.sent) {
    return (
      <div role="status" className="space-y-1 rounded-md border bg-muted/40 p-4 text-sm">
        <p className="font-medium">{t('sent_title')}</p>
        <p className="text-muted-foreground">{t('sent_body')}</p>
      </div>
    );
  }

  return (
    <form action={formAction} className="flex flex-col gap-5">
      <p className="text-sm text-muted-foreground">{t('description')}</p>
      <div className="flex flex-col gap-2">
        <Label htmlFor="email" className="text-sm">
          {t('email_label')}
        </Label>
        <Input
          id="email"
          name="email"
          type="email"
          placeholder={t('email_placeholder')}
          defaultValue={state.email}
          autoComplete="username"
          autoCapitalize="off"
          spellCheck={false}
          required
          disabled={pending}
          className="h-11"
          aria-invalid={!!state.error}
          aria-describedby={state.error ? 'request-error' : undefined}
        />
      </div>

      {state.error && (
        <p
          id="request-error"
          role="alert"
          className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive"
        >
          {state.error}
        </p>
      )}

      <Button type="submit" size="lg" disabled={pending} className="w-full">
        {pending && <LoaderCircle className="size-4 animate-spin" />}
        {pending ? t('submit_pending') : t('submit')}
      </Button>
    </form>
  );
}
