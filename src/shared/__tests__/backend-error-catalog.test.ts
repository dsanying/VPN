import fs from 'node:fs';
import path from 'node:path';
import catalog from '../log-catalog.json';
import extraCatalog from '../log-extra-catalog.json';
import nativeCatalog from '../log-native-catalog.json';
import { CONTROL_RESULTS } from '../operation-results';

/**
 * 界面边界错误文案门禁：凡是可能直接到达 toast/内联提示的错误字符串，
 * 必须在翻译目录中有条目——否则中文界面会出现英文、英文界面会出现中文。
 *
 * 边界 = IPC handlers（桌面）+ portable-*（Android 业务运行时）+ Android 内核配置编译。
 * 服务内部诊断（DNS token、协议映射细节）不在此范围，由日志与原始诊断承载。
 */
const ROOT = path.resolve(__dirname, '../../..');
const BOUNDARY_DIRS = [path.join(ROOT, 'src/main/ipc/handlers')];
const BOUNDARY_FILES = [
  path.join(ROOT, 'src/shared/android-core-config.ts'),
  ...fs
    .readdirSync(path.join(ROOT, 'src/shared'))
    .filter((name) => name.startsWith('portable-') && name.endsWith('.ts'))
    .map((name) => path.join(ROOT, 'src/shared', name)),
];

const exact = new Set(
  [...catalog, ...extraCatalog, ...nativeCatalog]
    .filter((entry) => entry.parts.length === 1)
    .map((entry) => entry.parts[0])
);
// 只认真正的调用/属性字面量：`{ action: 'reject' }` 这类标识符不得误判。
const CALL = /(?:throw new Error|reject)\s*\(\s*(['"])((?:(?!\1).){2,160})\1/g;
const PROPERTY = /\berror:\s*(['"])((?:(?!\1).){2,160})\1/g;

function messagesIn(file: string): string[] {
  const text = fs.readFileSync(file, 'utf8');
  return [
    ...[...text.matchAll(CALL)].map((match) => match[2]),
    ...[...text.matchAll(PROPERTY)].map((match) => match[2]),
  ];
}

test('every user-facing boundary error has a bilingual catalog entry', () => {
  const files = [
    ...BOUNDARY_DIRS.flatMap((dir) =>
      fs
        .readdirSync(dir)
        .filter((name) => name.endsWith('.ts'))
        .map((name) => path.join(dir, name))
    ),
    ...BOUNDARY_FILES,
  ];
  const missing: string[] = [];
  for (const file of files) {
    for (const message of messagesIn(file)) {
      if (CONTROL_RESULTS.has(message) || exact.has(message)) continue;
      missing.push(`${path.relative(ROOT, file)}: ${message}`);
    }
  }
  expect(missing).toEqual([]);
});
