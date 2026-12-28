import { test } from 'node:test';
import assert from 'node:assert/strict';
import { shadowLibboxBuildScript } from './lib/android-build-script.mjs';

test('embedded Android source build script resolves the installed gomobile binary explicitly', () => {
  const script = shadowLibboxBuildScript();
  assert.match(script, /goEnv\('GOBIN'\)/);
  assert.match(script, /goEnv\('GOPATH'\)/);
  assert.match(script, /env\.PATH = goBin \+ path\.delimiter/);
  assert.match(script, /run\(path\.join\(goBin, process\.platform === 'win32' \? 'gomobile\.exe' : 'gomobile'\), manifest\.bindArguments\)/);
  assert.doesNotMatch(script, /run\('gomobile', manifest\.bindArguments\)/);
});
