'use client';

import { useEffect, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { Check, CircleDollarSign, Copy, Eye, LoaderCircle, ShieldCheck } from 'lucide-react';
import type { PaymentIntent } from '@iris-gate/sdk-web';
import { DropdownMenuItem, DropdownMenuSeparator } from '@/components/ui/dropdown-menu';
import { DataTableRowActions } from '@/components/data-table/row-actions';
import { Link } from '@/i18n/routing';
import { useAuthorizePaymentIntent, useCapturePaymentIntent } from '@/lib/queries/payment-intents';

interface PaymentIntentRowActionsProps {
  intent: PaymentIntent;
  mayAuthorize: boolean;
  mayCapture: boolean;
}

export function PaymentIntentRowActions({
  intent,
  mayAuthorize,
  mayCapture,
}: PaymentIntentRowActionsProps) {
  const t = useTranslations('dashboard.payment_intents');
  const tActions = useTranslations('dashboard.payment_intents.actions');
  const authorize = useAuthorizePaymentIntent();
  const capture = useCapturePaymentIntent();
  const [copied, setCopied] = useState(false);
  const copyTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (copyTimer.current) clearTimeout(copyTimer.current);
    };
  }, []);

  const canAuthorize = mayAuthorize && intent.status === 'pending';
  const canCapture = mayCapture && intent.status === 'authorized';
  const authorizing = authorize.isPending && authorize.variables?.id === intent.id;
  const capturing = capture.isPending && capture.variables?.id === intent.id;

  const onCopy = async () => {
    try {
      await navigator.clipboard.writeText(intent.id);
      setCopied(true);
      if (copyTimer.current) clearTimeout(copyTimer.current);
      copyTimer.current = setTimeout(() => setCopied(false), 1500);
    } catch {
      // navigator.clipboard may reject in non-secure contexts; silently ignore.
    }
  };

  return (
    <DataTableRowActions label={t('row_actions_label')}>
      <DropdownMenuItem asChild>
        <Link href={`/dashboard/payment-intents/${intent.id}`} prefetch={false} className="gap-2">
          <Eye className="size-4" aria-hidden />
          {tActions('view_details')}
        </Link>
      </DropdownMenuItem>
      {(mayAuthorize || mayCapture) && <DropdownMenuSeparator />}
      {mayAuthorize && (
        <DropdownMenuItem
          disabled={!canAuthorize || authorizing}
          onSelect={(event) => {
            event.preventDefault();
            if (!canAuthorize) return;
            authorize.mutate({ id: intent.id });
          }}
          className="gap-2"
        >
          {authorizing ? (
            <LoaderCircle className="size-4 animate-spin" aria-hidden />
          ) : (
            <ShieldCheck className="size-4" aria-hidden />
          )}
          {authorizing ? tActions('authorize_pending') : tActions('authorize')}
        </DropdownMenuItem>
      )}
      {mayCapture && (
        <DropdownMenuItem
          disabled={!canCapture || capturing}
          onSelect={(event) => {
            event.preventDefault();
            if (!canCapture) return;
            capture.mutate({ id: intent.id });
          }}
          className="gap-2"
        >
          {capturing ? (
            <LoaderCircle className="size-4 animate-spin" aria-hidden />
          ) : (
            <CircleDollarSign className="size-4" aria-hidden />
          )}
          {capturing ? tActions('capture_pending') : tActions('capture')}
        </DropdownMenuItem>
      )}
      <DropdownMenuSeparator />
      <DropdownMenuItem
        onSelect={(event) => {
          event.preventDefault();
          void onCopy();
        }}
        className="gap-2"
      >
        {copied ? (
          <Check className="size-4 text-emerald-500" aria-hidden />
        ) : (
          <Copy className="size-4" aria-hidden />
        )}
        {copied ? tActions('copied') : tActions('copy_id')}
      </DropdownMenuItem>
    </DataTableRowActions>
  );
}
