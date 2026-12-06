import type { ServerConfig } from './types';
import { isServerComplete } from './server-completeness';

/**
 * 新建自建节点的唯一规范化实现:桌面 IPC 处理器与便携(Android/无头)运行时共用——
 * 强制重新生成 id(杜绝与存量/批内撞 id)、剥离 subscriptionId/providerName(恒为自建,可编辑可删除)、
 * 补齐时间戳、isServerComplete 门控(不完整节点不入库,错误直抛构成用户可见通知)。
 */
export function normalizeNewServer(
  source: Omit<ServerConfig, 'id'>,
  now = new Date().toISOString()
): ServerConfig {
  const node = {
    ...structuredClone(source),
    id: crypto.randomUUID(),
    subscriptionId: undefined,
    providerName: undefined,
    createdAt: (source as ServerConfig).createdAt ?? now,
    updatedAt: now,
  } as ServerConfig;
  if (!isServerComplete(node)) throw new Error('Incomplete node configuration');
  return node;
}
