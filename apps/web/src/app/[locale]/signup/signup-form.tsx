'use client';

import { useActionState, type ComponentProps } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { signUpAction, type SignUpField, type SignUpFormState } from './actions';

const initialState: SignUpFormState = {};

export function SignUpForm() {
  const t = useTranslations('signup.form');
  const [{ values, errors }, formAction, pending] = useActionState(signUpAction, initialState);

  return (
    <form action={formAction} className="flex flex-col gap-5">
      <Field
        name="name"
        label={t('name_label')}
        error={errors?.name}
        defaultValue={values?.name}
        autoComplete="name"
        disabled={pending}
      />
      <Field
        name="email"
        type="email"
        label={t('email_label')}
        error={errors?.email}
        defaultValue={values?.email}
        autoComplete="email"
        autoCapitalize="off"
        spellCheck={false}
        disabled={pending}
      />
      <Field
        name="password"
        type="password"
        label={t('password_label')}
        hint={t('password_hint')}
        error={errors?.password}
        autoComplete="new-password"
        disabled={pending}
      />
      <Field
        name="legal_name"
        label={t('legal_name_label')}
        error={errors?.legal_name}
        defaultValue={values?.legal_name}
        autoComplete="organization"
        disabled={pending}
      />
      <Field
        name="document"
        label={t('document_label')}
        hint={t('document_hint')}
        error={errors?.document}
        defaultValue={values?.document}
        autoComplete="off"
        inputMode="numeric"
        disabled={pending}
      />

      {errors?.form && (
        <p
          role="alert"
          className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive"
        >
          {errors.form}
        </p>
      )}

      <Button type="submit" size="lg" disabled={pending} className="w-full">
        {pending && <LoaderCircle className="size-4 animate-spin" aria-hidden="true" />}
        {pending ? t('submit_pending') : t('submit')}
      </Button>
    </form>
  );
}

interface FieldProps extends ComponentProps<typeof Input> {
  name: SignUpField;
  label: string;
  hint?: string;
  error?: string;
}

function Field({ name, label, hint, error, ...inputProps }: FieldProps) {
  const note = error ?? hint;
  const noteId = `${name}-note`;

  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={name} className="text-sm">
        {label}
      </Label>
      <Input
        id={name}
        name={name}
        required
        className="h-11"
        aria-invalid={!!error}
        aria-describedby={note ? noteId : undefined}
        {...inputProps}
      />
      {note && (
        <p
          id={noteId}
          role={error ? 'alert' : undefined}
          className={error ? 'text-sm text-destructive' : 'text-xs text-muted-foreground'}
        >
          {note}
        </p>
      )}
    </div>
  );
}
