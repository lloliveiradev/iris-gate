import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  apiDown,
  FAKE_EMAIL,
  FAKE_PASSWORD,
  MERCHANT_ID,
  problem,
  stubApi,
  USER_ID,
} from '@/test-support/fakes';
import { redirectOf, startRequest } from '@/test-support/next-request';
import messages from '../../../../messages/en.json';
import { signUpAction } from './actions';

vi.mock('next/headers', () => import('@/test-support/next-request'));
vi.mock('next-intl/server', () => import('@/test-support/next-request'));

const SIGNUP_ROUTE = 'POST /v1/auth/signup';
const CHECK_EMAIL_PATH = '/en/signup/check-email';
const MASKED_DOCUMENT = '12.345.678/0001-00';
const DOCUMENT_DIGITS = '12345678000100';
/** One code point, two UTF-16 units: the API counts code points. */
const ASTRAL_CHARACTER = '😀';

const { errors } = messages.signup;

const VALID_FIELDS = {
  name: 'Ana Souza',
  email: FAKE_EMAIL,
  password: FAKE_PASSWORD,
  legal_name: 'Acme Pagamentos LTDA',
  document: MASKED_DOCUMENT,
};

function submit(fields: Partial<typeof VALID_FIELDS> = {}) {
  const form = new FormData();
  for (const [name, value] of Object.entries({ ...VALID_FIELDS, ...fields })) form.set(name, value);
  return signUpAction({}, form);
}

function created(): Response {
  return Response.json(
    { user_id: USER_ID, merchant_id: MERCHANT_ID, merchant_status: 'pending' },
    { status: 201 },
  );
}

beforeEach(() => {
  startRequest();
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('SGN1 sign-up input', () => {
  it.each([
    ['masked', MASKED_DOCUMENT],
    ['unmasked', DOCUMENT_DIGITS],
    ['spaced', ' 12 345 678 0001 00 '],
  ])('sends 14 digits for a %s document', async (_case, document) => {
    const calls = stubApi({ [SIGNUP_ROUTE]: created });

    await expect(redirectOf(() => submit({ document }))).resolves.toBe(CHECK_EMAIL_PATH);

    expect(calls[0]?.body).toEqual({ ...VALID_FIELDS, document: DOCUMENT_DIGITS });
  });

  it('trims the text fields but not the password', async () => {
    const calls = stubApi({ [SIGNUP_ROUTE]: created });
    const password = ` ${FAKE_PASSWORD} `;

    await redirectOf(() =>
      submit({ name: ' Ana Souza ', legal_name: ' Acme ', email: ` ${FAKE_EMAIL} `, password }),
    );

    expect(calls[0]?.body).toMatchObject({
      name: 'Ana Souza',
      legal_name: 'Acme',
      email: FAKE_EMAIL,
      password,
    });
  });

  it.each([
    ['name', 'a'.repeat(120)],
    ['name', ASTRAL_CHARACTER.repeat(120)],
    ['legal_name', 'a'.repeat(120)],
    ['password', 'a'.repeat(12)],
    ['password', 'a'.repeat(128)],
  ])('accepts %s at its limit', async (field, value) => {
    stubApi({ [SIGNUP_ROUTE]: created });

    await expect(redirectOf(() => submit({ [field]: value }))).resolves.toBe(CHECK_EMAIL_PATH);
  });

  it.each([
    ['name', '   ', errors.name],
    ['name', 'a'.repeat(121), errors.name],
    ['email', ' ', errors.email],
    ['legal_name', '', errors.legal_name],
    ['legal_name', 'a'.repeat(121), errors.legal_name],
    ['password', 'a'.repeat(11), errors.password],
    ['password', 'a'.repeat(129), errors.password],
    ['password', ASTRAL_CHARACTER.repeat(11), errors.password],
    ['document', '1234567800010', errors.document],
    ['document', '123456780001000', errors.document],
    ['document', `${DOCUMENT_DIGITS}x`, errors.document],
  ])('refuses %s=%j without calling the API', async (field, value, message) => {
    const calls = stubApi({});

    const state = await submit({ [field]: value });

    expect(state.errors).toEqual({ [field]: message });
    expect(calls).toHaveLength(0);
  });

  it('reports every invalid field at once', async () => {
    stubApi({});

    const state = await submit({ name: '', document: '1' });

    expect(state.errors).toEqual({ name: errors.name, document: errors.document });
  });
});

describe('SGN2 refused sign-up', () => {
  it.each([
    [
      'taken email',
      () => problem(409, 'email_already_exists'),
      { email: errors.email_already_exists },
    ],
    [
      'taken document',
      () => problem(409, 'document_already_exists'),
      { document: errors.document_already_exists },
    ],
    ['refused body', () => problem(400, 'validation_error'), { form: errors.invalid }],
    [
      'rate limit',
      () => problem(429, 'rate_limited', { 'Retry-After': '42' }),
      { form: expect.stringMatching(/Try again in 42 seconds/) },
    ],
    [
      'rate limit without a wait time',
      () => problem(429, 'rate_limited'),
      { form: expect.stringMatching(/Try again in 60 seconds/) },
    ],
    ['server error', () => problem(500, 'internal'), { form: errors.unavailable }],
    ['API down', apiDown, { form: errors.unavailable }],
  ])('explains a %s', async (_case, answer, expected) => {
    stubApi({ [SIGNUP_ROUTE]: answer });

    await expect(submit()).resolves.toHaveProperty('errors', expected);
  });
});

describe('SGN3 state', () => {
  it.each([
    ['the form is invalid', { name: '' }],
    ['the password is invalid', { password: 'short-one' }],
    ['the API refuses', {}],
  ])('keeps the other fields and never the password when %s', async (_case, fields) => {
    stubApi({ [SIGNUP_ROUTE]: () => problem(409, 'email_already_exists') });
    const { password, ...others } = { ...VALID_FIELDS, ...fields };

    const state = await submit(fields);

    expect(state.values).toEqual(others);
    expect(JSON.stringify(state)).not.toContain(password);
  });
});
