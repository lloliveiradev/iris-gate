import 'server-only';
import type { IrisClient } from '@iris-gate/sdk-web';
import { authenticatedSessionClient } from '../api-client';
import { toFailure, type ActionResult } from './api-outcome';
import { settleAccessFailure } from './current-user';

/** Code of an action refused here because the user switched merchants after the page was rendered. */
const ACTIVE_MERCHANT_CHANGED = 'active_merchant_changed';

/**
 * Runs a mutation against the merchant the page was rendered for. Tabs share the session cookie, so
 * after a switch in one tab the others would write to the wrong merchant. It does not check
 * permissions: the API does. It redirects to login when the session has ended.
 */
export async function runMerchantAction<T>(
  expectedMerchantId: string,
  run: (client: IrisClient) => Promise<T>,
): Promise<ActionResult<T>> {
  try {
    const { client, session } = await authenticatedSessionClient();
    if (session.merchantId !== expectedMerchantId) {
      return { ok: false, code: ACTIVE_MERCHANT_CHANGED };
    }
    return { ok: true, data: await run(client) };
  } catch (err) {
    await settleAccessFailure(err);
    return toFailure(err);
  }
}
