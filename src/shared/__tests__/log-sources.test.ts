import fs from 'node:fs';
import path from 'node:path';
import { LOG_SOURCES } from '../log-presentation';

const ROOT = path.resolve(__dirname, '../../..');
const SOURCE = /addLog\(\s*[^,]+,\s*[^,]+,\s*'([^']+)'/g;

test('every production log source has a localized label', () => {
  const sources = new Set<string>();
  for (const dir of ['src/main', 'src/shared']) {
    const walk = (current: string) => {
      for (const entry of fs.readdirSync(current, { withFileTypes: true })) {
        const full = path.join(current, entry.name);
        if (entry.isDirectory()) {
          if (entry.name === '__tests__') continue;
          walk(full);
        } else if (entry.name.endsWith('.ts') && !entry.name.endsWith('.test.ts')) {
          for (const match of fs.readFileSync(full, 'utf8').matchAll(SOURCE)) sources.add(match[1]);
        }
      }
    };
    walk(path.join(ROOT, dir));
  }
  const unmapped = [...sources].filter((source) => !LOG_SOURCES.has(source)).sort();
  expect(unmapped).toEqual([]);
});
