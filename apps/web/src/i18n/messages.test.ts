import { describe, expect, it } from 'vitest';
import en from '../../messages/en.json';
import es from '../../messages/es.json';
import pt from '../../messages/pt.json';

const PHASE_09_NAMESPACES = [
  'signup',
  'verify_email',
  'password_reset',
  'invitation',
  'suspended',
  'session',
  'step_up',
  'team',
  'api_keys',
  'audit_log',
  'profile',
  'merchant_switcher',
  'admin',
  'api_errors',
];

/** Flattens a message tree into `[dotted.key, leaf]` pairs. */
function leaves(node: unknown, path: string[] = []): [string, unknown][] {
  if (typeof node !== 'object' || node === null) return [[path.join('.'), node]];
  return Object.entries(node).flatMap(([key, child]) => leaves(child, [...path, key]));
}

function keyTree(messages: unknown): string[] {
  return leaves(messages)
    .map(([key]) => key)
    .sort();
}

describe('I18N1 message catalogs', () => {
  it.each([
    ['pt', pt],
    ['es', es],
  ])('%s has the same key tree as en', (_locale, messages) => {
    expect(keyTree(messages)).toStrictEqual(keyTree(en));
  });

  describe.each([
    ['en', en],
    ['pt', pt],
    ['es', es],
  ])('%s', (_locale, messages) => {
    it('has only non-empty strings', () => {
      const invalid = leaves(messages).filter(
        ([, leaf]) => typeof leaf !== 'string' || leaf.trim() === '',
      );

      expect(invalid).toStrictEqual([]);
    });

    it.each(PHASE_09_NAMESPACES)('has a title in the %s namespace', (namespace) => {
      expect(messages).toHaveProperty([namespace, 'title'], expect.any(String));
    });
  });
});
