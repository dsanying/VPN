#!/usr/bin/env node
/**
 * download-native-evidence.mjs — 只下载原生验收证据小工件，不下载安装包大工件。
 *
 * 为什么存在：push-release.js 的本地发布门禁需要 artifacts/client-platform-evidence.json（证明候选构建
 * 已通过各平台原生验收）。证据本体只有 KB~MB 级（json + 截图 + 日志），但 windows 证据曾捆在 ~340MB 的
 * release-win 安装包工件的同一份 zip 里，慢网络（GitHub 直连高 RTT）下载以小时计。证据独立成
 * evidence-windows 工件后，本地取证只拉 5 个小工件，秒级完成。
 *
 * 用法：node scripts/download-native-evidence.mjs <run-id> [dest]
 *   <run-id>  workflow_dispatch 候选构建的 run id（gh run list --workflow release.yml 可查）
 *   [dest]    落地目录，默认 artifacts/（会清空该目录——证据是全量重取，旧内容必然陈旧）
 *
 * 大安装包本地一律不需要：tag 推送后 CI 会用同一提交重新构建并自行上传 Release。
 */
import { execFileSync } from 'node:child_process';
import { rmSync, mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = join(fileURLToPath(import.meta.url), '..', '..');

// 与 .github/workflows/release.yml 的工件名同一份契约：native-* 由对应验收 job 上传，
// evidence-windows 由 release(win) 腿的 Upload native evidence 步骤上传。
const EVIDENCE_ARTIFACTS = [
  'evidence-windows',
  'native-linux',
  'native-mac-arm64',
  'native-mac-x64',
  'native-android',
];

const runId = process.argv[2];
if (!runId || !/^\d+$/.test(runId)) {
  console.error('用法: node scripts/download-native-evidence.mjs <run-id> [dest]');
  process.exit(1);
}
const dest = join(ROOT, process.argv[3] ?? 'artifacts');

rmSync(dest, { recursive: true, force: true });
mkdirSync(dest, { recursive: true });

const args = ['run', 'download', runId, '-D', dest];
for (const name of EVIDENCE_ARTIFACTS) args.push('-n', name);
execFileSync('gh', args, { stdio: 'inherit', cwd: ROOT });

execFileSync(process.execPath, [join(ROOT, 'scripts/collect-client-evidence.mjs'), dest], {
  stdio: 'inherit',
  cwd: ROOT,
});
console.log('证据归集完成 →', join(dest, 'client-platform-evidence.json'));
console.log('下一步: npm run release:tag');
