jest.mock('electron', () => ({ dialog: {}, app: { getPath: () => '/tmp' } }));
jest.mock('../../ipc/ipc-handler', () => ({ registerIpcHandler: jest.fn() }));
jest.mock('../../ipc/ipc-events', () => ({ ipcEventEmitter: { sendToAll: jest.fn() } }));
jest.mock('../SubscriptionService', () => ({ SubscriptionService: {} }));
import { registerSubscriptionHandlers } from '../../ipc/handlers/subscription-handlers';
import type { NodeGroupConfig, UserConfig } from '../../../shared/types';
import { registerIpcHandler } from '../../ipc/ipc-handler';
import { IPC_CHANNELS } from '../../../shared/ipc-channels';

type Handler = (event: unknown, args: never) => Promise<unknown>;

function setup(config: UserConfig) {
  let current = config;
  const manager = {
    loadConfig: async () => current,
    saveConfig: jest.fn(async (next: UserConfig) => {
      current = next;
    }),
    mutateConfig: jest.fn(async (mutation: (config: UserConfig) => void | Promise<void>) => {
      await mutation(current);
      return current;
    }),
  };
  registerSubscriptionHandlers(
    { fetchSubscription: async () => ({ notModified: true }) } as never,
    manager as never
  );
  const calls = jest.mocked(registerIpcHandler).mock.calls;
  const handler = (channel: string): Handler => {
    const matches = calls.filter(([name]) => name === channel);
    return matches[matches.length - 1][1] as unknown as Handler;
  };
  return { handler, manager, config: () => current };
}

const grp = (id: string, name: string): NodeGroupConfig => ({
  id,
  name,
  createdAt: '2026-12-01T00:00:00Z',
});
const sub = (id: string) => ({
  id,
  name: id,
  url: `https://example.com/${id}`,
  autoUpdate: true,
  createdAt: '2026-12-01T00:00:00Z',
});
const base = (): UserConfig =>
  ({ servers: [], subscriptions: [], nodeGroups: [] }) as unknown as UserConfig;

describe('node group add/rename/delete', () => {
  it('add creates a grp- id group, persists and returns it', async () => {
    const { handler, config } = setup(base());
    const add = handler(IPC_CHANNELS.NODE_GROUP_ADD);
    const group = (await add({}, { name: '  我的组  ' } as never)) as NodeGroupConfig;
    expect(group.id).toMatch(/^grp-/);
    expect(group.name).toBe('我的组');
    expect(config().nodeGroups!.map((g) => g.id)).toEqual([group.id]);
  });

  it('add rejects empty and duplicate names (trim + case-insensitive)', async () => {
    const initial = base();
    initial.nodeGroups = [grp('g1', 'Alpha')];
    const { handler, manager } = setup(initial);
    const add = handler(IPC_CHANNELS.NODE_GROUP_ADD);
    await expect(add({}, { name: '   ' } as never)).rejects.toThrow();
    await expect(add({}, { name: ' alpha ' } as never)).rejects.toThrow();
    expect(manager.saveConfig).not.toHaveBeenCalled();
  });

  it('rename updates the name and rejects duplicates of other groups', async () => {
    const initial = base();
    initial.nodeGroups = [grp('g1', 'Alpha'), grp('g2', 'Beta')];
    const { handler, config } = setup(initial);
    const rename = handler(IPC_CHANNELS.NODE_GROUP_RENAME);
    await rename({}, { id: 'g1', name: 'Gamma' } as never);
    expect(config().nodeGroups![0].name).toBe('Gamma');
    await expect(rename({}, { id: 'g2', name: 'gamma' } as never)).rejects.toThrow();
    await expect(rename({}, { id: 'missing', name: 'x' } as never)).rejects.toThrow();
  });

  it('rename allows keeping the same name (self excluded from duplicate check)', async () => {
    const initial = base();
    initial.nodeGroups = [grp('g1', 'Alpha')];
    const { handler } = setup(initial);
    await handler(IPC_CHANNELS.NODE_GROUP_RENAME)({}, { id: 'g1', name: ' alpha ' } as never);
  });

  it('delete removes the group but keeps its nodes, clearing their groupId', async () => {
    const initial = base();
    initial.nodeGroups = [grp('g1', 'Alpha')];
    initial.servers = [
      { id: 'n1', name: 'n1', protocol: 'vless', address: 'a', port: 1, groupId: 'g1' },
      { id: 'n2', name: 'n2', protocol: 'vless', address: 'a', port: 1 },
    ] as never;
    const { handler, config } = setup(initial);
    await handler(IPC_CHANNELS.NODE_GROUP_DELETE)({}, { id: 'g1' } as never);
    expect(config().nodeGroups).toEqual([]);
    expect(config().servers).toHaveLength(2);
    expect(config().servers.every((s) => s.groupId === undefined)).toBe(true);
    await expect(
      handler(IPC_CHANNELS.NODE_GROUP_DELETE)({}, { id: 'g1' } as never)
    ).rejects.toThrow();
  });

  it('rejects malformed payloads without touching configuration', async () => {
    const { handler, manager } = setup(base());
    await expect(handler(IPC_CHANNELS.NODE_GROUP_DELETE)({}, {} as never)).rejects.toThrow();
    await expect(handler(IPC_CHANNELS.NODE_GROUP_ADD)({}, {} as never)).rejects.toThrow();
    expect(manager.saveConfig).not.toHaveBeenCalled();
  });
});

describe('mixed group reorder semantics', () => {
  it('splits mixed ids by type and reorders nodeGroups and subscriptions independently', async () => {
    const initial = base();
    initial.subscriptions = [sub('a'), sub('b'), sub('c')] as never;
    initial.nodeGroups = [grp('g1', '一'), grp('g2', '二')];
    const { handler, config } = setup(initial);
    // 混合序列：g2 提到最前（nodeGroups 内重排），c 提到订阅最前；交错位置不影响各自数组内语义。
    await handler(IPC_CHANNELS.SUBSCRIPTION_REORDER)({}, {
      orderedIds: ['g2', 'c', 'g1', 'a', 'b'],
    } as never);
    expect(config().nodeGroups!.map((g) => g.id)).toEqual(['g2', 'g1']);
    expect(config().subscriptions!.map((s) => s.id)).toEqual(['c', 'a', 'b']);
  });

  it('GROUP_REORDER alias invokes the same handler', async () => {
    const initial = base();
    initial.subscriptions = [sub('a'), sub('b')] as never;
    const { handler, config } = setup(initial);
    await handler(IPC_CHANNELS.GROUP_REORDER)({}, { orderedIds: ['b', 'a'] } as never);
    expect(config().subscriptions!.map((s) => s.id)).toEqual(['b', 'a']);
  });

  it('ignores unknown ids, appends missing entries, and skips persisting when nothing changed', async () => {
    const initial = base();
    initial.subscriptions = [sub('a'), sub('b')] as never;
    initial.nodeGroups = [grp('g1', '一')];
    const { handler, manager, config } = setup(initial);
    await handler(IPC_CHANNELS.SUBSCRIPTION_REORDER)({}, { orderedIds: ['x', 'b'] } as never);
    expect(config().subscriptions!.map((s) => s.id)).toEqual(['b', 'a']);
    manager.saveConfig.mockClear();
    await handler(IPC_CHANNELS.SUBSCRIPTION_REORDER)({}, { orderedIds: ['b', 'a', 'g1'] } as never);
    expect(manager.saveConfig).not.toHaveBeenCalled();
  });

  it('rejects a malformed order payload', async () => {
    const { handler, manager } = setup(base());
    await expect(
      handler(IPC_CHANNELS.SUBSCRIPTION_REORDER)({}, { orderedIds: [42] } as never)
    ).rejects.toThrow('Invalid subscription order');
    expect(manager.saveConfig).not.toHaveBeenCalled();
  });
});
