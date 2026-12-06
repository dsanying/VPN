import type { NodeGroupConfig, UserConfig } from './types';

/**
 * 节点组与订阅排序的唯一实现：桌面 IPC 处理器与便携(Android/无头)运行时都调用这里的纯函数,
 * 不允许两端各写一份语义漂移(历史上 SERVER_ADD 包装形状漂移导致桌面编辑节点自首次提交起全灭)。
 * 全部为原地变更,调用方负责持久化与变更广播;校验失败抛中文错误,直接构成用户可见通知。
 */

/** 空名/纯空白拒绝;trim 后大小写不敏感判重(excludeId 用于重命名时排除自身)。 */
export function validateNodeGroupName(
  config: UserConfig,
  name: unknown,
  excludeId?: string
): string {
  if (typeof name !== 'string' || !name.trim()) throw new Error('节点组名称不能为空');
  const trimmed = name.trim();
  const duplicate = (config.nodeGroups ?? []).some(
    (group) => group.id !== excludeId && group.name.trim().toLowerCase() === trimmed.toLowerCase()
  );
  if (duplicate) throw new Error(`节点组名称已存在: ${trimmed}`);
  return trimmed;
}

/** 新建组追加尾部并返回;调用方保证 config.nodeGroups 缺省时可初始化。 */
export function addNodeGroup(config: UserConfig, name: unknown): NodeGroupConfig {
  if (!config.nodeGroups) config.nodeGroups = [];
  const group: NodeGroupConfig = {
    id: `grp-${crypto.randomUUID()}`,
    name: validateNodeGroupName(config, name),
    createdAt: new Date().toISOString(),
  };
  config.nodeGroups.push(group);
  return group;
}

export function renameNodeGroup(config: UserConfig, id: unknown, name: unknown): void {
  if (typeof id !== 'string') throw new Error('Invalid node group id');
  const group = config.nodeGroups?.find((item) => item.id === id);
  if (!group) throw new Error(`节点组不存在: ${id}`);
  group.name = validateNodeGroupName(config, name, id);
}

/** 删除组不删节点——组内节点 groupId 清除、回落自建默认桶(不丢节点是硬约束)。 */
export function deleteNodeGroup(config: UserConfig, id: unknown): void {
  if (typeof id !== 'string') throw new Error('Invalid node group id');
  const index = config.nodeGroups?.findIndex((item) => item.id === id) ?? -1;
  if (index < 0) throw new Error(`节点组不存在: ${id}`);
  config.nodeGroups!.splice(index, 1);
  for (const server of config.servers) {
    if (server.groupId === id) delete server.groupId;
  }
}

/**
 * orderedIds 可混合自定义组 id 与订阅 id——按类型拆分,分别重排 nodeGroups 与 subscriptions
 * 两个数组(同一数组内语义:未知 id 忽略、缺失的追加尾部)。数组顺序即分组展示顺序
 * (自建/组网桶固定在前,不参与排序)。返回是否有实际变化(无变化调用方跳过写盘+广播)。
 */
export function reorderSubscriptionGroups(config: UserConfig, orderedIds: unknown): boolean {
  if (!Array.isArray(orderedIds) || orderedIds.some((id) => typeof id !== 'string')) {
    throw new Error('Invalid subscription order');
  }
  const ids = orderedIds as string[];
  const reorder = <T extends { id: string }>(items: T[] | undefined): T[] | undefined => {
    if (!items?.length) return items;
    const byId = new Map(items.map((item) => [item.id, item]));
    const reordered = ids.flatMap((id) => (byId.has(id) ? [byId.get(id)!] : []));
    for (const item of items) if (!ids.includes(item.id)) reordered.push(item);
    return items.some((item, index) => item !== reordered[index]) ? reordered : items;
  };
  const nextSubscriptions = reorder(config.subscriptions);
  const nextNodeGroups = reorder(config.nodeGroups);
  if (nextSubscriptions === config.subscriptions && nextNodeGroups === config.nodeGroups)
    return false;
  config.subscriptions = nextSubscriptions;
  config.nodeGroups = nextNodeGroups;
  return true;
}
