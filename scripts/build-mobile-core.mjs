#!/usr/bin/env node
// 构建 Go 业务门面 AAR（core/mobile → shadowvpn-mobile.aar）并剥离与 libbox.aar
// 重复的 gobind go runtime 类。前置：Go、gomobile、JDK 21、Android SDK/NDK。
// 状态目录与版本以 src/shared/android-core-manifest.json 的 androidApi 为准。
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { spawnSync } from 'node:child_process';

const root = path.resolve(import.meta.dirname, '..');
const manifest = JSON.parse(fs.readFileSync(path.join(root, 'src/shared/android-core-manifest.json')));
// app minSdk (variables.gradle) 高于 libbox 的 androidApi 时取高者（规范: Android 8 / API 26 起）。
const variables = fs.readFileSync(path.join(root, 'android/variables.gradle'), 'utf8');
const minSdk = Number(variables.match(/minSdkVersion = (\d+)/)?.[1] ?? 0);
const bindApi = Math.max(minSdk, manifest.androidApi);
const coreDir = process.env.SHADOW_CORE_DIR || path.resolve(root, '../VPN-rewrite/core');
if (!fs.existsSync(path.join(coreDir, 'go.mod'))) throw new Error(`Go core module not found at ${coreDir}; set SHADOW_CORE_DIR`);

const candidates = [process.env.JAVA_HOME, '/opt/homebrew/opt/openjdk@21/libexec/openjdk.jdk/Contents/Home', '/usr/local/opt/openjdk@21/libexec/openjdk.jdk/Contents/Home'].filter(Boolean);
const javaHome = candidates.find(p => fs.existsSync(path.join(p, 'bin', 'java')));
const sdk = process.env.ANDROID_HOME || process.env.ANDROID_SDK_ROOT || path.join(os.homedir(), 'Library/Android/sdk');
const ndk = process.env.ANDROID_NDK_HOME || path.join(sdk, 'ndk', manifest.ndkVersion);
if (!javaHome || !fs.existsSync(ndk)) throw new Error('Requires JDK 21 and Android NDK; reuse installed tools or build in CI.');

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { stdio: 'inherit', ...options });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error(`${command} failed (${result.status})`);
}

const goBin = path.join(os.homedir(), '.local/share/shadowvpn-toolchains/go-bin');
run('go', ['install', 'golang.org/x/mobile/cmd/gomobile@latest', 'golang.org/x/mobile/cmd/gobind@latest'], {
  env: { ...process.env, GOBIN: goBin, JAVA_HOME: javaHome, ANDROID_HOME: sdk, ANDROID_NDK_HOME: ndk, PATH: goBin + path.delimiter + process.env.PATH },
  cwd: coreDir,
});
const gomobile = path.join(goBin, process.platform === 'win32' ? 'gomobile.exe' : 'gomobile');
const libs = path.join(root, 'android/app/libs');
fs.mkdirSync(libs, { recursive: true });
const aar = path.join(libs, 'shadowvpn-mobile.aar');
run(gomobile, ['bind', '-o', aar, '-target', manifest.target, '-androidapi', String(bindApi),
  '-javapkg=com.dsanying', '-trimpath', './mobile/'], {
  cwd: coreDir,
  env: { ...process.env, JAVA_HOME: javaHome, ANDROID_HOME: sdk, ANDROID_NDK_HOME: ndk, PATH: goBin + path.delimiter + process.env.PATH },
});
run('node', [path.join(root, 'scripts/strip-mobile-aar-runtime.mjs')]);
console.log('shadowvpn-mobile.aar built (' + manifest.target + ', api ' + bindApi + ')');
