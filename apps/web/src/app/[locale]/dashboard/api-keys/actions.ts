'use server';

import { refresh } from 'next/cache';
import type { ActionResult } from '@/lib/auth/api-outcome';
import { runMerchantAction } from '@/lib/auth/merchant-action';

/** Revokes a key for good. The API answers a repeated revoke with the same success. */
export async function revokeKeyAction(
  expectedMerchantId: string,
  keyId: string,
): Promise<ActionResult> {
  return runMerchantAction(expectedMerchantId, async (client) => {
    await client.revokeApiKey(keyId);
    refresh();
    return undefined;
  });
}
