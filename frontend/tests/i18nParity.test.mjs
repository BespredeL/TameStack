import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

const readLocaleKeys = (filePath) => {
  const src = fs.readFileSync(filePath, 'utf8');
  const keys = new Set();
  for (const line of src.split(/\r?\n/)) {
    const m = line.match(/^\s*([a-zA-Z0-9_]+)\s*:/);
    if (m) keys.add(m[1]);
  }
  return keys;
};

test('ru.ts and en.ts contain non-empty locale objects with balanced top-level keys', () => {
  const i18nDir = path.resolve(import.meta.dirname, '..', 'src', 'i18n');
  const ruKeys = readLocaleKeys(path.join(i18nDir, 'ru.ts'));
  const enKeys = readLocaleKeys(path.join(i18nDir, 'en.ts'));

  assert.ok(ruKeys.size > 100, `expected >100 ru keys, got ${ruKeys.size}`);
  assert.ok(enKeys.size > 100, `expected >100 en keys, got ${enKeys.size}`);

  // Russian requires _few/_many plural forms that English does not use.
  const isRuPluralOnly = (k) => k.endsWith('_few') || k.endsWith('_many');
  const missingInEn = [...ruKeys].filter((k) => !isRuPluralOnly(k) && !enKeys.has(k));
  const missingInRu = [...enKeys].filter((k) => !ruKeys.has(k));

  assert.deepEqual(
    { missingInEn, missingInRu },
    { missingInEn: [], missingInRu: [] },
    'Locale files ru.ts and en.ts should have matching keys'
  );
});
