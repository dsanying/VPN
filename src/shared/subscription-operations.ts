import type { UserConfig, SubscriptionConfig } from './types';
import { DIRECT_SERVER_ID } from './direct-selection';

/**
 * 订阅校验与级联删除的唯一实现:桌面 IPC 处理器与便携(Android/无头)运行时共用,
 * 禁止两端各写一份语义漂移。全部为原地变更,调用方负责持久化/广播/非配置副作用。
 */

/** 订阅来源入库校验:http(s)、不带内嵌凭据(凭据进 URL 会泄进日志/分享)、名称非空白。 */
export function validateSubscriptionSource(source: { url?: unknown; name?: unknown }): URL {
  if (typeof source.name !== 'string' || !source.name.trim())
    throw new Error('Invalid subscription');
  let url: URL;
  try {
    url = new URL(typeof source.url === 'string' ? source.url : '');
  } catch {
    throw new Error('Invalid subscription');
  }
  if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password)
    throw new Error('Invalid subscription');
  return url;
}

/** 指向已删节点的规则统一处置:禁用并清除目标(不留启用的悬空规则欺骗用户)。 */
export function disableRulesTargeting(
  config: UserConfig,
  removedNodeIds: ReadonlySet<string>
): void {
  for (const rule of [...config.customRules, ...(config.appRules ?? [])])
    if (rule.targetServerId && removedNodeIds.has(rule.targetServerId)) {
      rule.enabled = false;
      delete rule.targetServerId;
    }
}

/**
 * 删除订阅的级联变更:移除订阅与其全部节点;选中节点被删时回落 DIRECT 哨兵
 * (绝不写 null——null 会在下次启动被判「未选节点」直接拒绝启动);悬空规则禁用。
 * 返回被移除的节点 id 集合,供调用方做非配置副作用清理(Tailscale state/WARP 注销等)。
 * 订阅不存在抛错。
 */
export function removeSubscriptionCascade(config: UserConfig, subscriptionId: string): Set<string> {
  if (!config.subscriptions?.some((sub) => sub.id === subscriptionId))
    throw new Error('Subscription not found');
  const removed = new Set(
    config.servers.filter((node) => node.subscriptionId === subscriptionId).map((node) => node.id)
  );
  config.subscriptions = config.subscriptions.filter((sub) => sub.id !== subscriptionId);
  config.servers = config.servers.filter((node) => !removed.has(node.id));
  if (config.selectedServerId && removed.has(config.selectedServerId))
    config.selectedServerId = DIRECT_SERVER_ID;
  disableRulesTargeting(config, removed);
  return removed;
}

/** 更新订阅的共享语义:createdAt 以库存为准(不允许客户端篡改),URL 变化清条件更新凭据。 */
export function mergeSubscriptionUpdate(
  stored: SubscriptionConfig,
  incoming: SubscriptionConfig
): SubscriptionConfig {
  validateSubscriptionSource(incoming);
  const next = { ...structuredClone(incoming), createdAt: stored.createdAt };
  if (next.url !== stored.url) {
    delete next.etag;
    delete next.lastModified;
  }
  return next;
}
