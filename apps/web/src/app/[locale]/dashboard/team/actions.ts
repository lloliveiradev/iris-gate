'use server';

import { refresh } from 'next/cache';
import type { AssignableMemberRole, Invitation, IrisClient } from '@iris-gate/sdk-web';
import type { ActionResult } from '@/lib/auth/api-outcome';
import { runMerchantAction } from '@/lib/auth/merchant-action';

/** Refusals which mean that the lists on the page no longer match the API. */
const STALE_LIST_CODES: ReadonlySet<string> = new Set([
  'not_found',
  'conflict',
  'invitation_unavailable',
  'cannot_remove_owner',
  'invalid_status_transition',
]);

export async function inviteMemberAction(
  merchantId: string,
  formData: FormData,
): Promise<ActionResult<Invitation>> {
  const email = String(formData.get('email') ?? '').trim();
  // The API checks the role, and refuses one that cannot be assigned.
  const role = String(formData.get('role') ?? '') as AssignableMemberRole;
  return changeTeam(merchantId, (client) => client.createInvitation({ email, role }));
}

export async function revokeInvitationAction(
  merchantId: string,
  invitationId: string,
): Promise<ActionResult<Invitation>> {
  return changeTeam(merchantId, (client) => client.revokeInvitation(invitationId));
}

export async function removeMemberAction(
  merchantId: string,
  userId: string,
): Promise<ActionResult<void>> {
  return changeTeam(merchantId, (client) => client.removeMember(userId));
}

async function changeTeam<T>(
  merchantId: string,
  change: (client: IrisClient) => Promise<T>,
): Promise<ActionResult<T>> {
  const result = await runMerchantAction(merchantId, change);
  if (result.ok || STALE_LIST_CODES.has(result.code)) refresh();
  return result;
}
