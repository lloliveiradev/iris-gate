'use client';

import { useActionState } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { resendVerificationAction, type ResendFormState } from './resend-action';

const initialState: ResendFormState = {};

export function ResendForm() {
  const t = useTranslations('verify_email.resend');
  const [state, formAction, pending] = useActionState(resendVerificationAction, initialState);

  if (state.sent) {
    return (
      <p role="status" className="rounded-md border bg-muted/40 p-3 text-sm">
        {t('sent')}
      </p>
    );
  }

  return (
    <form action={formAction} className="flex flex-col gap-3">
      <p className="text-sm text-muted-foreground">{t('description')}</p>
      <Label htmlFor="resend-email" className="text-sm">
        {t('email_label')}
      </Label>
      <Input
        id="resend-email"
        name="email"
        type="email"
        defaultValue={state.email}
        autoComplete="email"
        autoCapitalize="off"
        spellCheck={false}
        required
        disabled={pending}
        className="h-11"
        aria-invalid={!!state.error}
        aria-describedby={state.error ? 'resend-error' : undefined}
      />
      {state.error && (
        <p id="resend-error" role="alert" className="text-sm text-destructive">
          {state.error}
        </p>
      )}
      <Button type="submit" variant="outline" size="lg" disabled={pending} className="w-full">
        {pending && <LoaderCircle className="size-4 animate-spin" aria-hidden="true" />}
        {pending ? t('submit_pending') : t('submit')}
      </Button>
    </form>
  );
}
