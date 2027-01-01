'use client';

import { useTranslations } from 'next-intl';
import type { Member } from '@iris-gate/sdk-web';
import { ConfirmDialog, type TeamDialogProps } from './action-dialog';
import { removeMemberAction } from './actions';

interface RemoveMemberDialogProps extends TeamDialogProps {
  merchantId: string;
  member: Member;
  /** The signed-in user is leaving: the next request ends the session. */
  isSelf: boolean;
}

export function RemoveMemberDialog({
  merchantId,
  member,
  isSelf,
  ...dialog
}: RemoveMemberDialogProps) {
  const t = useTranslations('team.remove');
  const { name, email } = member;

  return (
    <ConfirmDialog
      {...dialog}
      title={isSelf ? t('self_title') : t('title', { name })}
      description={isSelf ? t('self_body') : t('body', { name, email })}
      confirmLabel={t('submit')}
      pendingLabel={t('submit_pending')}
      action={() => removeMemberAction(merchantId, member.user_id)}
    />
  );
}
