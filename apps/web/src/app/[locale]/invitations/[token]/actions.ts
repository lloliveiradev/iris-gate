'use server';

import { redirect, unstable_rethrow } from 'next/navigation';
import { getLocale, getTranslations } from 'next-intl/server';
import { publicClient } from '@/lib/api-client';
import { toFailure } from '@/lib/auth/api-outcome';
import {
  isExpired,
  isTokenPair,
  merchantClaim,
  newDashboardSession,
  type DashboardSession,
} from '@/lib/auth/token-session';
import { readDashboardSession, writeDashboardSession } from '@/lib/session';

/** How the invitee proves who they are: a new account, a password, or the current session. */
export type AcceptChoice = 'new' | 'existing' | 'session';

/** Never carries the token or the password. The name fills the form again after a failure. */
export interface AcceptFormState {
  /** The form that `error` belongs to. */
  choice?: AcceptChoice;
  name?: string;
  error?: string;
  /** Final: no other attempt can accept this invitation. */
  unavailable?: true;
}

interface Proof {
  choice: AcceptChoice;
  name: string;
  password: string;
}

// Limits of the accept handler: libs/identity/infra/httpapi/invitation_accept.go.
const NAME_MAX_LENGTH = 120;
const PASSWORD_MIN_LENGTH = 12;
const PASSWORD_MAX_LENGTH = 128;

const DEFAULT_RETRY_SECONDS = 60;

/** A 401 always means that the invited address has an account, and that the proof is not for it. */
const REFUSED_PROOF = {
  new: 'account_exists',
  existing: 'wrong_password',
  session: 'other_account',
} as const;

/** Without a name, a 400 means that the API wanted to create an account. */
const INVALID_BODY = {
  new: 'new_invalid',
  existing: 'no_account',
  session: 'no_account',
} as const;

export async function acceptInvitationAction(
  _prev: AcceptFormState,
  formData: FormData,
): Promise<AcceptFormState> {
  const proof = readProof(formData);
  const { choice, name } = proof;
  const t = await getTranslations('invitation.errors');

  if (choice === 'new' && !isNewAccount(proof)) return { choice, name, error: t('new_invalid') };
  if (choice === 'existing' && !hasLength(proof.password, 1, PASSWORD_MAX_LENGTH)) {
    return { choice, name, error: t('existing_invalid') };
  }

  const previous = await readDashboardSession();
  if (choice === 'session') {
    if (!previous) return { choice, error: t('session_missing') };
    // The proxy could not refresh it for a transient reason, so the session may still be good.
    if (isExpired(previous, Date.now())) return { choice, error: t('unavailable') };
  }

  let joined: DashboardSession;
  try {
    joined = await accept(String(formData.get('token') ?? ''), proof, previous);
  } catch (err) {
    unstable_rethrow(err);
    return describeFailure(err, proof);
  }

  await writeDashboardSession(joined);
  if (previous) await endSession(previous);
  redirect(`/${await getLocale()}/dashboard`);
}

function readProof(formData: FormData): Proof {
  const choice = formData.get('choice');
  return {
    choice: choice === 'existing' || choice === 'session' ? choice : 'new',
    name: String(formData.get('name') ?? '').trim(),
    password: String(formData.get('password') ?? ''),
  };
}

function isNewAccount({ name, password }: Proof): boolean {
  return (
    hasLength(name, 1, NAME_MAX_LENGTH) &&
    hasLength(password, PASSWORD_MIN_LENGTH, PASSWORD_MAX_LENGTH)
  );
}

/** Counts code points, as the API does. */
function hasLength(value: string, min: number, max: number): boolean {
  const { length } = [...value];
  return length >= min && length <= max;
}

/** Sends the bearer token only for the "accept as" choice; the other two prove another account. */
async function accept(
  token: string,
  { choice, name, password }: Proof,
  current: DashboardSession | null,
): Promise<DashboardSession> {
  const anonymous = await publicClient();
  const client =
    choice === 'session' && current ? anonymous.withAccessToken(current.accessToken) : anonymous;
  const body = { new: { name, password }, existing: { password }, session: {} }[choice];

  const pair: unknown = await client.acceptInvitation(token, body);
  // The merchant comes from the token, not from `/v1/me`: the invitation is already spent, and a
  // second call that fails would leave the new member without a session.
  const merchantId = isTokenPair(pair) ? merchantClaim(pair.access_token) : undefined;
  if (!isTokenPair(pair) || !merchantId) throw new Error('the accept answer has no usable session');
  return newDashboardSession(pair, merchantId, Date.now());
}

/** Best effort: without this call the old refresh family lives until it expires. */
async function endSession(session: DashboardSession): Promise<void> {
  try {
    await (await publicClient()).withAccessToken(session.accessToken).logout();
  } catch (err) {
    unstable_rethrow(err);
  }
}

/** A refused proof says nothing about the current session, so no failure here ends it. */
async function describeFailure(err: unknown, { choice, name }: Proof): Promise<AcceptFormState> {
  const t = await getTranslations('invitation.errors');
  const { code, retryAfterSeconds = DEFAULT_RETRY_SECONDS } = toFailure(err);
  switch (code) {
    case 'invitation_unavailable':
      return { unavailable: true };
    case 'authentication_required':
    case 'invalid_credentials':
      return { choice, name, error: t(REFUSED_PROOF[choice]) };
    case 'validation_error':
      return { choice, name, error: t(INVALID_BODY[choice]) };
    case 'rate_limited':
      return { choice, name, error: t('rate_limited', { seconds: retryAfterSeconds }) };
    default:
      return { choice, name, error: t('unavailable') };
  }
}
