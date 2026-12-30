import { readdirSync, readFileSync } from 'node:fs';
import path from 'node:path';
import { describe, expect, it } from 'vitest';

const SOURCE_ROOT = path.resolve(import.meta.dirname, '../..');
const SOURCE_FILE = /\.tsx?$/;
// Tests may name the phase 08 cookie field to prove that it is dropped.
const TEST_FILE = /\.(?:test|spec)\.tsx?$/;
const API_KEY_CREDENTIAL = /\bapiKey\b|irk_/;

describe('D9G the dashboard never signs in with an API key', () => {
  it('finds no apiKey identifier and no irk_ literal under src/', () => {
    const files = readdirSync(SOURCE_ROOT, { recursive: true, encoding: 'utf8' }).filter(
      (file) => SOURCE_FILE.test(file) && !TEST_FILE.test(file),
    );
    const offenders = files.filter((file) =>
      API_KEY_CREDENTIAL.test(readFileSync(path.join(SOURCE_ROOT, file), 'utf8')),
    );

    expect(files.length).toBeGreaterThan(0);
    expect(offenders).toEqual([]);
  });
});
