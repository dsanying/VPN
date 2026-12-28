import { test } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { resolveDestination } from './download-native-evidence.mjs';

test('native evidence destination stays inside the project tree', () => {
  const root = path.resolve('/tmp/shadowvpn-fixture');
  assert.equal(resolveDestination(root), path.join(root, 'artifacts'));
  assert.equal(resolveDestination(root, 'artifacts/run-1'), path.join(root, 'artifacts', 'run-1'));
  assert.equal(resolveDestination(root, path.join(root, 'artifacts', 'absolute')), path.join(root, 'artifacts', 'absolute'));
  for (const value of ['.', '..', '../outside', '../../tmp', path.resolve(root, '..', 'outside'), '/tmp/outside']) {
    assert.throws(() => resolveDestination(root, value), /inside the project directory/, value);
  }
});
