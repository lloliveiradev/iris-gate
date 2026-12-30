import { createTranslator, type AbstractIntlMessages } from 'next-intl';
import { describe, expect, it } from 'vitest';
import en from '../../../messages/en.json';
import es from '../../../messages/es.json';
import pt from '../../../messages/pt.json';
import { apiErrorMessage } from './api-error-message';

type ApiErrorTranslator = Parameters<typeof apiErrorMessage>[0];

/** Loosely typed, like the translators the app gets from `useTranslations`. */
function translator(locale: string, messages: AbstractIntlMessages): ApiErrorTranslator {
  return createTranslator({
    locale,
    messages,
    namespace: 'api_errors',
  }) as unknown as ApiErrorTranslator;
}

const t = translator('en', en);

describe('apiErrorMessage', () => {
  it('translates a known code', () => {
    expect(apiErrorMessage(t, { ok: false, code: 'insufficient_scope' })).toBe(
      en.api_errors.insufficient_scope,
    );
  });

  it.each(['unknown', 'internal_error', 'a_code_from_the_future'])(
    'falls back to a generic message for %s',
    (code) => {
      expect(apiErrorMessage(t, { ok: false, code })).toBe(en.api_errors.unknown);
    },
  );

  it.each([
    [undefined, 'Too many attempts. Try again shortly.'],
    [1, 'Too many attempts. Try again in 1 second.'],
    [30, 'Too many attempts. Try again in 30 seconds.'],
  ])('tells how long to wait when Retry-After is %s', (retryAfterSeconds, expected) => {
    const failure = { ok: false, code: 'rate_limited', retryAfterSeconds } as const;

    expect(apiErrorMessage(t, failure)).toBe(expected);
  });

  it.each([
    ['en', en],
    ['pt', pt],
    ['es', es],
  ])('formats every message of the %s catalog', (locale, messages) => {
    const translate = translator(locale, messages);

    for (const code of Object.keys(messages.api_errors)) {
      const message = apiErrorMessage(translate, { ok: false, code, retryAfterSeconds: 2 });
      expect(message).not.toMatch(/api_errors|[{}]/);
    }
  });
});
