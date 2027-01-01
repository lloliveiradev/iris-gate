'use client';

import { useEffect, useId, useRef, useState, type FormEvent, type RefObject } from 'react';
import { LoaderCircle } from 'lucide-react';
import { unstable_rethrow } from 'next/navigation';
import { useTranslations } from 'next-intl';
import { reauthenticateAction } from '@/app/[locale]/dashboard/reauthenticate-action';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { apiErrorMessage } from '@/lib/auth/api-error-message';
import type { ActionFailure, ActionResult } from '@/lib/auth/api-outcome';

/** The request never got an answer. `api_errors` has the generic message for this code. */
const NO_ANSWER: ActionFailure = { ok: false, code: 'unknown' };

/** Matches the password length cap on the login form. */
const PASSWORD_MAX_LENGTH = 128;

interface StepUpDialogProps {
  open: boolean;
  /** Identifies one open of the dialog so each prompt mounts a fresh form. */
  generation?: number;
  onConfirmed: () => void;
  onCancelled: () => void;
}

/** Asks for the current password. Use it through `useStepUp`. */
export function StepUpDialog({
  open,
  generation = 0,
  onConfirmed,
  onCancelled,
}: StepUpDialogProps) {
  const t = useTranslations('step_up');
  const formRef = useRef<HTMLFormElement>(null);
  const returnFocusRef = useRef<Element | null>(null);
  const cancelledKeyRef = useRef<string | null>(null);
  const [closeCount, setCloseCount] = useState(0);
  const formKey = `${generation}-${closeCount}`;

  // Radix gives the focus back only to a `DialogTrigger`, and this dialog has none.
  function rememberFocus() {
    returnFocusRef.current = document.activeElement;
  }

  function restoreFocus(event: Event) {
    event.preventDefault();
    const target = returnFocusRef.current;
    returnFocusRef.current = null;
    if (!(target instanceof HTMLElement) || !target.isConnected) return;
    const active = document.activeElement;
    const closingDialog = event.currentTarget instanceof Node ? event.currentTarget : null;
    const focusMovedElsewhere =
      active !== null &&
      active !== document.body &&
      active !== document.documentElement &&
      !closingDialog?.contains(active);
    if (!focusMovedElsewhere) target.focus();
  }

  function handleConfirmed() {
    if (cancelledKeyRef.current === formKey) return;
    onConfirmed();
  }

  function cancel() {
    cancelledKeyRef.current = formKey;
    // The field stays on the page while the closing animation runs; reset both DOM and form state.
    formRef.current?.reset();
    setCloseCount((count) => count + 1);
    onCancelled();
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !next && cancel()}>
      <DialogContent
        className="sm:max-w-md"
        onOpenAutoFocus={rememberFocus}
        onCloseAutoFocus={restoreFocus}
      >
        <DialogHeader>
          <DialogTitle>{t('title')}</DialogTitle>
          <DialogDescription>{t('description')}</DialogDescription>
        </DialogHeader>
        <PasswordForm
          key={formKey}
          open={open}
          formRef={formRef}
          onConfirmed={handleConfirmed}
          onCancel={cancel}
        />
      </DialogContent>
    </Dialog>
  );
}

interface PasswordFormProps {
  open: boolean;
  formRef: RefObject<HTMLFormElement | null>;
  onConfirmed: () => void;
  onCancel: () => void;
}

/**
 * The password lives only in the uncontrolled field. The form does not use `useActionState`: its
 * updates are transitions, and React holds those back while the transition of the action that
 * waits for this dialog is running, so a wrong password would never be reported.
 */
function PasswordForm({ open, formRef, onConfirmed, onCancel }: PasswordFormProps) {
  const t = useTranslations('step_up');
  const tError = useTranslations('api_errors');
  const id = useId();
  const passwordRef = useRef<HTMLInputElement>(null);
  const attemptRef = useRef(0);
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<ActionFailure | null>(null);

  // Invalidate any in-flight confirmation when the dialog closes or this form unmounts.
  useEffect(() => {
    if (!open) {
      attemptRef.current += 1;
      return;
    }
    return () => {
      attemptRef.current += 1;
    };
  }, [open]);

  async function confirm(form: HTMLFormElement) {
    attemptRef.current += 1;
    const attempt = attemptRef.current;
    const password = String(new FormData(form).get('password') ?? '');
    setPending(true);
    setFailure(null);

    let outcome: ActionResult;
    try {
      outcome = await reauthenticateAction(password);
    } catch (err) {
      // Next.js follows a redirect to login that reaches the window as an unhandled rejection.
      unstable_rethrow(err);
      outcome = NO_ANSWER;
    }

    if (attemptRef.current !== attempt) return;
    form.reset();
    setPending(false);
    if (outcome.ok) {
      onConfirmed();
    } else {
      setFailure(outcome);
      passwordRef.current?.focus();
    }
  }

  function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    // React events cross portals: without this, a form around the dialog would be submitted too.
    event.stopPropagation();
    if (!pending) void confirm(event.currentTarget);
  }

  function handleCancel() {
    attemptRef.current += 1;
    onCancel();
  }

  const passwordId = `${id}-password`;
  const errorId = `${id}-error`;

  return (
    <form ref={formRef} onSubmit={handleSubmit} className="flex flex-col gap-5">
      <div className="flex flex-col gap-2">
        <Label htmlFor={passwordId}>{t('password_label')}</Label>
        <Input
          ref={passwordRef}
          id={passwordId}
          name="password"
          type="password"
          autoComplete="current-password"
          maxLength={PASSWORD_MAX_LENGTH}
          required
          // Not `disabled`, which would drop the focus when the password is wrong.
          readOnly={pending}
          className="h-11"
          aria-invalid={!!failure}
          aria-describedby={failure ? errorId : undefined}
        />
      </div>
      {failure && (
        <p
          id={errorId}
          role="alert"
          className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive"
        >
          {apiErrorMessage(tError, failure)}
        </p>
      )}
      <DialogFooter>
        <Button type="button" variant="outline" onClick={handleCancel}>
          {t('cancel')}
        </Button>
        <Button type="submit" disabled={pending}>
          {pending && <LoaderCircle className="size-4 animate-spin" aria-hidden="true" />}
          {pending ? t('submit_pending') : t('submit')}
        </Button>
      </DialogFooter>
    </form>
  );
}
