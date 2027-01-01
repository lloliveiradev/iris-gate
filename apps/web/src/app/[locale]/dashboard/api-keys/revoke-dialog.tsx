'use client';

import { useState, useTransition } from 'react';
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
  DialogTrigger,
} from '@/components/ui/dialog';
import { apiErrorMessage } from '@/lib/auth/api-error-message';
import type { ActionFailure } from '@/lib/auth/api-outcome';
import { revokeKeyAction } from './actions';

interface RevokeDialogProps {
  /** Merchant the page was rendered for. */
  merchantId: string;
  keyId: string;
  name: string;
  /** Tells apart two keys with one name: a key and its replacement share it. */
  prefix: string;
}

export function RevokeDialog({ merchantId, keyId, name, prefix }: RevokeDialogProps) {
  const t = useTranslations('api_keys.revoke');
  const tCommon = useTranslations('common.actions');
  const tErrors = useTranslations('api_errors');
  const [open, setOpen] = useState(false);
  const [failure, setFailure] = useState<ActionFailure>();
  const [pending, startTransition] = useTransition();

  function onOpenChange(next: boolean) {
    // Closing now would hide the answer of the running request.
    if (pending) return;
    setFailure(undefined);
    setOpen(next);
  }

  function revoke() {
    setFailure(undefined);
    startTransition(async () => {
      const result = await revokeKeyAction(merchantId, keyId);
      if (result.ok) setOpen(false);
      else setFailure(result);
    });
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogTrigger asChild>
        <Button
          type="button"
          variant="outline"
          size="sm"
          aria-label={t('trigger_label', { name, prefix })}
        >
          {t('trigger')}
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle className="leading-snug break-words">{t('title', { name })}</DialogTitle>
          <DialogDescription>
            {t.rich('body', {
              prefix,
              code: (chunks) => <code className="font-mono text-foreground">{chunks}</code>,
            })}
          </DialogDescription>
        </DialogHeader>
        {failure && (
          <p role="alert" className="text-sm text-destructive">
            {apiErrorMessage(tErrors, failure)}
          </p>
        )}
        <DialogFooter>
          <Button
            type="button"
            variant="outline"
            disabled={pending}
            onClick={() => onOpenChange(false)}
          >
            {tCommon('cancel')}
          </Button>
          <Button type="button" variant="destructive" disabled={pending} onClick={revoke}>
            {pending && <LoaderCircle className="animate-spin" aria-hidden />}
            {pending ? t('pending') : t('confirm')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
