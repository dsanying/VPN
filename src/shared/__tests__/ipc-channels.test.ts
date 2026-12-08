import { channelErrorCode } from '../ipc-channels';

test('derives a stable error code from any channel when the backend omits one', () => {
  expect(channelErrorCode('subscription:updateServers')).toBe('SUBSCRIPTION_UPDATE_SERVERS_FAILED');
  expect(channelErrorCode('server:add')).toBe('SERVER_ADD_FAILED');
  expect(channelErrorCode('permissions:openSettings')).toBe('PERMISSIONS_OPEN_SETTINGS_FAILED');
});
