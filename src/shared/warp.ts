/**
 * Cloudflare WARP 协议常量与设备注销纯逻辑（无网络）——供主进程 WarpService / WarpDeregisterQueue 调用、单测覆盖。
 * WARP 即 WireGuard：节点可手按普通 WireGuard 添加（注册/升 license 链路因渲染端从未接线已随死 IPC 面拆除）。
 *
 * 版本串说明：Cloudflare 按客户端发版滚动 API 版本，path 段(version)与 CF-Client-Version 必须配对，
 * 旧串会被服务端拒。故做成常量、可被 WarpService 覆盖重试。
 */

/** 注册端点与请求头默认值（可被 WarpService 调用方覆盖以应对版本漂移）。 */
export const WARP_API_BASE = 'https://api.cloudflareclient.com';
export const WARP_API_VERSION = 'v0a2158';
export const WARP_CLIENT_VERSION = 'a-7.21-0721';
export const WARP_USER_AGENT = 'okhttp/3.12.1';

/** WARP 端点域名锚点：WARP 节点的 endpoint 均属此域（engage / 162.159.x 走 *.cloudflareclient.com）。 */
export const WARP_ENDPOINT_DOMAIN = 'cloudflareclient.com';

/**
 * 判定 WireGuard 节点是否为 Cloudflare WARP。**鲁棒**：新节点带自删凭据 `warpDevice`，但**旧/导入的 WARP 节点无此标记**
 * → 必须同时按端点域名（`*.cloudflareclient.com`）兜底，否则旧 WARP 漏判（真机实证：旧 WARP 节点 `warpDevice` 缺失，
 * 致接入模式/子网路由该隐藏未隐藏、且 system 误判可触发 `Connect: resource busy`）。供 builder 接入模式否决
 * （meshUsesSystemInterface）、WG 表单只读/隐藏组网、列表角标共用单一真值。
 */
export function isWarpServer(server: {
  protocol?: string;
  address?: string;
  wireguardSettings?: { warpDevice?: unknown } | null;
}): boolean {
  if (server.protocol?.toLowerCase() !== 'wireguard') return false;
  if (server.wireguardSettings?.warpDevice) return true;
  return (server.address || '').toLowerCase().includes(WARP_ENDPOINT_DOMAIN);
}

// ── 设备注销 / 待注销队列（纯逻辑，网络/文件 IO 在 WarpService / WarpDeregisterQueue） ──────────────

/**
 * 注销重试阈值（常量化便于调）。
 * 主阈值按「入队年龄」而非次数——重试等的是网络恢复（wall-clock 量纲），次数随开 app 频率漂移不可比。
 */
export const WARP_DEREGISTER_MAX_AGE_MS = 7 * 24 * 60 * 60 * 1000; // 7 天未成功 → 放弃（孤儿零计费）
export const WARP_DEREGISTER_MAX_QUEUE = 100; // 队列条数上限，超则丢最旧 + 日志（防 register-loop 撑爆）
export const WARP_DEREGISTER_MAX_PER_DRAIN = 10; // 单次 drain 至多处理条数（避免启动 hammer CF / 触 1020）

/** 待注销队列条目（落 <userData>/warp/pending-deregister.json）。token=自删凭据，与 privateKey 同脱敏。 */
export interface PendingDeregisterEntry {
  deviceId: string;
  token: string;
  enqueuedAt: number; // Date.now()，按年龄判超时
}

/**
 * 构造注销请求（纯函数，无网络）。裸 DELETE /{version}/reg/{deviceId} + Bearer token + 同 register 的
 * UA/CF-Client-Version（TLS1.2/okhttp 指纹在 WarpService，否则 1020）。
 * 实测：自删走裸 /reg/{id}（非 .../account/reg/{id}——那是登录账户删绑定设备、自删返 401）→ 204；再删 404。
 */
export function buildUnregisterRequest(
  version: string,
  deviceId: string,
  token: string
): { url: string; headers: Record<string, string> } {
  return {
    url: `${WARP_API_BASE}/${version}/reg/${deviceId}`,
    headers: {
      'User-Agent': WARP_USER_AGENT,
      'CF-Client-Version': WARP_CLIENT_VERSION,
      Authorization: `Bearer ${token}`,
      Accept: 'application/json',
    },
  };
}

/** 注销结果分类：done=出队（已注销/别处已销）；drop=出队（凭据死，重试纯浪费）；retry=留队消耗重试预算。 */
export type DeregisterResult = 'done' | 'drop' | 'retry';

/**
 * 注销失败分类（纯函数）。status=null 表网络失败/超时（无 HTTP 状态）。
 *  - 204 / 404 → done（404=别处已销，视作成功）
 *  - 401 / 403 → drop（token 失效/被拒，重试死 token 纯浪费）
 *  - 网络失败/超时(null) / 5xx / 400 / 含 1020 → retry（暂时不可达 / 待 app 升级版本串）
 *  - 其它未知 4xx → drop（非暂时性，重试无收益；保守不无限占预算）
 */
export function classifyDeregisterResult(status: number | null, err?: unknown): DeregisterResult {
  // 网络失败 / 超时：无 HTTP 状态 → 暂时不可达，重试。
  if (status == null) return 'retry';
  if (status === 204 || status === 404) return 'done'; // definitive success，优先于一切
  // Cloudflare WAF 1020（版本串失效）常以 403 携带 body code 1020 返回——这是「待 app 升级版本串」信号，
  // 须**优先于** 401/403 的 drop 判定（否则被误当 token 死而放弃）。err 文本含 1020 一律 retry（升级后恢复）。
  if (err != null && String((err as { message?: unknown })?.message ?? err).includes('1020')) {
    return 'retry';
  }
  if (status === 401 || status === 403) return 'drop'; // token 失效/被拒，重试死 token 纯浪费
  if (status >= 500) return 'retry';
  if (status === 400) return 'retry';
  // 其它未知 4xx：非暂时性，drop（不无限占重试预算）。
  return 'drop';
}

/**
 * 入队（纯函数）：追加新条目，受 WARP_DEREGISTER_MAX_QUEUE 护栏——超上限丢最旧（FIFO）。
 * 返回 { queue, dropped }：dropped=被挤掉的最旧条目（供调用方日志，只打 deviceId 前缀）。
 */
export function enqueuePendingDeregister(
  queue: PendingDeregisterEntry[],
  entry: PendingDeregisterEntry
): { queue: PendingDeregisterEntry[]; dropped: PendingDeregisterEntry[] } {
  const next = [...queue, entry];
  const dropped: PendingDeregisterEntry[] = [];
  while (next.length > WARP_DEREGISTER_MAX_QUEUE) {
    const old = next.shift();
    if (old) dropped.push(old);
  }
  return { queue: next, dropped };
}

/** 单条 drain 计划：超龄 expire（不调网络直接 drop）/ 在龄 eligible（调 unregister）。 */
export interface DrainPlanItem {
  entry: PendingDeregisterEntry;
  action: 'expire' | 'eligible';
}

/**
 * drain 计划（纯函数，无 IO）：按年龄分流 + 截断到 MAX_PER_DRAIN。
 *  - 年龄 > MAX_AGE_MS → expire（放弃，warn 后出队，不调网络）
 *  - 否则 → eligible（本次调 unregister）；eligible 至多取前 MAX_PER_DRAIN 条，余下顺延下个触发点
 * expired 不占 MAX_PER_DRAIN 预算（不调网络）。返回 plan（本次处理）+ deferred（本次不动、留队）。
 */
export function planDeregisterDrain(
  queue: PendingDeregisterEntry[],
  now: number
): { plan: DrainPlanItem[]; deferred: PendingDeregisterEntry[] } {
  const plan: DrainPlanItem[] = [];
  const deferred: PendingDeregisterEntry[] = [];
  let eligibleCount = 0;
  for (const entry of queue) {
    if (now - entry.enqueuedAt > WARP_DEREGISTER_MAX_AGE_MS) {
      plan.push({ entry, action: 'expire' });
    } else if (eligibleCount < WARP_DEREGISTER_MAX_PER_DRAIN) {
      plan.push({ entry, action: 'eligible' });
      eligibleCount += 1;
    } else {
      deferred.push(entry);
    }
  }
  return { plan, deferred };
}
