'use server';

import { redirect, unstable_rethrow } from 'next/navigation';
import { getLocale, getTranslations } from 'next-intl/server';
import { publicClient } from '@/lib/api-client';
import { DEFAULT_RETRY_SECONDS, toFailure } from '@/lib/auth/api-outcome';

export type SignUpField = 'name' | 'email' | 'password' | 'legal_name' | 'document';
type SignUpErrors = Partial<Record<SignUpField | 'form', string>>;

/** Never carries the password. The other values fill the form again after a failure. */
export interface SignUpFormState {
  values?: Record<Exclude<SignUpField, 'password'>, string>;
  errors?: SignUpErrors;
}

// Limits of `SignUpRequest` in libs/contracts/http/identity.openapi.yaml.
const NAME_MAX_LENGTH = 120;
const PASSWORD_MIN_LENGTH = 12;
const PASSWORD_MAX_LENGTH = 128;
const DOCUMENT_PATTERN = /^[0-9]{14}$/;

/** What a CNPJ mask adds: `12.345.678/0001-00`. Anything else that is not a digit is a mistake. */
const DOCUMENT_MASK = /[\s./-]/g;

export async function signUpAction(
  _prev: SignUpFormState,
  formData: FormData,
): Promise<SignUpFormState> {
  const values = {
    name: textField(formData, 'name'),
    email: textField(formData, 'email'),
    legal_name: textField(formData, 'legal_name'),
    document: textField(formData, 'document'),
  };
  const password = String(formData.get('password') ?? '');
  const input = { ...values, password, document: values.document.replace(DOCUMENT_MASK, '') };

  const invalid = invalidFields(input);
  if (invalid.length > 0) {
    const t = await getTranslations('signup.errors');
    return { values, errors: Object.fromEntries(invalid.map((field) => [field, t(field)])) };
  }

  try {
    await (await publicClient()).signUp(input);
  } catch (err) {
    unstable_rethrow(err);
    return { values, errors: await describeFailure(err) };
  }

  // Neither the URL nor the page names the address.
  redirect(`/${await getLocale()}/signup/check-email`);
}

function textField(formData: FormData, name: SignUpField): string {
  return String(formData.get(name) ?? '').trim();
}

function invalidFields(input: Record<SignUpField, string>): SignUpField[] {
  const valid: Record<SignUpField, boolean> = {
    name: hasLength(input.name, 1, NAME_MAX_LENGTH),
    email: input.email !== '',
    password: hasLength(input.password, PASSWORD_MIN_LENGTH, PASSWORD_MAX_LENGTH),
    legal_name: hasLength(input.legal_name, 1, NAME_MAX_LENGTH),
    document: DOCUMENT_PATTERN.test(input.document),
  };
  return (Object.keys(valid) as SignUpField[]).filter((field) => !valid[field]);
}

/** Counts code points, as the API does. */
function hasLength(value: string, min: number, max: number): boolean {
  const { length } = [...value];
  return length >= min && length <= max;
}

async function describeFailure(err: unknown): Promise<SignUpErrors> {
  const t = await getTranslations('signup.errors');
  const { code, retryAfterSeconds = DEFAULT_RETRY_SECONDS } = toFailure(err);
  switch (code) {
    case 'email_already_exists':
      return { email: t('email_already_exists') };
    case 'document_already_exists':
      return { document: t('document_already_exists') };
    case 'validation_error':
      return { form: t('invalid') };
    case 'rate_limited':
      return { form: t('rate_limited', { seconds: retryAfterSeconds }) };
    default:
      return { form: t('unavailable') };
  }
}
