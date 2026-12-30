import { describe, expect, it, vi } from 'vitest';
import { IrisClient, type IrisClientOptions } from './client';
import { IrisApiError } from './errors';

const BASE_URL = 'http://api.test';
const FAKE_ACCESS_TOKEN = 'fake-access-token';
const FAKE_API_KEY = 'fake-api-key';
const FAKE_REFRESH_TOKEN = 'fake-refresh-token';
const FAKE_EMAIL_TOKEN = 'fake-email-token';
const FAKE_PASSWORD = 'fake-password';
const FAKE_NEW_PASSWORD = 'fake-new-password';
const FAKE_CARD_TOKEN = 'fake-card-token';
const FAKE_IDEMPOTENCY_KEY = 'fake-idempotency-key';
const EMAIL = 'ana@example.com';
const DOCUMENT = '00000000000000';
const MERCHANT_ID = '00000000-0000-4000-8000-000000000001';

// Every reserved character here would change the route if it reached the URL raw.
const UNSAFE_ID = 'a/b?c#d e%';
const ENCODED_ID = 'a%2Fb%3Fc%23d%20e%25';

interface SentRequest {
  url: string;
  method: string | undefined;
  headers: Headers;
  body: unknown;
}

function jsonResponse(body: unknown, init: ResponseInit = {}): Response {
  return new Response(JSON.stringify(body), {
    ...init,
    headers: { 'Content-Type': 'application/json', ...init.headers },
  });
}

function clientAnswering(response: () => Response, options: Partial<IrisClientOptions> = {}) {
  const sent: SentRequest[] = [];
  const fetchStub = vi.fn<typeof fetch>(async (input, init) => {
    sent.push({
      url: String(input),
      method: init?.method,
      headers: new Headers(init?.headers),
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body,
    });
    return response();
  });
  return { client: new IrisClient({ baseUrl: BASE_URL, fetch: fetchStub, ...options }), sent };
}

interface Operation {
  name: keyof IrisClient;
  call: (client: IrisClient) => Promise<unknown>;
  method: 'GET' | 'POST' | 'PATCH' | 'DELETE';
  path: string;
  body?: unknown;
  /** The contract declares `security: []`, so a configured credential must not be sent. */
  anonymous?: true;
}

const signUpInput = {
  name: 'Ana',
  email: EMAIL,
  password: FAKE_PASSWORD,
  legal_name: 'Acme',
  document: DOCUMENT,
};
const loginInput = {
  email: EMAIL,
  password: FAKE_PASSWORD,
  audience: 'iris-dashboard',
  merchant_id: MERCHANT_ID,
} as const;
const passwordChangeInput = { current_password: FAKE_PASSWORD, new_password: FAKE_NEW_PASSWORD };
const resetConfirmInput = { token: FAKE_EMAIL_TOKEN, new_password: FAKE_NEW_PASSWORD };
const invitationInput = { email: EMAIL, role: 'developer' } as const;
const acceptInput = { name: 'Ana', password: FAKE_PASSWORD };
const apiKeyInput = { kind: 'restricted', name: 'CI', scopes: ['payments.read'] } as const;
const merchantInput = { legal_name: 'Acme', document: DOCUMENT, owner_email: EMAIL };
const paymentInput = {
  amount: { amount_cents: 100, currency: 'BRL' },
  card_token: FAKE_CARD_TOKEN,
};

const operations: Operation[] = [
  { name: 'me', call: (c) => c.me(), method: 'GET', path: '/v1/me' },
  {
    name: 'signUp',
    call: (c) => c.signUp(signUpInput),
    method: 'POST',
    path: '/v1/auth/signup',
    body: signUpInput,
    anonymous: true,
  },
  {
    name: 'verifyEmail',
    call: (c) => c.verifyEmail({ token: FAKE_EMAIL_TOKEN }),
    method: 'POST',
    path: '/v1/auth/verify-email',
    body: { token: FAKE_EMAIL_TOKEN },
    anonymous: true,
  },
  {
    name: 'resendVerification',
    call: (c) => c.resendVerification({ email: EMAIL }),
    method: 'POST',
    path: '/v1/auth/resend-verification',
    body: { email: EMAIL },
    anonymous: true,
  },
  {
    name: 'login',
    call: (c) => c.login(loginInput),
    method: 'POST',
    path: '/v1/auth/login',
    body: loginInput,
    anonymous: true,
  },
  {
    name: 'refresh',
    call: (c) => c.refresh({ refresh_token: FAKE_REFRESH_TOKEN }),
    method: 'POST',
    path: '/v1/auth/refresh',
    body: { refresh_token: FAKE_REFRESH_TOKEN },
    anonymous: true,
  },
  { name: 'logout', call: (c) => c.logout(), method: 'POST', path: '/v1/auth/logout' },
  {
    name: 'requestPasswordReset',
    call: (c) => c.requestPasswordReset({ email: EMAIL }),
    method: 'POST',
    path: '/v1/auth/password-reset',
    body: { email: EMAIL },
    anonymous: true,
  },
  {
    name: 'confirmPasswordReset',
    call: (c) => c.confirmPasswordReset(resetConfirmInput),
    method: 'POST',
    path: '/v1/auth/password-reset/confirm',
    body: resetConfirmInput,
    anonymous: true,
  },
  {
    name: 'changePassword',
    call: (c) => c.changePassword(passwordChangeInput),
    method: 'POST',
    path: '/v1/auth/password-change',
    body: passwordChangeInput,
  },
  {
    name: 'reauthenticate',
    call: (c) => c.reauthenticate({ password: FAKE_PASSWORD }),
    method: 'POST',
    path: '/v1/auth/reauthenticate',
    body: { password: FAKE_PASSWORD },
  },
  {
    name: 'switchMerchant',
    call: (c) => c.switchMerchant({ target_merchant_id: MERCHANT_ID }),
    method: 'POST',
    path: '/v1/auth/switch-merchant',
    body: { target_merchant_id: MERCHANT_ID },
  },
  { name: 'listMembers', call: (c) => c.listMembers(), method: 'GET', path: '/v1/members' },
  {
    name: 'changeMemberRole',
    call: (c) => c.changeMemberRole(UNSAFE_ID, { role: 'viewer' }),
    method: 'PATCH',
    path: `/v1/members/${ENCODED_ID}`,
    body: { role: 'viewer' },
  },
  {
    name: 'removeMember',
    call: (c) => c.removeMember(UNSAFE_ID),
    method: 'DELETE',
    path: `/v1/members/${ENCODED_ID}`,
  },
  {
    name: 'listInvitations',
    call: (c) => c.listInvitations(),
    method: 'GET',
    path: '/v1/invitations',
  },
  {
    name: 'createInvitation',
    call: (c) => c.createInvitation(invitationInput),
    method: 'POST',
    path: '/v1/invitations',
    body: invitationInput,
  },
  {
    name: 'revokeInvitation',
    call: (c) => c.revokeInvitation(UNSAFE_ID),
    method: 'POST',
    path: `/v1/invitations/${ENCODED_ID}/revoke`,
  },
  {
    name: 'acceptInvitation',
    call: (c) => c.acceptInvitation(UNSAFE_ID, acceptInput),
    method: 'POST',
    path: `/v1/invitations/${ENCODED_ID}/accept`,
    body: acceptInput,
  },
  { name: 'listApiKeys', call: (c) => c.listApiKeys(), method: 'GET', path: '/v1/api-keys' },
  {
    name: 'createApiKey',
    call: (c) => c.createApiKey({ ...apiKeyInput, scopes: [...apiKeyInput.scopes] }),
    method: 'POST',
    path: '/v1/api-keys',
    body: apiKeyInput,
  },
  {
    name: 'rollApiKey',
    call: (c) => c.rollApiKey(UNSAFE_ID, { overlap_seconds: 0 }),
    method: 'POST',
    path: `/v1/api-keys/${ENCODED_ID}/roll`,
    body: { overlap_seconds: 0 },
  },
  {
    name: 'rollApiKey',
    call: (c) => c.rollApiKey(UNSAFE_ID),
    method: 'POST',
    path: `/v1/api-keys/${ENCODED_ID}/roll`,
  },
  {
    name: 'revokeApiKey',
    call: (c) => c.revokeApiKey(UNSAFE_ID),
    method: 'POST',
    path: `/v1/api-keys/${ENCODED_ID}/revoke`,
  },
  {
    name: 'listAuditEvents',
    call: (c) => c.listAuditEvents(),
    method: 'GET',
    path: '/v1/audit-events',
  },
  {
    name: 'listAuditEvents',
    call: (c) => c.listAuditEvents({ action: 'api_key.created', cursor: 'a&b=c', limit: 50 }),
    method: 'GET',
    path: '/v1/audit-events?action=api_key.created&cursor=a%26b%3Dc&limit=50',
  },
  {
    name: 'listPlatformMerchants',
    call: (c) => c.listPlatformMerchants({ status: 'pending', q: 'Acme & Co', cursor: undefined }),
    method: 'GET',
    path: '/v1/platform/merchants?status=pending&q=Acme+%26+Co',
  },
  {
    name: 'createPlatformMerchant',
    call: (c) => c.createPlatformMerchant(merchantInput),
    method: 'POST',
    path: '/v1/platform/merchants',
    body: merchantInput,
  },
  {
    name: 'approveMerchant',
    call: (c) => c.approveMerchant(UNSAFE_ID),
    method: 'POST',
    path: `/v1/platform/merchants/${ENCODED_ID}/approve`,
  },
  {
    name: 'suspendMerchant',
    call: (c) => c.suspendMerchant(UNSAFE_ID, { reason: 'chargebacks' }),
    method: 'POST',
    path: `/v1/platform/merchants/${ENCODED_ID}/suspend`,
    body: { reason: 'chargebacks' },
  },
  {
    name: 'suspendMerchant',
    call: (c) => c.suspendMerchant(UNSAFE_ID),
    method: 'POST',
    path: `/v1/platform/merchants/${ENCODED_ID}/suspend`,
  },
  {
    name: 'reactivateMerchant',
    call: (c) => c.reactivateMerchant(UNSAFE_ID),
    method: 'POST',
    path: `/v1/platform/merchants/${ENCODED_ID}/reactivate`,
  },
  {
    name: 'createPaymentIntent',
    call: (c) => c.createPaymentIntent(paymentInput, FAKE_IDEMPOTENCY_KEY),
    method: 'POST',
    path: '/v1/payment-intents',
    body: paymentInput,
  },
  {
    name: 'authorizePaymentIntent',
    call: (c) => c.authorizePaymentIntent(UNSAFE_ID),
    method: 'POST',
    path: `/v1/payment-intents/${ENCODED_ID}/authorize`,
  },
  {
    name: 'capturePaymentIntent',
    call: (c) => c.capturePaymentIntent(UNSAFE_ID),
    method: 'POST',
    path: `/v1/payment-intents/${ENCODED_ID}/capture`,
  },
  {
    name: 'getPaymentIntent',
    call: (c) => c.getPaymentIntent(UNSAFE_ID),
    method: 'GET',
    path: `/v1/payment-intents/${ENCODED_ID}`,
  },
  {
    name: 'listPaymentIntents',
    call: (c) => c.listPaymentIntents(),
    method: 'GET',
    path: '/v1/payment-intents',
  },
];

describe('SDK1: requests', () => {
  it.each(operations)('$name sends $method $path', async ({ call, method, path, body }) => {
    const { client, sent } = clientAnswering(() => jsonResponse({}));

    await call(client);

    expect(sent).toHaveLength(1);
    expect(sent[0]).toMatchObject({ url: `${BASE_URL}${path}`, method });
    expect(sent[0]?.body).toEqual(body);
    expect(sent[0]?.headers.get('Content-Type')).toBe(body ? 'application/json' : null);
  });

  it('covers every operation of the client', () => {
    const notOperations = ['constructor', 'request', 'withApiKey', 'withAccessToken'];
    const methods = Object.getOwnPropertyNames(IrisClient.prototype).filter(
      (name) => !notOperations.includes(name),
    );

    expect(new Set(operations.map(({ name }) => name))).toEqual(new Set(methods));
  });

  it('returns the JSON body', async () => {
    const members = { data: [] };
    const { client } = clientAnswering(() => jsonResponse(members));

    await expect(client.listMembers()).resolves.toEqual(members);
  });

  it('sends the default headers on every request, also after changing the credential', async () => {
    const headers = { 'X-Forwarded-For': '203.0.113.7' };
    const { client, sent } = clientAnswering(() => jsonResponse({}), { headers });

    await client.me();
    await client.withAccessToken(FAKE_ACCESS_TOKEN).me();
    await client.withApiKey(FAKE_API_KEY).me();

    expect(sent.map((request) => request.headers.get('X-Forwarded-For'))).toEqual([
      '203.0.113.7',
      '203.0.113.7',
      '203.0.113.7',
    ]);
  });
});

describe('SDK2: credential', () => {
  it.each(operations)('$name sends no Authorization without a credential', async ({ call }) => {
    const { client, sent } = clientAnswering(() => jsonResponse({}));

    await call(client);

    expect(sent[0]?.headers.has('Authorization')).toBe(false);
  });

  it.each(operations)(
    '$name sends the access token unless the route is public',
    async ({ call, anonymous }) => {
      const { client, sent } = clientAnswering(() => jsonResponse({}), {
        accessToken: FAKE_ACCESS_TOKEN,
      });

      await call(client);

      expect(sent[0]?.headers.get('Authorization')).toBe(
        anonymous ? null : `Bearer ${FAKE_ACCESS_TOKEN}`,
      );
    },
  );

  it('still accepts an API key', async () => {
    const { client, sent } = clientAnswering(() => jsonResponse({}), { apiKey: FAKE_API_KEY });

    await client.me();

    expect(sent[0]?.headers.get('Authorization')).toBe(`Bearer ${FAKE_API_KEY}`);
  });

  it('replaces the previous credential', async () => {
    const { client, sent } = clientAnswering(() => jsonResponse({}));

    await client.withApiKey(FAKE_API_KEY).withAccessToken(FAKE_ACCESS_TOKEN).me();
    await client.withAccessToken(FAKE_ACCESS_TOKEN).withApiKey(FAKE_API_KEY).me();

    expect(sent.map((request) => request.headers.get('Authorization'))).toEqual([
      `Bearer ${FAKE_ACCESS_TOKEN}`,
      `Bearer ${FAKE_API_KEY}`,
    ]);
  });
});

describe('SDK3: errors', () => {
  async function errorFrom(response: Response): Promise<IrisApiError> {
    const { client } = clientAnswering(() => response);
    const error: unknown = await client.me().catch((err: unknown) => err);
    if (!(error instanceof IrisApiError)) throw new Error('expected an IrisApiError');
    return error;
  }

  function problemResponse(body: unknown, headers: Record<string, string> = {}): Response {
    return jsonResponse(body, {
      status: 429,
      headers: { 'Content-Type': 'application/problem+json', ...headers },
    });
  }

  it('exposes the problem code and the retry delay', async () => {
    const problem = { type: 'about:blank', title: 'Too many', status: 429, code: 'rate_limited' };

    const error = await errorFrom(problemResponse(problem, { 'Retry-After': '30' }));

    expect(error).toMatchObject({ status: 429, code: 'rate_limited', retryAfterSeconds: 30 });
    expect(error.problem).toEqual(problem);
  });

  it.each([
    ['a problem without a code', { title: 'Too many' }],
    ['a code that is not a string', { code: 42 }],
    ['a null body', null],
  ])('leaves code undefined for %s', async (_case, body) => {
    expect((await errorFrom(problemResponse(body))).code).toBeUndefined();
  });

  it('leaves code undefined for a body that is not JSON', async () => {
    const error = await errorFrom(new Response('bad gateway', { status: 502 }));

    expect(error.code).toBeUndefined();
    expect(error.message).toBe('502: bad gateway');
  });

  it.each([
    ['zero', '0', 0],
    ['an empty value', '', undefined],
    ['a word', 'soon', undefined],
    ['a negative number', '-5', undefined],
    ['a fraction', '1.5', undefined],
    ['a number with a unit', '30s', undefined],
    ['an HTTP date', 'Wed, 30 Dec 2026 12:00:00 GMT', undefined],
    ['a number too large to represent', '99999999999999999999', undefined],
  ])('parses Retry-After with %s', async (_case, value, expected) => {
    const error = await errorFrom(problemResponse({}, { 'Retry-After': value }));

    expect(error.retryAfterSeconds).toBe(expected);
  });

  it('leaves retryAfterSeconds undefined without the header', async () => {
    expect((await errorFrom(problemResponse({}))).retryAfterSeconds).toBeUndefined();
  });
});

describe('SDK4: responses without content', () => {
  it('resolves a 204 to undefined', async () => {
    const { client } = clientAnswering(() => new Response(null, { status: 204 }));

    await expect(client.logout()).resolves.toBeUndefined();
  });

  it.each([
    ['no body', () => new Response(null, { status: 202 })],
    [
      'an empty JSON body',
      () => new Response('', { status: 202, headers: { 'Content-Type': 'application/json' } }),
    ],
    ['a JSON body', () => jsonResponse({}, { status: 202 })],
  ])('resolves a 202 with %s to undefined', async (_case, response) => {
    const { client } = clientAnswering(response);

    await expect(client.resendVerification({ email: EMAIL })).resolves.toBeUndefined();
    await expect(client.requestPasswordReset({ email: EMAIL })).resolves.toBeUndefined();
  });
});
