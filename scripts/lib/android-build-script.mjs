/** Build script embedded in the GPL source archive for the merged Android engine binding. */
export function shadowLibboxBuildScript() {
  return `// Build from this unpacked modified source. Requires Node.js, Go, JDK 21, Android SDK and pinned NDK.
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { spawnSync } from 'node:child_process';
import { androidHostTestEnvironment } from './android-host-toolchain.mjs';
const manifest = JSON.parse(fs.readFileSync(new URL('./SHADOWVPN-BUILD.json', import.meta.url)));
const source = import.meta.dirname;
if (!process.env.JAVA_HOME || !process.env.ANDROID_HOME) throw new Error('Set JAVA_HOME and ANDROID_HOME');
const env = { ...process.env, ANDROID_NDK_HOME: path.join(process.env.ANDROID_HOME, 'ndk', manifest.ndkVersion) };
function run(command, args, runEnv = env) {
  const result = spawnSync(command, args, { cwd: source, env: runEnv, stdio: 'inherit' });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error(command + ' failed');
}
function goEnv(name) {
  const result = spawnSync('go', ['env', name], { cwd: source, env, encoding: 'utf8' });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error('go env ' + name + ' failed');
  return result.stdout.trim();
}
run('go', ['install', 'github.com/sagernet/gomobile/cmd/gomobile@' + manifest.gomobileVersion, 'github.com/sagernet/gomobile/cmd/gobind@' + manifest.gomobileVersion]);
const goBin = goEnv('GOBIN') || path.join((goEnv('GOPATH').split(path.delimiter).filter(Boolean)[0] || path.join(os.homedir(), 'go')), 'bin');
env.PATH = goBin + path.delimiter + (env.PATH || '');
run('go', ['test', '-ldflags=-checklinkname=0', '-tags', manifest.tags.join(','), './experimental/libbox', '-run', '^TestShadowProbe', '-count=1'], androidHostTestEnvironment(source, path.join(os.homedir(), '.local/share/shadowvpn-toolchains'), env, manifest.cronetCommit));
run(path.join(goBin, process.platform === 'win32' ? 'gomobile.exe' : 'gomobile'), manifest.bindArguments);
`;
}
