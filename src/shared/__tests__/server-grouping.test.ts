import { groupServersBySubscription } from '../server-grouping';
import type { NodeGroupConfig, ServerConfig, SubscriptionConfig } from '../types';

const srv = (id: string, protocol: string, subscriptionId?: string): ServerConfig =>
  ({ id, name: id, protocol, address: '1.2.3.4', port: 1, subscriptionId }) as ServerConfig;

const sub = (id: string, name: string): SubscriptionConfig => ({ id, name }) as SubscriptionConfig;

describe('groupServersBySubscription（自建 / 组网 / 订阅 单一真值）', () => {
  it('自建拆出组网：endpoint(wireguard/tailscale) → mesh，其余 → manual；顺序 manual→mesh→sub', () => {
    const groups = groupServersBySubscription(
      [
        srv('v', 'vless'),
        srv('wg', 'wireguard'),
        srv('ts', 'tailscale'),
        srv('s1', 'vmess', 'subA'),
      ],
      [sub('subA', '订阅A')]
    );
    expect(groups.map((g) => g.id)).toEqual(['manual', 'mesh', 'subA']);
    expect(groups.find((g) => g.id === 'manual')!.servers.map((s) => s.id)).toEqual(['v']);
    const mesh = groups.find((g) => g.isMesh)!;
    expect(mesh.id).toBe('mesh');
    expect(mesh.servers.map((s) => s.id).sort()).toEqual(['ts', 'wg']);
    expect(groups.find((g) => g.id === 'subA')!.servers.map((s) => s.id)).toEqual(['s1']);
  });

  it('WARP(wireguard) 归组网，custom 归自建', () => {
    const groups = groupServersBySubscription([srv('warp', 'wireguard'), srv('c', 'custom')]);
    expect(groups.find((g) => g.isMesh)!.servers.map((s) => s.id)).toEqual(['warp']);
    expect(groups.find((g) => g.id === 'manual')!.servers.map((s) => s.id)).toEqual(['c']);
  });

  it('仅代理节点 → 无组网组；仅组网节点 → 无自建组', () => {
    expect(groupServersBySubscription([srv('v', 'vless')]).map((g) => g.id)).toEqual(['manual']);
    expect(groupServersBySubscription([srv('wg', 'wireguard')]).map((g) => g.id)).toEqual(['mesh']);
  });

  it('孤儿订阅节点(订阅已删) → 按协议并入自建/组网', () => {
    const groups = groupServersBySubscription(
      [srv('orphanWg', 'wireguard', 'gone'), srv('orphanV', 'vless', 'gone')],
      []
    );
    expect(groups.find((g) => g.isMesh)!.servers.map((s) => s.id)).toEqual(['orphanWg']);
    expect(groups.find((g) => g.id === 'manual')!.servers.map((s) => s.id)).toEqual(['orphanV']);
  });
});

test('管理与来源保留真实空订阅，不生成虚构的自建或组网组', () => {
  const subscriptions = [sub('empty', '空订阅')];
  expect(groupServersBySubscription([], subscriptions)).toEqual([]);
  expect(
    groupServersBySubscription([], subscriptions, { includeEmptySubscriptions: true }).map((g) => [
      g.id,
      g.servers.length,
    ])
  ).toEqual([['empty', 0]]);
});

test('有订阅归属的组网节点只属于对应订阅，删除最后一个独立节点后空组消失', () => {
  const subscriptions = [sub('subA', '订阅A')];
  const groups = groupServersBySubscription(
    [srv('wg', 'wireguard', 'subA'), srv('manual', 'vless')],
    subscriptions,
    { includeEmptySubscriptions: true }
  );
  expect(groups.map((g) => g.id)).toEqual(['manual', 'subA']);
  expect(groups[1].servers.map((s) => s.id)).toEqual(['wg']);
  expect(
    groupServersBySubscription([srv('wg', 'wireguard', 'subA')], subscriptions, {
      includeEmptySubscriptions: true,
    }).map((g) => g.id)
  ).toEqual(['subA']);
});

const grp = (id: string, name: string): NodeGroupConfig =>
  ({ id, name, createdAt: '2026-12-01T00:00:00Z' }) as NodeGroupConfig;

const srvIn = (id: string, protocol: string, groupId?: string): ServerConfig =>
  ({ id, name: id, protocol, address: '1.2.3.4', port: 1, groupId }) as ServerConfig;

describe('自定义节点组分组语义', () => {
  it('顺序：自建默认桶 → 各自定义组（nodeGroups 数组顺序）→ 组网 → 各订阅', () => {
    const groups = groupServersBySubscription(
      [
        srv('v', 'vless'),
        srvIn('g1a', 'vless', 'g1'),
        srvIn('g2a', 'vless', 'g2'),
        srv('wg', 'wireguard'),
        srv('s1', 'vmess', 'subA'),
      ],
      [sub('subA', '订阅A')],
      { nodeGroups: [grp('g1', '组一'), grp('g2', '组二')] }
    );
    expect(groups.map((g) => g.id)).toEqual(['manual', 'g1', 'g2', 'mesh', 'subA']);
    expect(groups.find((g) => g.id === 'g1')!.isCustomGroup).toBe(true);
    expect(groups.find((g) => g.id === 'g1')!.name).toBe('组一');
    expect(groups.find((g) => g.id === 'g1')!.servers.map((s) => s.id)).toEqual(['g1a']);
    expect(groups.find((g) => g.id === 'manual')!.servers.map((s) => s.id)).toEqual(['v']);
  });

  it('失效 groupId（指向已删组）→ 节点回落自建默认桶，不丢节点', () => {
    const groups = groupServersBySubscription(
      [srvIn('x', 'vless', 'gone'), srvIn('y', 'vless', 'g1')],
      [],
      { nodeGroups: [grp('g1', '组一')] }
    );
    expect(groups.find((g) => g.id === 'manual')!.servers.map((s) => s.id)).toEqual(['x']);
    expect(groups.find((g) => g.id === 'g1')!.servers.map((s) => s.id)).toEqual(['y']);
  });

  it('endpoint 协议节点即使带 groupId 也归组网，不参与自定义分组', () => {
    const groups = groupServersBySubscription([srvIn('wg', 'wireguard', 'g1')], [], {
      nodeGroups: [grp('g1', '组一')],
    });
    expect(groups.map((g) => g.id)).toEqual(['mesh']);
    expect(groups[0].servers.map((s) => s.id)).toEqual(['wg']);
  });

  it('空自定义组仅在 includeEmptySubscriptions 时出现；有节点的组恒出现', () => {
    const nodeGroups = [grp('g1', '组一'), grp('g2', '组二')];
    expect(
      groupServersBySubscription([srvIn('y', 'vless', 'g1')], [], { nodeGroups }).map((g) => g.id)
    ).toEqual(['g1']);
    expect(
      groupServersBySubscription([srvIn('y', 'vless', 'g1')], [], {
        nodeGroups,
        includeEmptySubscriptions: true,
      }).map((g) => [g.id, g.servers.length])
    ).toEqual([
      ['g1', 1],
      ['g2', 0],
    ]);
  });

  it('孤儿节点（subscriptionId 指向已删订阅）即使带 groupId 也并入自建桶，行为不变', () => {
    const orphan = { ...srvIn('o', 'vless', 'g1'), subscriptionId: 'gone-sub' } as ServerConfig;
    const groups = groupServersBySubscription([orphan], [], { nodeGroups: [grp('g1', '组一')] });
    expect(groups.map((g) => g.id)).toEqual(['manual']);
    expect(groups[0].servers.map((s) => s.id)).toEqual(['o']);
  });

  it('订阅节点不参与自定义分组（订阅归属不变）', () => {
    const inSub = { ...srvIn('s1', 'vless', 'g1'), subscriptionId: 'subA' } as ServerConfig;
    const groups = groupServersBySubscription([inSub], [sub('subA', '订阅A')], {
      nodeGroups: [grp('g1', '组一')],
      includeEmptySubscriptions: true,
    });
    expect(groups.find((g) => g.id === 'subA')!.servers.map((s) => s.id)).toEqual(['s1']);
    expect(groups.find((g) => g.id === 'g1')!.servers).toEqual([]);
  });
});
