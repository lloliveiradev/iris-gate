import { createElement } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ActionResult } from '@/lib/auth/api-outcome';
import { writeDashboardSession } from '@/lib/session';
import {
  dashboardSession,
  FAKE_ACCESS,
  MERCHANT_ID,
  OTHER_MERCHANT_ID,
  problem,
  stubApi,
  USER_ID,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import { renderToHtml } from '@/test-support/render';
import messages from '../../../../../messages/en.json';
import { ActionError } from './action-dialog';
import { inviteMemberAction, removeMemberAction, revokeInvitationAction } from './actions';

const refresh = vi.hoisted(() => vi.fn());
vi.mock('next/cache', () => ({ refresh }));
vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const INVITATION_ID = '44444444-4444-4444-8444-444444444444';
const INVITEE = 'bia@example.com';
const INVITATION = { id: INVITATION_ID, email: INVITEE, role: 'viewer', status: 'pending' };

const INVITE_ROUTE = 'POST /v1/invitations';
const REVOKE_ROUTE = `POST /v1/invitations/${INVITATION_ID}/revoke`;
const REMOVE_ROUTE = `DELETE /v1/members/${USER_ID}`;

const apiErrors = messages.api_errors;

function inviteForm(fields: Record<string, string> = {}): FormData {
  const form = new FormData();
  const values = { email: INVITEE, role: 'viewer', ...fields };
  for (const [name, value] of Object.entries(values)) form.set(name, value);
  return form;
}

const invite = (merchantId = MERCHANT_ID) => inviteMemberAction(merchantId, inviteForm());
const revoke = (merchantId = MERCHANT_ID) => revokeInvitationAction(merchantId, INVITATION_ID);
const remove = (merchantId = MERCHANT_ID) => removeMemberAction(merchantId, USER_ID);

async function shownError(result: ActionResult<unknown>): Promise<string> {
  if (result.ok) throw new Error('expected a failure');
  return renderToHtml(createElement(ActionError, { failure: result }));
}

beforeEach(async () => {
  startRequest({ 'x-iris-path': '/en/dashboard/team' });
  await writeDashboardSession(dashboardSession());
});

afterEach(() => {
  vi.unstubAllGlobals();
  refresh.mockClear();
});

describe('team actions', () => {
  it('invites with the trimmed email and the role, and nothing else', async () => {
    const calls = stubApi({ [INVITE_ROUTE]: () => Response.json(INVITATION, { status: 201 }) });

    const form = inviteForm({ email: ` ${INVITEE} `, merchant_id: OTHER_MERCHANT_ID });
    await expect(inviteMemberAction(MERCHANT_ID, form)).resolves.toEqual({
      ok: true,
      data: INVITATION,
    });

    expect(calls[0]?.body).toEqual({ email: INVITEE, role: 'viewer' });
    expect(calls[0]?.headers.get('authorization')).toBe(`Bearer ${FAKE_ACCESS}`);
    expect(refresh).toHaveBeenCalledOnce();
  });

  it('revokes the invitation and refreshes the list', async () => {
    stubApi({ [REVOKE_ROUTE]: () => Response.json({ ...INVITATION, status: 'revoked' }) });

    await expect(revoke()).resolves.toMatchObject({ ok: true });
    expect(refresh).toHaveBeenCalledOnce();
  });

  it('removes the member and refreshes the list', async () => {
    stubApi({ [REMOVE_ROUTE]: () => new Response(null, { status: 204 }) });

    await expect(remove()).resolves.toEqual({ ok: true, data: undefined });
    expect(refresh).toHaveBeenCalledOnce();
  });

  it.each([
    ['invite', invite],
    ['revoke', revoke],
    ['remove', remove],
  ])('%s calls no API when another merchant is active', async (_name, act) => {
    const calls = stubApi({});

    await expect(act(OTHER_MERCHANT_ID)).resolves.toEqual({
      ok: false,
      code: 'active_merchant_changed',
    });
    expect(calls).toHaveLength(0);
    // A refresh would show the other merchant under a dialog opened for this one.
    expect(refresh).not.toHaveBeenCalled();
  });

  it.each([
    ['invite', INVITE_ROUTE, invite],
    ['revoke', REVOKE_ROUTE, revoke],
    ['remove', REMOVE_ROUTE, remove],
  ])('%s goes to login when the session has ended', async (_name, route, act) => {
    stubApi({ [route]: () => problem(401, 'invalid_token') });

    await expect(redirectOf(() => act())).resolves.toContain('/en/login?reason=session_ended');
  });
});

describe('TEAM1 refusals of the API', () => {
  it.each([
    ['invite', INVITE_ROUTE, invite, 400, 'validation_error', apiErrors.validation_error],
    ['invite', INVITE_ROUTE, invite, 403, 'insufficient_scope', apiErrors.insufficient_scope],
    ['invite', INVITE_ROUTE, invite, 404, 'not_found', apiErrors.not_found],
    ['invite', INVITE_ROUTE, invite, 409, 'conflict', messages.team.errors.conflict],
    ['revoke', REVOKE_ROUTE, revoke, 400, 'validation_error', apiErrors.validation_error],
    ['revoke', REVOKE_ROUTE, revoke, 403, 'insufficient_scope', apiErrors.insufficient_scope],
    ['revoke', REVOKE_ROUTE, revoke, 404, 'not_found', apiErrors.not_found],
    [
      'revoke',
      REVOKE_ROUTE,
      revoke,
      409,
      'invitation_unavailable',
      apiErrors.invitation_unavailable,
    ],
    ['remove', REMOVE_ROUTE, remove, 400, 'validation_error', apiErrors.validation_error],
    ['remove', REMOVE_ROUTE, remove, 403, 'insufficient_scope', apiErrors.insufficient_scope],
    ['remove', REMOVE_ROUTE, remove, 404, 'not_found', apiErrors.not_found],
    ['remove', REMOVE_ROUTE, remove, 409, 'cannot_remove_owner', apiErrors.cannot_remove_owner],
    [
      'remove',
      REMOVE_ROUTE,
      remove,
      409,
      'invalid_status_transition',
      apiErrors.invalid_status_transition,
    ],
    [
      'invite',
      INVITE_ROUTE,
      invite,
      403,
      'reauthentication_required',
      apiErrors.reauthentication_required,
    ],
  ])('%s (%s) maps %#: %i %s', async (_name, route, act, status, code, text) => {
    stubApi({ [route]: () => problem(status, code) });

    const result = await act();

    expect(result).toEqual({ ok: false, code });
    await expect(shownError(result)).resolves.toContain(text);
  });

  it('sends a role that cannot be invited to the API, which refuses it', async () => {
    const calls = stubApi({ [INVITE_ROUTE]: () => problem(400, 'validation_error') });

    await expect(
      inviteMemberAction(MERCHANT_ID, inviteForm({ role: 'owner' })),
    ).resolves.toMatchObject({ ok: false, code: 'validation_error' });
    expect(calls).toHaveLength(1);
  });
});

describe('TEAM3 a list that is out of date', () => {
  it.each([
    ['revoke', REVOKE_ROUTE, revoke, 200, 409, 'invitation_unavailable'],
    ['remove', REMOVE_ROUTE, remove, 204, 404, 'not_found'],
  ] as const)(
    'a repeated %s returns the answer of the API and refreshes again',
    async (_name, route, act, firstStatus, status, code) => {
      let repeated = false;
      stubApi({
        [route]: () => {
          if (repeated) return problem(status, code);
          repeated = true;
          return firstStatus === 204
            ? new Response(null, { status: firstStatus })
            : Response.json(INVITATION);
        },
      });

      await expect(act()).resolves.toMatchObject({ ok: true });
      await expect(act()).resolves.toEqual({ ok: false, code });
      expect(refresh).toHaveBeenCalledTimes(2);
    },
  );

  it.each([
    ['invite', INVITE_ROUTE, invite, 409, 'conflict'],
    ['remove', REMOVE_ROUTE, remove, 409, 'cannot_remove_owner'],
    ['remove', REMOVE_ROUTE, remove, 409, 'invalid_status_transition'],
  ])('%s (%s) refreshes after %#: %i %s', async (_name, route, act, status, code) => {
    stubApi({ [route]: () => problem(status, code) });

    await act();

    expect(refresh).toHaveBeenCalledOnce();
  });

  it('is not assumed when the answer says nothing about the list', async () => {
    stubApi({ [REMOVE_ROUTE]: () => problem(500, 'internal') });

    await remove();

    expect(refresh).not.toHaveBeenCalled();
  });
});
