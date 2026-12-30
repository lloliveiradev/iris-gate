/** Limits of the `Password` schema in `identity.openapi.yaml`, in characters. */
export const PASSWORD_LENGTH = { min: 12, max: 128 } as const;

/** Wait shown when a 429 comes without `Retry-After`. */
export const DEFAULT_RETRY_SECONDS = 60;
