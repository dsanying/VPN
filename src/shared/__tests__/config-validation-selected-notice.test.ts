import { validateUserConfig } from '../config-validation';
import { createDefaultConfig } from '../config-defaults';
import { DIRECT_SERVER_ID } from '../direct-selection';
import type { ServerConfig } from '../types';

const server = (id: string, name: string, protocol: ServerConfig['protocol']): ServerConfig => ({
  id,
  name,
  protocol,
  address: `${id}.example.com`,
  port: 443,
  password: 'fixture',
});

it('repairs selectedServerId pointing at a subscription notice pseudo-node', () => {
  const config = createDefaultConfig('fixture');
  const notice = server('notice', '剩余流量：20 GB', 'hysteria2');
  const real = server('real', 'Node', 'trojan');
  config.servers = [notice, real];
  config.selectedServerId = notice.id;

  validateUserConfig(config);

  expect(config.selectedServerId).toBe(real.id);
});

it('falls back to explicit direct when only subscription notices remain selectable', () => {
  const config = createDefaultConfig('fixture');
  const notice = server('notice', '剩余流量：20 GB', 'hysteria2');
  config.servers = [notice];
  config.selectedServerId = notice.id;

  validateUserConfig(config);

  expect(config.selectedServerId).toBe(DIRECT_SERVER_ID);
});
