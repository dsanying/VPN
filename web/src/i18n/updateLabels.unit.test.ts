import { test } from 'node:test';
import assert from 'node:assert/strict';
import { updateActionLabelKey } from './updateLabels.ts';

test('proxy updates keep proxy labels even when the host bundles the core', () => {
  assert.equal(updateActionLabelKey('proxy', true), 'vpn.restartProxyUpdate');
  assert.equal(updateActionLabelKey('proxy', false), 'vpn.restartProxyUpdate');
  assert.equal(updateActionLabelKey('software', true), 'vpn.installSoftwareUpdate');
  assert.equal(updateActionLabelKey('software', false), 'vpn.restartSoftwareUpdate');
});
