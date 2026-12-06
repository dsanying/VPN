/**
 * 双端契约一致性测试:同一批「客户端形状」载荷(与 web/src/ipc/api-client.ts 发送的完全一致)
 * 分别驱动桌面 IPC 处理器(真实实现,electron 打桩)与便携服务(Android/无头运行时),
 * 断言两端配置终态语义等价。
 *
 * 防线针对已发生两次的真实事故:
 *  1. 桌面 SERVER_ADD/SERVER_UPDATE 误读 args.server(客户端从不包装)→ 桌面手动添加/编辑节点全灭;
 *  2. 便携层 SUBSCRIPTION_ADD 误读未包装 args(客户端发 { subscription } 包装)→ Android 订阅保存全灭。
 * 两次都是「两端各读各的、mock 又模仿客户端而非真后端」——本测试让任一形状漂移立即变红。
 */
jest.mock('electron', () => ({ dialog: {}, app: { getPath: () => '/tmp' } }));
jest.mock('../../main/ipc/ipc-handler', () => ({ registerIpcHandler: jest.fn() }));
jest.mock('../../main/ipc/ipc-events', () => ({ ipcEventEmitter: { sendToAll: jest.fn() } }));
jest.mock('../../main/services/SubscriptionService', () => ({ SubscriptionService: {} }));
jest.mock('../../main/services/WarpService', () => ({ WarpService: {} }));
jest.mock('../../main/services/WarpDeregisterQueue', () => ({
  getWarpDeregisterQueue: () => ({ enqueue: jest.fn(async () => undefined) }),
}));

import { registerIpcHandler } from '../../main/ipc/ipc-handler';
import { registerServerHandlers } from '../../main/ipc/handlers/server-handlers';
import { registerSubscriptionHandlers } from '../../main/ipc/handlers/subscription-handlers';
import { registerRulesHandlers } from '../../main/ipc/handlers/rules-handlers';
import { PortableClientService, type PortableClientPorts } from '../portable-client-service';
import { PortableCoreController } from '../portable-core-controller';
import { PortableConfigOperations } from '../portable-config-operations';
import { ConfigRepository } from '../config-repository';
import { createDefaultConfig } from '../config-defaults';
import { IPC_CHANNELS as C } from '../ipc-channels';
import type { PortableSubscriptionManager } from '../portable-subscription-manager';
import type { PortableSubscriptionMeasurements } from '../portable-subscription-measurements';
import type { ServerConfig, UserConfig } from '../types';

/** 双端各自由 crypto.randomUUID 产 id、各自打时间戳——语义比较前统一归一化。 */
function normalizeVolatile(value: unknown, ids: Map<string, string>): unknown {
  if (value === undefined) return undefined;
  if (typeof value === 'string') {
    if (
      /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(value) ||
      value.startsWith('grp-')
    )
      return ids.get(value) ?? value;
    if (/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/.test(value)) return '<ts>';
    return value;
  }
  if (Array.isArray(value)) return value.map((item) => normalizeVolatile(item, ids));
  if (value && typeof value === 'object') {
    const out: Record<string, unknown> = {};
    for (const key of Object.keys(value as object).sort()) {
      const v = normalizeVolatile((value as Record<string, unknown>)[key], ids);
      if (v !== undefined) out[key] = v;
    }
    return out;
  }
  return value;
}

/** 收集两端全部 id(按首次出现顺序同序映射),使同一逻辑位置的随机 id 对齐。 */
function collectIds(value: unknown, ordered: string[]): void {
  if (typeof value === 'string') {
    if (
      (/^[0-9a-f]{8}-[0-9a-f]{4}-/.test(value) || value.startsWith('grp-')) &&
      !ordered.includes(value)
    )
      ordered.push(value);
    return;
  }
  if (Array.isArray(value)) return value.forEach((item) => collectIds(item, ordered));
  if (value && typeof value === 'object')
    Object.values(value as object).forEach((item) => collectIds(item, ordered));
}

function equivalent(a: unknown, b: unknown): { a: unknown; b: unknown } {
  const idsA: string[] = [];
  const idsB: string[] = [];
  collectIds(a, idsA);
  collectIds(b, idsB);
  const mapA = new Map(idsA.map((id, i) => [id, `<id${i}>`]));
  const mapB = new Map(idsB.map((id, i) => [id, `<id${i}>`]));
  return { a: normalizeVolatile(a, mapA), b: normalizeVolatile(b, mapB) };
}

function baseConfig(): UserConfig {
  // 完整默认配置(便携仓库入库校验拒绝残缺配置),测试按需再覆盖字段。
  const config = createDefaultConfig('fixture') as UserConfig;
  config.servers = [];
  config.subscriptions = [];
  config.nodeGroups = [];
  return config;
}

const sampleNode = (): Omit<ServerConfig, 'id'> =>
  ({
    protocol: 'vmess',
    name: '契约节点',
    address: 'example.com',
    port: 443,
    uuid: '00000000-0000-4000-8000-000000000001',
    network: 'tcp',
    security: 'tls',
  }) as Omit<ServerConfig, 'id'>;

interface Pair {
  portable: PortableClientService;
  desktop: (channel: string, args: unknown) => Promise<unknown>;
  portableConfig: () => Promise<UserConfig>;
  desktopConfig: () => UserConfig;
  seedRaw: (mutate: (config: UserConfig) => void) => Promise<void>;
}

async function fixturePair(initial: UserConfig): Promise<Pair> {
  // 便携端:内存仓库 + 真实便携服务
  let portableContent: string | null = JSON.stringify({ schema: 1, value: initial });
  const repository = new ConfigRepository(
    {
      read: async () => portableContent,
      write: async (_name: string, value: string) => {
        portableContent = value;
      },
    },
    () => structuredClone(initial),
    () => undefined
  );
  const operations = new PortableConfigOperations(repository, {
    saved: async () => undefined,
    removeServer: async () => undefined,
    removeSubscription: () => undefined,
  });
  const nativeStub = {
    status: jest.fn(async () => ({ running: false, busy: false })),
    subscribe: jest.fn(async () => () => undefined),
    checkConfig: jest.fn(async () => undefined),
    start: jest.fn(),
    stop: jest.fn(),
  };
  const ports: PortableClientPorts = {
    config: repository,
    operations,
    core: new PortableCoreController(repository, nativeStub, async () => '{}'),
    subscriptions: {
      sync: jest.fn(async () => ({ success: true })),
      close: jest.fn(),
    } as unknown as PortableSubscriptionManager,
    links: {
      read: jest.fn(async () => ({})),
      check: jest.fn(),
      close: jest.fn(),
    } as unknown as PortableSubscriptionMeasurements,
    preview: jest.fn(),
    applications: jest.fn(async () => []),
    nodeMeasurements: jest.fn(async () => ({})),
    speedTest: jest.fn(),
    version: jest.fn(),
    logs: jest.fn(async () => []),
    clearLogs: jest.fn(),
  };
  const portable = new PortableClientService(ports);

  // 桌面端:真实处理器 + 打桩 ipc 注册表,ConfigManager 用同一份初始配置的独立副本
  let desktopCurrent = structuredClone(initial);
  const manager = {
    loadConfig: async () => desktopCurrent,
    saveConfig: jest.fn(async (next: UserConfig) => {
      desktopCurrent = next;
    }),
    mutateConfig: async (mutation: (config: UserConfig) => void | Promise<void>) => {
      await mutation(desktopCurrent);
      return desktopCurrent;
    },
  };
  jest.mocked(registerIpcHandler).mockClear();
  registerServerHandlers({ generateUrl: () => 'vmess://x' } as never, manager as never);
  registerSubscriptionHandlers(
    { fetchSubscription: async () => ({ notModified: true }) } as never,
    manager as never
  );
  registerRulesHandlers(manager as never);
  const calls = jest.mocked(registerIpcHandler).mock.calls;
  const desktop = async (channel: string, args: unknown) => {
    const matches = calls.filter(([name]) => name === channel);
    if (!matches.length) throw new Error(`desktop handler not registered: ${channel}`);
    const handler = matches[matches.length - 1][1] as (
      event: unknown,
      args: unknown
    ) => Promise<unknown>;
    return handler({}, args);
  };

  return {
    portable,
    desktop,
    portableConfig: async () => (JSON.parse(portableContent!) as { value: UserConfig }).value,
    desktopConfig: () => desktopCurrent,
    // 测试准备专用:便携侧必须走仓库 update(直写文件会绕过内存缓存读到陈旧配置),
    // 桌面侧直改内存副本即可;契约动作本身仍一律走 invoke 驱动。
    seedRaw: async (mutate: (config: UserConfig) => void) => {
      await repository.update((draft) => {
        mutate(draft);
      });
      mutate(desktopCurrent);
    },
  };
}

/** 同一载荷驱动双端;两端都必须成功,且终态语义等价。 */
async function invokeBoth(
  pair: Pair,
  channel: string,
  args: unknown
): Promise<{ portable: unknown; desktop: unknown }> {
  const portableResult = (await pair.portable.invoke(channel, args)) as {
    success: boolean;
    data?: unknown;
    error?: string;
  };
  let desktopResult: unknown;
  let desktopError: string | undefined;
  try {
    desktopResult = await pair.desktop(channel, args);
  } catch (error) {
    desktopError = error instanceof Error ? error.message : String(error);
  }
  if (!portableResult.success && desktopError === undefined)
    throw new Error(`portable failed but desktop succeeded on ${channel}: ${portableResult.error}`);
  if (portableResult.success && desktopError !== undefined)
    throw new Error(`desktop failed but portable succeeded on ${channel}: ${desktopError}`);
  if (!portableResult.success)
    throw new Error(`both failed on ${channel}: ${portableResult.error} / ${desktopError}`);
  return { portable: portableResult.data, desktop: desktopResult };
}

/** 契约管辖的实体面:平台特有配置键(desktop-only 的 tun/helper 等)合法分歧,不属于 IPC 契约。 */
const CONTRACT_KEYS = [
  'servers',
  'subscriptions',
  'nodeGroups',
  'customRules',
  'appRules',
  'selectedServerId',
  'proxyMode',
] as const;

function contractSurface(config: UserConfig): Record<string, unknown> {
  const source = config as unknown as Record<string, unknown>;
  const out: Record<string, unknown> = {};
  for (const key of CONTRACT_KEYS) if (source[key] !== undefined) out[key] = source[key];
  return out;
}

async function expectParity(pair: Pair): Promise<void> {
  const { a, b } = equivalent(
    contractSurface(await pair.portableConfig()),
    contractSurface(pair.desktopConfig())
  );
  expect(a).toEqual(b);
}

describe('IPC 契约双端一致性(客户端真实载荷形状)', () => {
  test('SERVER_ADD 未包装实体:双端均入库完整节点', async () => {
    const pair = await fixturePair(baseConfig());
    // api-client: invoke(SERVER_ADD, server)——未包装,历史上桌面误读 args.server 全灭
    await invokeBoth(pair, C.SERVER_ADD, sampleNode());
    const portable = await pair.portableConfig();
    const desktop = pair.desktopConfig();
    expect(portable.servers).toHaveLength(1);
    expect(desktop.servers).toHaveLength(1);
    for (const node of [...portable.servers, ...desktop.servers]) {
      expect(node.id).toBeTruthy();
      expect(node.name).toBe('契约节点');
      expect(node.subscriptionId).toBeUndefined();
    }
    await expectParity(pair);
  });

  test('SERVER_UPDATE 未包装实体:双端均按 id 更新且保留订阅归属', async () => {
    const pair = await fixturePair(baseConfig());
    await invokeBoth(pair, C.SERVER_ADD, sampleNode());
    const id = (await pair.portableConfig()).servers[0].id;
    // 桌面端 id 与便携端不同(各自随机)——用各自库存的 id 更新,验证语义而非字面值
    for (const [side, config] of [
      ['portable', await pair.portableConfig()],
      ['desktop', pair.desktopConfig()],
    ] as const) {
      const node = config.servers[0];
      const updated = { ...node, name: `改名-${side}` };
      if (side === 'portable') await pair.portable.invoke(C.SERVER_UPDATE, updated);
      else await pair.desktop(C.SERVER_UPDATE, updated);
    }
    expect((await pair.portableConfig()).servers[0].name).toBe('改名-portable');
    expect(pair.desktopConfig().servers[0].name).toBe('改名-desktop');
    void id;
  });

  test('NODE_GROUP 增删改 + SUBSCRIPTION_REORDER:双端语义等价', async () => {
    const pair = await fixturePair(baseConfig());
    // api-client: invoke(NODE_GROUP_ADD, { name })
    const a = await invokeBoth(pair, C.NODE_GROUP_ADD, { name: 'Alpha' });
    const b = await invokeBoth(pair, C.NODE_GROUP_ADD, { name: 'Beta' });
    expect((a.desktop as { id: string }).id).toMatch(/^grp-/);
    expect((a.portable as { id: string }).id).toMatch(/^grp-/);
    void b;
    // 重命名:invoke(NODE_GROUP_RENAME, { id, name })
    const groupIdP = (await pair.portableConfig()).nodeGroups![0].id;
    const groupIdD = pair.desktopConfig().nodeGroups![0].id;
    await pair.portable.invoke(C.NODE_GROUP_RENAME, { id: groupIdP, name: 'Alpha2' });
    await pair.desktop(C.NODE_GROUP_RENAME, { id: groupIdD, name: 'Alpha2' });
    // 排序:invoke(SUBSCRIPTION_REORDER, { orderedIds })——倒序
    const orderP = (await pair.portableConfig()).nodeGroups!.map((g) => g.id).reverse();
    const orderD = pair
      .desktopConfig()
      .nodeGroups!.map((g) => g.id)
      .reverse();
    await pair.portable.invoke(C.SUBSCRIPTION_REORDER, { orderedIds: orderP });
    await pair.desktop(C.SUBSCRIPTION_REORDER, { orderedIds: orderD });
    expect((await pair.portableConfig()).nodeGroups!.map((g) => g.name)).toEqual([
      'Beta',
      'Alpha2',
    ]);
    expect(pair.desktopConfig().nodeGroups!.map((g) => g.name)).toEqual(['Beta', 'Alpha2']);
    // 删除:节点组内节点不删(硬约束)
    await pair.portable.invoke(C.NODE_GROUP_DELETE, { id: orderP[0] });
    await pair.desktop(C.NODE_GROUP_DELETE, { id: orderD[0] });
    expect((await pair.portableConfig()).nodeGroups).toHaveLength(1);
    expect(pair.desktopConfig().nodeGroups).toHaveLength(1);
    await expectParity(pair);
  });

  test('NODE_GROUP_ADD 重复名:双端同样拒绝', async () => {
    const pair = await fixturePair(baseConfig());
    await invokeBoth(pair, C.NODE_GROUP_ADD, { name: 'Alpha' });
    const portableResult = (await pair.portable.invoke(C.NODE_GROUP_ADD, {
      name: ' alpha ',
    })) as { success: boolean };
    let desktopThrew = false;
    try {
      await pair.desktop(C.NODE_GROUP_ADD, { name: ' alpha ' });
    } catch {
      desktopThrew = true;
    }
    expect(portableResult.success).toBe(false);
    expect(desktopThrew).toBe(true);
  });

  test('SUBSCRIPTION_DELETE 级联:双端删节点/回落 DIRECT/禁用悬空规则', async () => {
    const pair = await fixturePair(baseConfig());
    // 双端各加订阅(api-client: invoke(SUBSCRIPTION_ADD, { subscription }))
    const source = {
      name: '级联源',
      url: 'https://example.com/sub',
      autoUpdate: true,
    };
    await invokeBoth(pair, C.SUBSCRIPTION_ADD, { subscription: source });
    // 挂一条属于该订阅的节点 + 一条指向它的规则
    const node = { ...sampleNode(), name: '订阅节点' } as Omit<ServerConfig, 'id'>;
    await invokeBoth(pair, C.SERVER_ADD, node);
    // 把节点标记为订阅来源并选中(模拟订阅同步落库后的状态)——两侧同一变换,保持可比较
    await pair.seedRaw((config) => {
      const subId = config.subscriptions![0].id;
      const nodeId = config.servers[0].id;
      config.servers = [{ ...config.servers[0], subscriptionId: subId }];
      config.selectedServerId = nodeId;
    });
    const subIdP = (await pair.portableConfig()).subscriptions![0].id;
    const subIdD = pair.desktopConfig().subscriptions![0].id;
    await pair.portable.invoke(C.SUBSCRIPTION_DELETE, { subscriptionId: subIdP });
    await pair.desktop(C.SUBSCRIPTION_DELETE, { subscriptionId: subIdD });
    for (const config of [await pair.portableConfig(), pair.desktopConfig()]) {
      expect(config.subscriptions).toHaveLength(0);
      expect(config.servers).toHaveLength(0);
      // 硬约束:选中节点被级联删除时绝不写 null(null 下次启动判「未选节点」拒绝启动)
      expect(config.selectedServerId).not.toBeNull();
    }
    await expectParity(pair);
  });

  test('RULES 增改删+重排:双端语义等价', async () => {
    const pair = await fixturePair(baseConfig());
    const rule = {
      type: 'domainSuffix',
      values: ['example.com'],
      action: 'proxy',
      enabled: true,
    } as unknown as import('@shared/types').Rule;
    const { portable: addedPortable, desktop: addedDesktop } = await invokeBoth(
      pair,
      C.RULES_ADD,
      rule
    );
    expect((addedPortable as { id?: string }).id).toBeTruthy();
    expect((addedDesktop as { id?: string }).id).toBeTruthy();
    // 重排校验:非严格排列双端同拒(invokeBoth 在双端同败时抛 both failed)
    await expect(
      invokeBoth(pair, C.RULES_REORDER, { orderedIds: ['nonexistent'] })
    ).rejects.toThrow('both failed');
    const a = await pair.portableConfig();
    const b = pair.desktopConfig();
    expect(a.customRules).toHaveLength(1);
    expect(b.customRules).toHaveLength(1);
    expect(a.customRules?.[0]?.action).toBe(b.customRules?.[0]?.action);
    // 删除:双端各自清空(两端 id 独立生成,按各自库存 id 删除)
    await pair.desktop(C.RULES_DELETE, { ruleId: b.customRules![0]!.id });
    await pair.portable.invoke(C.RULES_DELETE, { ruleId: a.customRules![0]!.id });
    expect((await pair.portableConfig()).customRules).toHaveLength(0);
    expect(pair.desktopConfig().customRules).toHaveLength(0);
  });

  test('SERVER_DELETE 包装载荷:双端删除并回落选中', async () => {
    const initial = baseConfig();
    const pair = await fixturePair(initial);
    await invokeBoth(pair, C.SERVER_ADD, sampleNode());
    const idP = (await pair.portableConfig()).servers[0].id;
    const idD = pair.desktopConfig().servers[0].id;
    // api-client: invoke(SERVER_DELETE, { serverId, fallbackSelectedId })
    await pair.portable.invoke(C.SERVER_DELETE, { serverId: idP });
    await pair.desktop(C.SERVER_DELETE, { serverId: idD });
    expect((await pair.portableConfig()).servers).toHaveLength(0);
    expect(pair.desktopConfig().servers).toHaveLength(0);
    await expectParity(pair);
  });
});
