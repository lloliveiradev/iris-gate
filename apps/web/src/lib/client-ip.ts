import { env } from './env';

const FORWARDED_FOR = 'X-Forwarded-For';

/**
 * Header that tells the API which client made the request, so its rate limits
 * count that client and not this server.
 *
 * Next fills `X-Forwarded-For` only when it is absent, so without an edge proxy
 * the browser controls the value. It is forwarded only when the deployment says
 * that a proxy maintains it (`IRIS_TRUST_FORWARDED_FOR=true`).
 */
export function forwardedForHeader(incoming: Headers): Record<string, string> {
  if (!env.trustForwardedFor) return {};
  const value = incoming.get(FORWARDED_FOR);
  return value ? { [FORWARDED_FOR]: value } : {};
}
