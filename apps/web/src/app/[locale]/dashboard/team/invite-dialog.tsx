'use client';

import { startTransition, useActionState, useState, type FormEvent } from 'react';
import { LoaderCircle, UserPlus } from 'lucide-react';
import { useTranslations } from 'next-intl';
import type { AssignableMemberRole, Invitation } from '@iris-gate/sdk-web';
import { Button } from '@/components/ui/button';
import { DialogFooter } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import type { ActionResult } from '@/lib/auth/api-outcome';
import { useFormatDateTime } from '@/lib/format';
import { ActionDialog, ActionError, type TeamDialogProps } from './action-dialog';
import { inviteMemberAction } from './actions';

const ASSIGNABLE_ROLES = [
  'admin',
  'developer',
  'operations',
  'risk_analyst',
  'viewer',
] as const satisfies readonly AssignableMemberRole[];

/** The role with the least access. */
const DEFAULT_ROLE: AssignableMemberRole = 'viewer';

export function InviteDialog({ merchantId }: { merchantId: string }) {
  const t = useTranslations('team.invite');
  const [open, setOpen] = useState(false);

  return (
    <>
      <Button type="button" size="lg" onClick={() => setOpen(true)}>
        <UserPlus aria-hidden />
        {t('open')}
      </Button>
      {open && <InviteForm merchantId={merchantId} onClose={() => setOpen(false)} />}
    </>
  );
}

export function InviteForm({ merchantId, ...dialog }: TeamDialogProps & { merchantId: string }) {
  const t = useTranslations('team');
  const formatDateTime = useFormatDateTime();
  const [result, invite, pending] = useActionState(
    (_previous: ActionResult<Invitation> | null, formData: FormData) =>
      inviteMemberAction(merchantId, formData),
    null,
  );

  // "Created" and not "sent": the API keeps the invitation when its email fails.
  if (result?.ok) {
    const { email, expires_at: expiresAt } = result.data;
    return (
      <ActionDialog
        {...dialog}
        title={t('invite.created_title')}
        description={t('invite.created_body', { email, date: formatDateTime(expiresAt) })}
        pending={false}
      >
        <DialogFooter>
          <Button type="button" onClick={dialog.onClose}>
            {t('invite.close')}
          </Button>
        </DialogFooter>
      </ActionDialog>
    );
  }

  // Not a form `action`, because React would clear the fields after a refusal.
  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const formData = new FormData(event.currentTarget);
    startTransition(() => invite(formData));
  };

  return (
    <ActionDialog
      {...dialog}
      title={t('invite.title')}
      description={t('invite.description')}
      pending={pending}
    >
      <form onSubmit={onSubmit} className="grid gap-4">
        <div className="grid gap-2">
          <Label htmlFor="invite-email">{t('invite.email_label')}</Label>
          <Input id="invite-email" name="email" type="email" autoComplete="off" required />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="invite-role">{t('invite.role_label')}</Label>
          <select
            id="invite-role"
            name="role"
            defaultValue={DEFAULT_ROLE}
            className="flex h-9 rounded-md border border-input bg-background px-3 text-sm shadow-xs focus-visible:border-ring focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50"
          >
            {ASSIGNABLE_ROLES.map((role) => (
              <option key={role} value={role}>
                {t(`roles.${role}`)}
              </option>
            ))}
          </select>
        </div>
        {result && !pending && <ActionError failure={result} />}
        <DialogFooter>
          <Button type="button" variant="outline" disabled={pending} onClick={dialog.onClose}>
            {t('cancel')}
          </Button>
          <Button type="submit" disabled={pending}>
            {pending && <LoaderCircle className="animate-spin" aria-hidden />}
            {pending ? t('invite.submit_pending') : t('invite.submit')}
          </Button>
        </DialogFooter>
      </form>
    </ActionDialog>
  );
}
