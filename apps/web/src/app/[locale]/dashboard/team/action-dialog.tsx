'use client';

import { useActionState, useRef, type ReactNode, type RefObject } from 'react';
import { LoaderCircle } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { apiErrorMessage } from '@/lib/auth/api-error-message';
import type { ActionFailure, ActionResult } from '@/lib/auth/api-outcome';

/** The API uses this code only when an invitation is refused, so its text belongs to this page. */
const INVITATION_CONFLICT = 'conflict';

export interface TeamDialogProps {
  onClose: () => void;
  /** Takes the focus when the button that opened the dialog has left the page with its row. */
  fallbackFocus?: RefObject<HTMLElement | null>;
}

interface ActionDialogProps extends TeamDialogProps {
  title: string;
  description: string;
  /** Keeps the dialog open, so that the answer of the API is not lost. */
  pending: boolean;
  /** True once the action succeeded: the refresh is about to remove the button that opened this. */
  openerIsLeaving?: RefObject<boolean>;
  children: ReactNode;
}

/**
 * Dialog that is open for as long as it is mounted, so every opening starts clean. It is rendered
 * outside the table row it acts on: a refresh can remove the row while the error is still shown.
 */
export function ActionDialog({
  title,
  description,
  pending,
  onClose,
  fallbackFocus,
  openerIsLeaving,
  children,
}: ActionDialogProps) {
  const opener = useRef<Element | null>(null);

  return (
    <Dialog open onOpenChange={(open) => !open && !pending && onClose()}>
      <DialogContent
        onOpenAutoFocus={() => {
          opener.current = document.activeElement;
        }}
        // Radix gives the focus back only to a DialogTrigger, and this dialog has none.
        onCloseAutoFocus={(event) => {
          event.preventDefault();
          const { current } = opener;
          const stays = current?.isConnected && !openerIsLeaving?.current;
          const target = stays ? current : fallbackFocus?.current;
          if (target instanceof HTMLElement) target.focus();
        }}
      >
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription className="wrap-anywhere">{description}</DialogDescription>
        </DialogHeader>
        {children}
      </DialogContent>
    </Dialog>
  );
}

interface ConfirmDialogProps extends TeamDialogProps {
  title: string;
  description: string;
  confirmLabel: string;
  pendingLabel: string;
  action: () => Promise<ActionResult<unknown>>;
}

/** Asks before a destructive action. It closes on success and shows the refusal otherwise. */
export function ConfirmDialog({
  confirmLabel,
  pendingLabel,
  action,
  ...dialog
}: ConfirmDialogProps) {
  const t = useTranslations('team');
  const { onClose } = dialog;
  const succeeded = useRef(false);
  const [failure, confirm, pending] = useActionState(async (): Promise<ActionFailure | null> => {
    const result = await action();
    if (!result.ok) return result;
    succeeded.current = true;
    onClose();
    return null;
  }, null);

  return (
    <ActionDialog {...dialog} pending={pending} openerIsLeaving={succeeded}>
      {failure && !pending && <ActionError failure={failure} />}
      <DialogFooter>
        <Button type="button" variant="outline" disabled={pending} onClick={onClose}>
          {t('cancel')}
        </Button>
        <form action={confirm}>
          <Button type="submit" variant="destructive" disabled={pending} className="w-full">
            {pending && <LoaderCircle className="animate-spin" aria-hidden />}
            {pending ? pendingLabel : confirmLabel}
          </Button>
        </form>
      </DialogFooter>
    </ActionDialog>
  );
}

export function ActionError({ failure }: { failure: ActionFailure }) {
  const tTeam = useTranslations('team.errors');
  const tApi = useTranslations('api_errors');

  return (
    <p
      role="alert"
      className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive"
    >
      {failure.code === INVITATION_CONFLICT ? tTeam('conflict') : apiErrorMessage(tApi, failure)}
    </p>
  );
}
