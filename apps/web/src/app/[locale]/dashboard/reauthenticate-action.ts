'use server';

import { authenticatedSessionClient } from '@/lib/api-client';
import { toFailure, type ActionResult } from '@/lib/auth/api-outcome';
import { settleAccessFailure } from '@/lib/auth/current-user';
import { isTokenPair, withAccessToken } from '@/lib/auth/token-session';
import { writeDashboardSession } from '@/lib/session';

/**
 * Confirms the password of the signed-in user and stores the fresh access token. The API returns no
 * new refresh token, so the session keeps its own. A wrong password leaves the session as it was.
 */
export async function reauthenticateAction(password: string): Promise<ActionResult> {
  try {
    const { client, session } = await authenticatedSessionClient();
    const token = await client.reauthenticate({ password });
    // A malformed answer must not replace a session that still works.
    if (!isTokenPair({ ...token, refresh_token: session.refreshToken })) {
      throw new Error('the reauthenticate answer has no usable access token');
    }
    await writeDashboardSession(withAccessToken(session, token, Date.now()));
    return { ok: true, data: undefined };
  } catch (err) {
    await settleAccessFailure(err);
    return toFailure(err);
  }
}
