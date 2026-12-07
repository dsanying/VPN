import type { NodeGroupConfig, ServerConfig, SubscriptionConfig } from './types';
import { isEndpointProtocol } from './endpoint-routes';
import { isSubscriptionNotice } from './subscription-notice';

/**
 * 节点分组（自建 + 自定义组 + 组网 + 各订阅），供托盘菜单 / 节点选择器 / 节点列表页 tab / 任意需要「分组」展示处共用，
 * **单一真值**——杜绝各处各自分组导致「列表页归组网、下拉/托盘归自建」的口径漂移。
 */
export interface ServerGroup {
  /** 'manual' / 'mesh' / 订阅 id / 自定义组 id */
  id: string;
  /** 订阅组=订阅名、自定义组=组名（直接展示）；自建/组网组=占位 'manual'/'mesh'，**消费方一律按 isManual/isMesh 本地化、不读 name**。 */
  name: string;
  isManual: boolean;
  /** 组网组（WireGuard/WARP/Tailscale 等 endpoint 协议）：调用方本地化为「组网」。 */
  isMesh?: boolean;
  /** 自定义节点组：name 即组名直接展示，不做本地化占位。 */
  isCustomGroup?: boolean;
  servers: ServerConfig[];
}

/**
 * 把节点按归属分组：自建（无 subscriptionId，或 subscriptionId 指向已删订阅的孤儿）按自定义组归属拆分，
 * 再按 endpoint 协议（WireGuard/WARP/Tailscale）拆出**组网**独立成组；其后每个订阅一组。空组省略，
 * 管理与来源筛选可通过 includeEmptySubscriptions 保留已登记但暂无节点的订阅/自定义组；自建/组网仍仅在有节点时出现。
 * 顺序：自建默认桶 → 各自定义组（与 nodeGroups 入参一致）→ 组网 → 各订阅（与订阅入参一致）。
 * endpoint 协议节点恒归组网，即使携带 groupId 也忽略（mesh 拆分优先级更高）。
 */
export function groupServersBySubscription(
  servers: ServerConfig[],
  subscriptions: SubscriptionConfig[] = [],
  options: { includeEmptySubscriptions?: boolean; nodeGroups?: NodeGroupConfig[] } = {}
): ServerGroup[] {
  const knownIds = new Set(subscriptions.map((s) => s.id));
  const nodeGroups = options.nodeGroups ?? [];
  const knownGroupIds = new Set(nodeGroups.map((g) => g.id));
  const groups: ServerGroup[] = [];

  // 订阅通知伪节点（「剩余流量：xx」等机场账户通知伪装成的节点）在此单一真值内统一剔除——
  // 此前靠各消费点自行过滤，托盘菜单/规则目标下拉漏过滤，用户能把「剩余流量」选为出口。
  const real = servers.filter((s) => !isSubscriptionNotice(s.name));
  // 自建 = 无归属 或 归属订阅已不存在（孤儿不丢，并入自建）；再按 endpoint 协议拆出「组网」。
  const manualAll = real.filter((s) => !s.subscriptionId || !knownIds.has(s.subscriptionId));
  const nonEndpoint = manualAll.filter((s) => !isEndpointProtocol(s.protocol));
  const mesh = manualAll.filter((s) => isEndpointProtocol(s.protocol));

  // 自定义组成员 = 无 subscriptionId 且 groupId 指向该组的非 endpoint 节点；孤儿（subscriptionId 指向已删订阅）
  // 行为不变——并入自建默认桶，不进自定义组（加载清洗也会剥除其 groupId，这里仍按语义兜底）。
  const inCustomGroup = (s: ServerConfig) =>
    !s.subscriptionId && !!s.groupId && knownGroupIds.has(s.groupId);

  // 自建默认桶 = 不进任何自定义组的非 endpoint 节点（无 subscriptionId 且无有效 groupId，或孤儿）。
  const manual = nonEndpoint.filter((s) => !inCustomGroup(s));
  if (manual.length > 0) {
    groups.push({ id: 'manual', name: 'manual', isManual: true, servers: manual });
  }

  // 各自定义组按 nodeGroups 数组顺序；空组仅在 includeEmptySubscriptions 时出现（管理页需要）。
  for (const group of nodeGroups) {
    const members = nonEndpoint.filter((s) => inCustomGroup(s) && s.groupId === group.id);
    if (members.length > 0 || options.includeEmptySubscriptions) {
      groups.push({
        id: group.id,
        name: group.name,
        isManual: false,
        isCustomGroup: true,
        servers: members,
      });
    }
  }

  if (mesh.length > 0) {
    groups.push({ id: 'mesh', name: 'mesh', isManual: false, isMesh: true, servers: mesh });
  }

  for (const sub of subscriptions) {
    const subServers = real.filter((s) => s.subscriptionId === sub.id);
    if (subServers.length > 0 || options.includeEmptySubscriptions) {
      groups.push({ id: sub.id, name: sub.name, isManual: false, servers: subServers });
    }
  }

  return groups;
}
