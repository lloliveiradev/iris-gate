import { IrisApiError } from './errors';
import type {
  AcceptInvitationRequest,
  AccessToken,
  ApiKey,
  ApiKeyList,
  AuditEventPage,
  ChangeMemberRoleRequest,
  CreateApiKeyRequest,
  CreateInvitationRequest,
  CreatePaymentIntentRequest,
  CreatePlatformMerchantRequest,
  CurrentPrincipal,
  Invitation,
  InvitationList,
  IssuedApiKey,
  ListAuditEventsQuery,
  ListPlatformMerchantsQuery,
  LoginRequest,
  Member,
  MemberList,
  Merchant,
  MerchantPage,
  PasswordChangeRequest,
  PasswordResetConfirmRequest,
  PasswordResetRequest,
  PaymentIntent,
  ReauthenticateRequest,
  RefreshRequest,
  ResendVerificationRequest,
  RollApiKeyRequest,
  SignUpRequest,
  SignUpResponse,
  SuspendMerchantRequest,
  SwitchMerchantRequest,
  TokenPair,
  VerifyEmailRequest,
} from './types';

export interface IrisClientOptions {
  baseUrl: string;
  /** Access JWT of a signed-in user. Takes precedence over `apiKey`. */
  accessToken?: string;
  apiKey?: string;
  /** Headers added to every request. */
  headers?: Record<string, string>;
  fetch?: typeof fetch;
}

interface RequestOptions {
  body?: unknown;
  query?: Record<string, string | number | undefined>;
  headers?: Record<string, string>;
  /** Public route: the credential of the client is not sent. */
  anonymous?: boolean;
}

export class IrisClient {
  private readonly baseUrl: string;
  private readonly credential?: string;
  private readonly headers: Record<string, string>;
  private readonly fetchImpl: typeof fetch;

  constructor(opts: IrisClientOptions) {
    this.baseUrl = opts.baseUrl.replace(/\/$/, '');
    this.credential = opts.accessToken ?? opts.apiKey;
    this.headers = opts.headers ?? {};
    this.fetchImpl = opts.fetch ?? fetch;
  }

  withApiKey(apiKey: string): IrisClient {
    return new IrisClient({
      baseUrl: this.baseUrl,
      apiKey,
      headers: this.headers,
      fetch: this.fetchImpl,
    });
  }

  withAccessToken(accessToken: string): IrisClient {
    return new IrisClient({
      baseUrl: this.baseUrl,
      accessToken,
      headers: this.headers,
      fetch: this.fetchImpl,
    });
  }

  async me(): Promise<CurrentPrincipal> {
    return this.request<CurrentPrincipal>('GET', '/v1/me');
  }

  async signUp(input: SignUpRequest): Promise<SignUpResponse> {
    return this.request<SignUpResponse>('POST', '/v1/auth/signup', {
      body: input,
      anonymous: true,
    });
  }

  async verifyEmail(input: VerifyEmailRequest): Promise<void> {
    await this.request('POST', '/v1/auth/verify-email', { body: input, anonymous: true });
  }

  async resendVerification(input: ResendVerificationRequest): Promise<void> {
    await this.request('POST', '/v1/auth/resend-verification', { body: input, anonymous: true });
  }

  async login(input: LoginRequest): Promise<TokenPair> {
    return this.request<TokenPair>('POST', '/v1/auth/login', { body: input, anonymous: true });
  }

  async refresh(input: RefreshRequest): Promise<TokenPair> {
    return this.request<TokenPair>('POST', '/v1/auth/refresh', { body: input, anonymous: true });
  }

  async logout(): Promise<void> {
    await this.request('POST', '/v1/auth/logout');
  }

  async requestPasswordReset(input: PasswordResetRequest): Promise<void> {
    await this.request('POST', '/v1/auth/password-reset', { body: input, anonymous: true });
  }

  async confirmPasswordReset(input: PasswordResetConfirmRequest): Promise<void> {
    await this.request('POST', '/v1/auth/password-reset/confirm', { body: input, anonymous: true });
  }

  async changePassword(input: PasswordChangeRequest): Promise<void> {
    await this.request('POST', '/v1/auth/password-change', { body: input });
  }

  async reauthenticate(input: ReauthenticateRequest): Promise<AccessToken> {
    return this.request<AccessToken>('POST', '/v1/auth/reauthenticate', { body: input });
  }

  async switchMerchant(input: SwitchMerchantRequest): Promise<TokenPair> {
    return this.request<TokenPair>('POST', '/v1/auth/switch-merchant', { body: input });
  }

  async listMembers(): Promise<MemberList> {
    return this.request<MemberList>('GET', '/v1/members');
  }

  async changeMemberRole(userId: string, input: ChangeMemberRoleRequest): Promise<Member> {
    return this.request<Member>('PATCH', `/v1/members/${encodeURIComponent(userId)}`, {
      body: input,
    });
  }

  async removeMember(userId: string): Promise<void> {
    await this.request('DELETE', `/v1/members/${encodeURIComponent(userId)}`);
  }

  async listInvitations(): Promise<InvitationList> {
    return this.request<InvitationList>('GET', '/v1/invitations');
  }

  async createInvitation(input: CreateInvitationRequest): Promise<Invitation> {
    return this.request<Invitation>('POST', '/v1/invitations', { body: input });
  }

  async revokeInvitation(id: string): Promise<Invitation> {
    return this.request<Invitation>('POST', `/v1/invitations/${encodeURIComponent(id)}/revoke`);
  }

  /** Sends the credential when there is one: an existing account may prove itself with it. */
  async acceptInvitation(token: string, input: AcceptInvitationRequest): Promise<TokenPair> {
    return this.request<TokenPair>('POST', `/v1/invitations/${encodeURIComponent(token)}/accept`, {
      body: input,
    });
  }

  async listApiKeys(): Promise<ApiKeyList> {
    return this.request<ApiKeyList>('GET', '/v1/api-keys');
  }

  async createApiKey(input: CreateApiKeyRequest): Promise<IssuedApiKey> {
    return this.request<IssuedApiKey>('POST', '/v1/api-keys', { body: input });
  }

  async rollApiKey(id: string, input?: RollApiKeyRequest): Promise<IssuedApiKey> {
    return this.request<IssuedApiKey>('POST', `/v1/api-keys/${encodeURIComponent(id)}/roll`, {
      body: input,
    });
  }

  async revokeApiKey(id: string): Promise<ApiKey> {
    return this.request<ApiKey>('POST', `/v1/api-keys/${encodeURIComponent(id)}/revoke`);
  }

  async listAuditEvents(query?: ListAuditEventsQuery): Promise<AuditEventPage> {
    return this.request<AuditEventPage>('GET', '/v1/audit-events', { query });
  }

  async listPlatformMerchants(query?: ListPlatformMerchantsQuery): Promise<MerchantPage> {
    return this.request<MerchantPage>('GET', '/v1/platform/merchants', { query });
  }

  async createPlatformMerchant(input: CreatePlatformMerchantRequest): Promise<Merchant> {
    return this.request<Merchant>('POST', '/v1/platform/merchants', { body: input });
  }

  async approveMerchant(id: string): Promise<Merchant> {
    return this.request<Merchant>(
      'POST',
      `/v1/platform/merchants/${encodeURIComponent(id)}/approve`,
    );
  }

  async suspendMerchant(id: string, input?: SuspendMerchantRequest): Promise<Merchant> {
    return this.request<Merchant>(
      'POST',
      `/v1/platform/merchants/${encodeURIComponent(id)}/suspend`,
      { body: input },
    );
  }

  async reactivateMerchant(id: string): Promise<Merchant> {
    return this.request<Merchant>(
      'POST',
      `/v1/platform/merchants/${encodeURIComponent(id)}/reactivate`,
    );
  }

  async createPaymentIntent(
    input: CreatePaymentIntentRequest,
    idempotencyKey: string,
  ): Promise<PaymentIntent> {
    return this.request<PaymentIntent>('POST', '/v1/payment-intents', {
      body: input,
      headers: { 'Idempotency-Key': idempotencyKey },
    });
  }

  async authorizePaymentIntent(id: string): Promise<PaymentIntent> {
    return this.request<PaymentIntent>(
      'POST',
      `/v1/payment-intents/${encodeURIComponent(id)}/authorize`,
    );
  }

  async capturePaymentIntent(id: string): Promise<PaymentIntent> {
    return this.request<PaymentIntent>(
      'POST',
      `/v1/payment-intents/${encodeURIComponent(id)}/capture`,
    );
  }

  async getPaymentIntent(id: string): Promise<PaymentIntent> {
    return this.request<PaymentIntent>('GET', `/v1/payment-intents/${encodeURIComponent(id)}`);
  }

  async listPaymentIntents(): Promise<PaymentIntent[]> {
    return this.request<PaymentIntent[]>('GET', '/v1/payment-intents');
  }

  private async request<T>(
    method: string,
    path: string,
    { body, query, headers: extraHeaders, anonymous = false }: RequestOptions = {},
  ): Promise<T> {
    const headers: Record<string, string> = {
      ...this.headers,
      Accept: 'application/json',
      ...extraHeaders,
    };
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    if (this.credential && !anonymous) headers.Authorization = `Bearer ${this.credential}`;

    const res = await this.fetchImpl(`${this.baseUrl}${path}${toQueryString(query)}`, {
      method,
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined,
      cache: 'no-store',
    });

    if (!res.ok) {
      throw await IrisApiError.fromResponse(res);
    }

    if (res.status === 204) return undefined as T;
    const ct = res.headers.get('content-type') ?? '';
    if (!ct.includes('application/json')) return undefined as T;
    // A 202 has no content in the contract, but a proxy may still label it as JSON.
    const text = await res.text();
    return (text ? JSON.parse(text) : undefined) as T;
  }
}

function toQueryString(query: RequestOptions['query'] = {}): string {
  const params = new URLSearchParams();
  for (const [name, value] of Object.entries(query)) {
    if (value !== undefined) params.set(name, String(value));
  }
  const encoded = params.toString();
  return encoded ? `?${encoded}` : '';
}
