/** Next.js keeps a digest that is already set, so `error.tsx` can recognize the error by it. */
export const MERCHANT_SUSPENDED_DIGEST = 'IRIS_MERCHANT_SUSPENDED';

/** Stops a page of a suspended merchant. The dashboard layout is what shows the screen. */
export class MerchantSuspendedError extends Error {
  readonly digest = MERCHANT_SUSPENDED_DIGEST;

  constructor() {
    super('the active merchant is suspended');
    this.name = 'MerchantSuspendedError';
  }
}
