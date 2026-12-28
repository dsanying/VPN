import type { SubscriptionConfig } from './types';

type Usage = NonNullable<SubscriptionConfig['userInfo']>;

/**
 * 「上游未下发节点」的分层判定（项目通用，禁止面向任何供应商的格式/字段/文案编码）：
 *
 *  - 决策层（本模块）：只依赖两类跨供应商标准信号——
 *      ① 解析器的结构化结论 EmptySubscriptionContentError（所有格式解析完仍 0 节点这一事实，
 *         与响应长什么样无关：空信封 / HTML 登录页 / 纯文本报错 / 空 body 都汇入同一出口）；
 *      ② subscription-userinfo 响应头（机场行业事实标准）推断最可能原因。
 *  - 展示层（subscription-sync-error）：供应商自己的报错文案经脱敏预览 + 通用键名提取呈现，
 *    永不参与分支判定。
 */

/** 解析失败上下文（挂在 Error 上随异常传递；宿主持久化/展示时读取，不参与逻辑）。 */
export interface ParseFailureContext {
  /** 脱敏后的响应体预览（订阅同步诊断用）。 */
  bodyPreview?: string;
  /** 从响应体按行业通用键名提取的人类可读消息（仅展示）。 */
  upstreamMessage?: string;
}

export type UpstreamEmptyReason = 'quota-exhausted' | 'expired' | 'suspended';

/** 解析器结构化结论：本次响应内容经全部分支（JSON/YAML/URL/Base64）解析后不含任何可用节点。 */
export class EmptySubscriptionContentError extends Error implements ParseFailureContext {
  bodyPreview?: string;
  upstreamMessage?: string;
  constructor(message: string) {
    super(message);
    this.name = 'EmptySubscriptionContentError';
  }
}

/** 解析失败上下文（挂在 Error 上随异常传递；宿主持久化/展示时读取，不参与逻辑）。 */
export interface ParseFailureContext {
  /** 脱敏后的响应体预览（订阅同步诊断用）。 */
  bodyPreview?: string;
  /** 从响应体按行业通用键名提取的人类可读消息（仅展示）。 */
  upstreamMessage?: string;
}

/** 语义化上游空响应：reason 来自标准用量头推断，message 面向用户并带恢复路径。 */
export class UpstreamEmptyError extends Error implements ParseFailureContext {
  readonly reason: UpstreamEmptyReason;
  bodyPreview?: string;
  upstreamMessage?: string;
  constructor(reason: UpstreamEmptyReason, message: string, options?: { cause?: unknown }) {
    super(message, options);
    this.name = 'UpstreamEmptyError';
    this.reason = reason;
  }
}

/** 用量（标准头字段）→ 最可能原因的纯推断；都不满足时归为账户状态异常。 */
export function upstreamEmptyReason(usage: Usage | undefined): UpstreamEmptyReason {
  if (usage) {
    const used =
      usage.used ??
      (usage.upload !== undefined && usage.download !== undefined
        ? usage.upload + usage.download
        : undefined);
    if (
      typeof usage.total === 'number' &&
      usage.total > 0 &&
      used !== undefined &&
      used >= usage.total
    )
      return 'quota-exhausted';
    if (typeof usage.expire === 'number' && usage.expire > 0 && usage.expire * 1000 < Date.now())
      return 'expired';
  }
  return 'suspended';
}

export function upstreamEmptyMessage(reason: UpstreamEmptyReason): string {
  switch (reason) {
    case 'quota-exhausted':
      return '上游未下发任何节点：套餐流量已用尽，续费或等待流量重置后同步即可恢复';
    case 'expired':
      return '上游未下发任何节点：订阅已过期，续费后同步即可恢复';
    case 'suspended':
      return '上游未下发任何节点：请确认套餐状态（流量、有效期、账户是否正常）';
  }
}

/** JSON 顶层可识别的节点容器键（sing-box / Clash / Xray / 通用 servers 形态）。 */
const NODE_CONTAINER_KEYS = [
  'outbounds',
  'proxies',
  'proxy-providers',
  'servers',
  'configs',
] as const;

/** 常见 API 包装层键（行业惯例：data/content/result），仅在顶层无节点容器时探一层。 */
const WRAPPER_KEYS = ['data', 'content', 'result'] as const;

function hasNodeContainer(value: unknown): boolean {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
  return NODE_CONTAINER_KEYS.some((key) => key in value);
}

/**
 * 包装层解包（结构归纳，非供应商编码）：顶层 JSON 无节点容器、但其 data/content/result
 * 单层下挂着节点容器（机场把 Clash/sing-box 配置包进 API 信封的通用形态）→ 返回该层的
 * JSON 文本交解析器；其余情况（含普通配置、URL 列表、无容器信封）返回 undefined 走原解析。
 * 只探一层，不做递归猜测。
 */
export function unwrapNestedContainer(trimmed: string): string | undefined {
  trimmed = trimmed.replace(/^\uFEFF+/, '');
  if (trimmed.length === 0 || trimmed.length > 64 * 1024) return undefined;
  if (!trimmed.startsWith('{')) return undefined;
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    return undefined;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
  if (hasNodeContainer(parsed)) return undefined;
  for (const key of WRAPPER_KEYS) {
    const inner = (parsed as Record<string, unknown>)[key];
    if (hasNodeContainer(inner)) return JSON.stringify(inner);
  }
  return undefined;
}

/**
 * 宿主在解析阶段失败后调用：结构化空内容 + 标准用量头 → 语义化原因。
 * 非「空内容」错误原样返回（网络失败等不属于本层）；suspended 时保留解析器结构化原文并追加指引，
 * 命中流量/过期等确定性原因时以语义化文案为主消息。供应商特有文案永不参与判定。
 */
export function enrichUpstreamEmpty(error: unknown, usage: Usage | undefined): Error {
  if (!(error instanceof EmptySubscriptionContentError)) {
    return error instanceof Error ? error : new Error(String(error));
  }
  const reason = upstreamEmptyReason(usage);
  const message =
    reason === 'suspended'
      ? `${error.message}。${upstreamEmptyMessage(reason)}`
      : upstreamEmptyMessage(reason);
  const enriched = new UpstreamEmptyError(reason, message, { cause: error });
  if (error.bodyPreview) enriched.bodyPreview = error.bodyPreview;
  if (error.upstreamMessage) enriched.upstreamMessage = error.upstreamMessage;
  return enriched;
}
