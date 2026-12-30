// Re-exports of the types generated from the OpenAPI specs.
// Do not edit `generated/`. Run `make gen-contracts` at the root after changing `http/*.openapi.yaml`.

import type * as IdentityRaw from './generated/ts/identity.js';
import type * as PaymentsRaw from './generated/ts/payments.js';
import type * as FraudInternalRaw from './generated/ts/fraud-internal.js';

export namespace Identity {
  type Schemas = IdentityRaw.components['schemas'];
  type Operations = IdentityRaw.operations;

  export type Merchant = Schemas['Merchant'];
  export type MerchantStatus = Schemas['MerchantStatus'];
  export type CurrentPrincipal = Schemas['CurrentPrincipal'];
  export type Principal = Schemas['Principal'];
  export type PrincipalType = Schemas['PrincipalType'];
  export type Permission = Schemas['Permission'];
  export type Problem = Schemas['Problem'];

  export type TokenAudience = Schemas['TokenAudience'];
  export type AccessToken = Schemas['AccessToken'];
  export type TokenPair = Schemas['TokenPair'];
  export type SignUpRequest = Schemas['SignUpRequest'];
  export type SignUpResponse = Schemas['SignUpResponse'];
  export type VerifyEmailRequest = Schemas['TokenRequest'];
  export type ResendVerificationRequest = Schemas['ResendVerificationRequest'];
  export type LoginRequest = Schemas['LoginRequest'];
  export type RefreshRequest = Schemas['RefreshRequest'];
  export type PasswordResetRequest = Schemas['PasswordResetRequest'];
  export type PasswordResetConfirmRequest = Schemas['PasswordResetConfirmRequest'];
  export type PasswordChangeRequest = Schemas['PasswordChangeRequest'];
  export type ReauthenticateRequest = Schemas['ReauthenticateRequest'];
  export type SwitchMerchantRequest = Schemas['SwitchMerchantRequest'];

  export type MemberRole = Schemas['MemberRole'];
  export type AssignableMemberRole = Schemas['AssignableMemberRole'];
  export type Member = Schemas['Member'];
  export type MemberList = Schemas['MemberList'];
  export type ChangeMemberRoleRequest = Schemas['ChangeMemberRoleRequest'];

  export type Invitation = Schemas['Invitation'];
  export type InvitationList = Schemas['InvitationList'];
  export type CreateInvitationRequest = Schemas['CreateInvitationRequest'];
  export type AcceptInvitationRequest = Schemas['AcceptInvitationRequest'];

  export type ApiKeyKind = Schemas['ApiKeyKind'];
  export type ApiKeyStatus = Schemas['ApiKeyStatus'];
  export type ApiKey = Schemas['ApiKey'];
  export type ApiKeyList = Schemas['ApiKeyList'];
  export type IssuedApiKey = Schemas['IssuedApiKey'];
  export type CreateApiKeyRequest = Schemas['CreateApiKeyRequest'];
  export type RollApiKeyRequest = Schemas['RollApiKeyRequest'];

  export type ActorType = Schemas['ActorType'];
  export type AuditEvent = Schemas['AuditEvent'];
  export type AuditEventPage = Schemas['AuditEventPage'];
  export type ListAuditEventsQuery = NonNullable<
    Operations['listAuditEvents']['parameters']['query']
  >;

  export type MerchantPage = Schemas['MerchantPage'];
  export type ListPlatformMerchantsQuery = NonNullable<
    Operations['listPlatformMerchants']['parameters']['query']
  >;
  export type CreatePlatformMerchantRequest = Schemas['CreatePlatformMerchantRequest'];
  export type SuspendMerchantRequest = Schemas['SuspendMerchantRequest'];

  export type Paths = IdentityRaw.paths;
}

export namespace Payments {
  type Schemas = PaymentsRaw.components['schemas'];

  export type Money = Schemas['Money'];
  export type CreatePaymentIntentRequest = Schemas['CreatePaymentIntentRequest'];
  export type PaymentIntent = Schemas['PaymentIntent'];
  export type PaymentIntentStatus = Schemas['PaymentIntentStatus'];
  export type Problem = Schemas['Problem'];

  export type Paths = PaymentsRaw.paths;
}

export namespace FraudInternal {
  type Schemas = FraudInternalRaw.components['schemas'];

  export type RiskAssessmentRequest = Schemas['RiskAssessmentRequest'];
  export type RiskAssessmentResponse = Schemas['RiskAssessmentResponse'];
  export type RiskReason = Schemas['RiskReason'];
  export type RiskReasonCode = Schemas['RiskReasonCode'];
  export type RiskDecision = Schemas['RiskDecision'];
  export type Problem = Schemas['Problem'];

  export type Paths = FraudInternalRaw.paths;
}
