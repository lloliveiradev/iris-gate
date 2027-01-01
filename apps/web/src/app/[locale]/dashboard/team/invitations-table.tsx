'use client';

import { useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import type { Invitation } from '@iris-gate/sdk-web';
import { Badge, type BadgeProps } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { useFormatDateTime } from '@/lib/format';
import { ConfirmDialog } from './action-dialog';
import { revokeInvitationAction } from './actions';

const STATUS_VARIANT: Record<Invitation['status'], BadgeProps['variant']> = {
  pending: 'warning',
  accepted: 'success',
  expired: 'secondary',
  revoked: 'destructive',
};

interface InvitationsTableProps {
  merchantId: string;
  invitations: Invitation[];
}

export function InvitationsTable({ merchantId, invitations }: InvitationsTableProps) {
  const t = useTranslations('team');
  const formatDateTime = useFormatDateTime();
  const heading = useRef<HTMLHeadingElement>(null);
  const [revoking, setRevoking] = useState<Invitation | null>(null);

  return (
    <section aria-labelledby="invitations-title" className="space-y-3">
      <h2
        id="invitations-title"
        ref={heading}
        tabIndex={-1}
        className="font-serif text-xl text-foreground outline-none"
      >
        {t('invitations.title')}
      </h2>
      <div className="rounded-md border">
        {invitations.length === 0 ? (
          <p className="px-6 py-16 text-center text-sm text-muted-foreground">
            {t('invitations.empty')}
          </p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('invitations.columns.email')}</TableHead>
                <TableHead>{t('invitations.columns.role')}</TableHead>
                <TableHead>{t('invitations.columns.status')}</TableHead>
                <TableHead>{t('invitations.columns.expires')}</TableHead>
                <TableHead>
                  <span className="sr-only">{t('actions_column')}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {invitations.map((invitation) => (
                <TableRow key={invitation.id}>
                  <TableCell className="font-medium">{invitation.email}</TableCell>
                  <TableCell>{t(`roles.${invitation.role}`)}</TableCell>
                  <TableCell>
                    <Badge variant={STATUS_VARIANT[invitation.status]} dot>
                      {t(`invitations.status.${invitation.status}`)}
                    </Badge>
                  </TableCell>
                  <TableCell>{formatDateTime(invitation.expires_at)}</TableCell>
                  <TableCell className="text-right">
                    {invitation.status === 'pending' && (
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        aria-label={t('invitations.revoke_label', { email: invitation.email })}
                        onClick={() => setRevoking(invitation)}
                      >
                        {t('invitations.revoke')}
                      </Button>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </div>
      {revoking && (
        <ConfirmDialog
          title={t('revoke.title')}
          description={t('revoke.body', { email: revoking.email })}
          confirmLabel={t('revoke.submit')}
          pendingLabel={t('revoke.submit_pending')}
          action={() => revokeInvitationAction(merchantId, revoking.id)}
          onClose={() => setRevoking(null)}
          fallbackFocus={heading}
        />
      )}
    </section>
  );
}
