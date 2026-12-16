#!/usr/bin/env node
// 把 shadowvpn-mobile.aar 里与 libbox.aar 重复的 gobind go runtime 类剥离：
// 两个 AAR 由同一版 gobind 生成，go.Seq/go.Universe 字节完全一致。libbox 提供一份，
// mobile AAR 引用同一运行时；否则 AGP CheckDuplicateClasses 硬失败（pickFirst 不覆盖该检查）。
// 幂等：已剥离（无 go/ 条目）时跳过。
import fs from 'node:fs';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import crypto from 'node:crypto';

const root = path.resolve(import.meta.dirname, '..');
const aar = path.join(root, 'android/app/libs/shadowvpn-mobile.aar');
if (!fs.existsSync(aar)) throw new Error('shadowvpn-mobile.aar not found; run gomobile bind first (scripts/build-mobile-core.mjs)');

const work = fs.mkdtempSync(path.join(tmpdir(), 'shadow-aar-'));
try {
  execFileSync('unzip', ['-q', aar, '-d', work]);
  const classes = path.join(work, 'classes.jar');
  if (!fs.existsSync(classes)) throw new Error('AAR missing classes.jar');
  const list = execFileSync('unzip', ['-l', classes]).toString();
  if (!/^\s+\d+.*\sgo\//m.test(list) && !/gobind\//.test(list)) {
    console.log('shadowvpn-mobile.aar already stripped');
    process.exit(0);
  }
  execFileSync('zip', ['-q', '-d', classes, 'go/*', 'gobind/*'], { stdio: 'ignore' });
  const out = aar + '.tmp';
  if (fs.existsSync(out)) fs.rmSync(out);
  const zipArgs = ['-qr', out, ...fs.readdirSync(work)];
  execFileSync('zip', zipArgs, { cwd: work });
  // 完整性自检：重打包产物必须可解且无 go/ 条目。
  const verifyDir = path.join(work, '..', path.basename(work) + '-verify');
  execFileSync('unzip', ['-q', out, '-d', verifyDir]);
  const verifyList = execFileSync('unzip', ['-l', path.join(verifyDir, 'classes.jar')]).toString();
  if (/^\s+\d+.*\sgo\//m.test(verifyList)) throw new Error('strip verification failed: go/ still present');
  fs.renameSync(out, aar);
  const digest = crypto.createHash('sha256').update(fs.readFileSync(aar)).digest('hex');
  console.log('stripped go runtime from shadowvpn-mobile.aar sha256=' + digest);
} finally {
  fs.rmSync(work, { recursive: true, force: true });
}
