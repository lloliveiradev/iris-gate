import type { Identity, Payments } from '@iris-gate/contracts';

export type Merchant = Identity.Merchant;
export type MerchantStatus = Identity.MerchantStatus;
export type CurrentPrincipal = Identity.CurrentPrincipal;
export type Principal = Identity.Principal;
export type PrincipalType = Identity.PrincipalType;
export type Permission = Identity.Permission;

export type TokenAudience = Identity.TokenAudience;
export type AccessToken = Identity.AccessToken;
export type TokenPair = Identity.TokenPair;
export type SignUpRequest = Identity.SignUpRequest;
export type SignUpResponse = Identity.SignUpResponse;
export type VerifyEmailRequest = Identity.VerifyEmailRequest;
export type ResendVerificationRequest = Identity.ResendVerificationRequest;
export type LoginRequest = Identity.LoginRequest;
export type RefreshRequest = Identity.RefreshRequest;
export type PasswordResetRequest = Identity.PasswordResetRequest;
export type PasswordResetConfirmRequest = Identity.PasswordResetConfirmRequest;
export type PasswordChangeRequest = Identity.PasswordChangeRequest;
export type ReauthenticateRequest = Identity.ReauthenticateRequest;
export type SwitchMerchantRequest = Identity.SwitchMerchantRequest;

export type MemberRole = Identity.MemberRole;
export type AssignableMemberRole = Identity.AssignableMemberRole;
export type Member = Identity.Member;
export type MemberList = Identity.MemberList;
export type ChangeMemberRoleRequest = Identity.ChangeMemberRoleRequest;

export type Invitation = Identity.Invitation;
export type InvitationList = Identity.InvitationList;
export type CreateInvitationRequest = Identity.CreateInvitationRequest;
export type AcceptInvitationRequest = Identity.AcceptInvitationRequest;

export type ApiKeyKind = Identity.ApiKeyKind;
export type ApiKeyStatus = Identity.ApiKeyStatus;
export type ApiKey = Identity.ApiKey;
export type ApiKeyList = Identity.ApiKeyList;
export type IssuedApiKey = Identity.IssuedApiKey;
export type CreateApiKeyRequest = Identity.CreateApiKeyRequest;
export type RollApiKeyRequest = Identity.RollApiKeyRequest;

export type ActorType = Identity.ActorType;
export type AuditEvent = Identity.AuditEvent;
export type AuditEventPage = Identity.AuditEventPage;
export type ListAuditEventsQuery = Identity.ListAuditEventsQuery;

export type MerchantPage = Identity.MerchantPage;
export type ListPlatformMerchantsQuery = Identity.ListPlatformMerchantsQuery;
export type CreatePlatformMerchantRequest = Identity.CreatePlatformMerchantRequest;
export type SuspendMerchantRequest = Identity.SuspendMerchantRequest;

export type Money = Payments.Money;
export type CreatePaymentIntentRequest = Payments.CreatePaymentIntentRequest;
export type PaymentIntent = Payments.PaymentIntent;
export type PaymentIntentStatus = Payments.PaymentIntentStatus;

export type Problem = Identity.Problem | Payments.Problem;
