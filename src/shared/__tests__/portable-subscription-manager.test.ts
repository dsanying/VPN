import { ConfigRepository } from '../config-repository';
import { createDefaultConfig } from '../config-defaults';
import { PortableSubscriptionManager } from '../portable-subscription-manager';
import type { HostTextResponse, HostTextTransport } from '../host-text-request';

const response: HostTextResponse = {
  status: 200,
  body: 'vless://11111111-1111-4111-8111-111111111111@new.example.com:443?security=tls&type=ws&path=%2Ffixture#Fixture',
  headers: { 'subscription-userinfo': 'download=100; total=1000' },
};
async function setup() {
  let stored: string | null = null;
  const store = {
    read: async () => stored,
    write: jest.fn(async (_name: string, content: string) => {
      stored = content;
    }),
  };
  const initial = () => ({
    ...createDefaultConfig('fixture'),
    subscriptions: [
      {
        id: 'group',
        name: 'Fixture',
        url: 'https://example.com/subscription',
        autoUpdate: true,
        createdAt: new Date().toISOString(),
      },
    ],
  });
  const repo = new ConfigRepository(store, initial, () => {});
  await repo.read();
  const host: HostTextTransport = {
    requestText: jest.fn(async () => response),
    cancelRequest: jest.fn(async () => {}),
  };
  const after = jest.fn(async () => {});
  const manager = new PortableSubscriptionManager(repo, host, async () => true, after);
  return {
    repo,
    store,
    host,
    manager,
    after,
    reopen: () => new ConfigRepository(store, initial, () => {}),
  };
}
test('concurrent manual and automatic synchronization share one request, durable commit and group lifecycle', async () => {
  const { host, manager, after, reopen } = await setup();
  await Promise.all([manager.sync('group'), manager.sync('group')]);
  expect(host.requestText).toHaveBeenCalledTimes(1);
  expect(after).toHaveBeenCalledTimes(1);
  expect(after).toHaveBeenCalledWith('group', true);
  const saved = await reopen().read();
  expect(saved.servers).toHaveLength(1);
  expect(saved.servers[0]).toMatchObject({
    subscriptionId: 'group',
    protocol: 'vless',
    network: 'ws',
    wsSettings: { path: '/fixture' },
  });
  expect(saved.subscriptions![0].userInfo).toMatchObject({ download: 100, total: 1000 });
});
test('deleted groups cannot be resurrected by a late response', async () => {
  const { host, manager, repo, after } = await setup();
  let finish!: (result: HostTextResponse) => void;
  let began!: () => void;
  const started = new Promise<void>((resolve) => {
    began = resolve;
  });
  host.requestText = jest.fn(() => {
    began();
    return new Promise((resolve) => {
      finish = resolve;
    });
  });
  const pending = manager.sync('group');
  await started;
  await repo.update((config) => {
    config.subscriptions = [];
  });
  finish(response);
  await expect(pending).rejects.toThrow('changed');
  expect((await repo.read()).servers).toEqual([]);
  expect(after).not.toHaveBeenCalled();
});
test('failed durable write preserves prior configuration and does not start post-commit work', async () => {
  const { manager, store, repo, after } = await setup();
  const before = await repo.read();
  store.write.mockRejectedValueOnce(new Error('disk full'));
  await expect(manager.sync('group')).rejects.toThrow('disk full');
  expect(await repo.read()).toEqual(before);
  expect(after).not.toHaveBeenCalled();
});
test('network failures retry the current network once while TLS failures retain their original failure', async () => {
  const { manager, host } = await setup();
  const request = jest.mocked(host.requestText);
  request.mockRejectedValueOnce(
    Object.assign(new Error('offline'), { code: 'HTTP_REQUEST_FAILED' })
  );
  await manager.sync('group');
  expect(request.mock.calls.map(([value]) => value.route)).toEqual(['direct', 'current']);
  request.mockClear();
  request.mockRejectedValueOnce(
    Object.assign(new Error('TLS rejected'), { code: 'HTTP_TLS_FAILED' })
  );
  await expect(manager.sync('group')).rejects.toThrow('TLS rejected');
  expect(request).toHaveBeenCalledTimes(1);
});

test('preview detects real protocols without persisting or scheduling measurement work', async () => {
  const { manager, store, host, after } = await setup();
  const writes = store.write.mock.calls.length;
  const results = await Promise.all([
    manager.preview('https://example.com/new'),
    manager.preview('https://example.com/new'),
  ]);
  expect(results[0]).toMatchObject({
    ok: true,
    nodeCount: 1,
    protocols: [{ protocol: 'vless', count: 1 }],
  });
  expect(host.requestText).toHaveBeenCalledTimes(1);
  expect(store.write).toHaveBeenCalledTimes(writes);
  expect(after).not.toHaveBeenCalled();
});
test('preview unwraps nested JSON node envelopes like sync does', async () => {
  const { manager, host } = await setup();
  jest.mocked(host.requestText).mockResolvedValueOnce({
    ...response,
    body: JSON.stringify({
      code: 0,
      data: {
        proxies: [
          {
            name: 'wrapped',
            type: 'vless',
            server: 'example.com',
            port: 443,
            uuid: '11111111-1111-4111-8111-111111111111',
          },
        ],
      },
    }),
  });
  expect(await manager.preview('https://example.com/wrapped')).toMatchObject({
    ok: true,
    nodeCount: 1,
    protocols: [{ protocol: 'vless', count: 1 }],
  });
});

test('preview exposes HTTP classification without returning the credential-bearing URL', async () => {
  const { manager, host } = await setup();
  jest.mocked(host.requestText).mockResolvedValueOnce({ ...response, status: 403 });
  expect(await manager.preview('https://example.com/new?token=fictional')).toEqual({
    ok: false,
    errorKind: 'http',
    httpStatus: 403,
  });
});

test('a failed sync persists sanitized diagnostics and keeps stored nodes untouched', async () => {
  const { manager, repo, host } = await setup();
  await repo.update((config) => {
    config.servers = [
      {
        id: 'kept',
        name: 'kept',
        protocol: 'vless',
        address: 'old.example.com',
        port: 443,
        subscriptionId: 'group',
        uuid: '11111111-1111-4111-8111-111111111111',
        createdAt: 'before',
        updatedAt: 'before',
      },
    ];
  });
  jest.mocked(host.requestText).mockResolvedValueOnce({
    ...response,
    body: '{"code":0,"message":"OK","data":null} https://user:pass@secret.example.com/sub',
    headers: { 'subscription-userinfo': 'upload=10; download=20; total=100' },
  });
  await expect(manager.sync('group')).rejects.toThrow('解析得到 0 个可用节点');
  const saved = await repo.read();
  expect(saved.servers).toHaveLength(1); // 防穿仓：旧节点原样保留
  expect(saved.servers[0].id).toBe('kept');
  const recorded = saved.subscriptions![0].lastSyncError;
  expect(recorded?.message).toContain('解析得到 0 个可用节点');
  expect(recorded?.bodyPreview).toContain('{"code":0,"message":"OK","data":null}');
  expect(recorded?.bodyPreview).not.toContain('secret.example.com');
  expect(recorded?.bodyPreview).not.toContain('user:pass');
  // 失败也回写最新用量头（用户能看到最新余量，而非冻结在旧值）。
  expect(saved.subscriptions![0].userInfo).toMatchObject({ upload: 10, download: 20, total: 100 });
});

test('a later successful sync clears the persisted failure diagnostic', async () => {
  const { manager, repo, host } = await setup();
  await repo.update((config) => {
    config.servers = [
      {
        id: 'kept',
        name: 'kept',
        protocol: 'vless',
        address: 'old.example.com',
        port: 443,
        subscriptionId: 'group',
        uuid: '11111111-1111-4111-8111-111111111111',
        createdAt: 'before',
        updatedAt: 'before',
      },
    ];
  });
  jest.mocked(host.requestText).mockResolvedValueOnce({
    ...response,
    body: '{"code":0,"message":"OK","data":null}',
  });
  // 抛出的仍是结构化错误；语义化原因持久化到 lastSyncError 供 UI 展示。
  await expect(manager.sync('group')).rejects.toThrow('无法识别订阅格式');
  expect((await repo.read()).subscriptions![0].lastSyncError).toBeDefined();
  await manager.sync('group');
  const saved = await repo.read();
  expect(saved.subscriptions![0].lastSyncError).toBeUndefined();
  expect(saved.servers).toHaveLength(1);
});

test('an empty upstream envelope surfaces the semantic reason and keeps nodes', async () => {
  const { manager, repo, host } = await setup();
  await repo.update((config) => {
    config.servers = [
      {
        id: 'kept',
        name: 'kept',
        protocol: 'vless',
        address: 'old.example.com',
        port: 443,
        subscriptionId: 'group',
        uuid: '11111111-1111-4111-8111-111111111111',
        createdAt: 'before',
        updatedAt: 'before',
      },
    ];
  });
  jest.mocked(host.requestText).mockResolvedValueOnce({
    ...response,
    body: '{"code":0,"message":"OK","data":null}',
    headers: { 'subscription-userinfo': 'upload=60; download=60; total=100' },
  });
  // 抛出的仍是结构化错误；语义化原因（流量用尽）持久化到 lastSyncError 供 UI 展示。
  await expect(manager.sync('group')).rejects.toThrow('无法识别订阅格式');
  const saved = await repo.read();
  expect(saved.servers).toHaveLength(1); // 节点保留，等待套餐恢复
  expect(saved.servers[0].id).toBe('kept');
  expect(saved.subscriptions![0].lastSyncError?.message).toContain('流量已用尽');
  expect(saved.subscriptions![0].userInfo).toMatchObject({ upload: 60, download: 60, total: 100 });
});
