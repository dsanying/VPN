import { missingPermissions, PLATFORM_PERMISSION_KINDS } from '../platform-permissions';

test('reports missing permissions in a stable order for actionable UI', () => {
  expect(PLATFORM_PERMISSION_KINDS).toEqual(['vpn', 'notifications', 'installPackages', 'battery']);
  expect(
    missingPermissions({ vpn: false, notifications: true, installPackages: false, battery: true })
  ).toEqual(['vpn', 'installPackages']);
  expect(
    missingPermissions({ vpn: true, notifications: true, installPackages: true, battery: true })
  ).toEqual([]);
});
