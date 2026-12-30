import 'server-only';
import { headers } from 'next/headers';
import { IrisClient } from '@iris-gate/sdk-web';
import { forwardedForHeader } from './client-ip';
import { env } from './env';
import { getSession } from './session';

export async function publicClient(): Promise<IrisClient> {
  return new IrisClient({
    baseUrl: env.apiBaseUrl,
    headers: forwardedForHeader(await headers()),
  });
}

export async function authenticatedClient(): Promise<IrisClient> {
  const session = await getSession();
  if (!session.apiKey) {
    throw new Error('unauthenticated');
  }
  return new IrisClient({ baseUrl: env.apiBaseUrl, apiKey: session.apiKey });
}
