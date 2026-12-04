import type { SubscriptionConfig } from './types';

/** 上次同步失败的持久化诊断（挂在订阅记录上；成功同步/304 时由 commitSubscriptionResult 清除）。 */
export type SubscriptionSyncError = NonNullable<SubscriptionConfig['lastSyncError']>;

const MAX_MESSAGE_CHARS = 500;
const MAX_BODY_PREVIEW_CHARS = 240;
/** 预览只在正文头部取样，避免对超大响应做全量正则。 */
const BODY_PREVIEW_SAMPLE_CHARS = 4096;

/** 脱敏单条文本：URL（常含 token/节点凭据）整体打码 + 长 base64/hex 令牌打码。 */
function redactText(text: string): string {
  return text
    .replace(/\S*:\/\/\S*/g, '<redacted-url>')
    .replace(/[A-Za-z0-9+/_-]{32,}/g, '<redacted>');
}

function truncate(text: string, max: number): string {
  if ([...text].length <= max) return text;
  return `${[...text].slice(0, max).join('')}…`;
}

/**
 * 响应体预览脱敏：压缩空白、URL/长令牌打码、截断到 240 字符。
 * 目的：让「API 信封 / HTML 错误页 / 空正文」这类失败在 UI 可读，同时绝不把节点凭据带入配置或界面。
 */
export function sanitizeBodyPreview(content: string): string {
  const flat = content.slice(0, BODY_PREVIEW_SAMPLE_CHARS).replace(/\s+/g, ' ').trim();
  return truncate(redactText(flat), MAX_BODY_PREVIEW_CHARS);
}

/** 把响应体预览挂到解析错误上；首个写入者胜出（嵌套 provider 失败保留最内层预览）。 */
export function attachBodyPreview(error: unknown, content: string): void {
  const target = error as { bodyPreview?: string } | null;
  if (target && typeof target === 'object' && !target.bodyPreview) {
    target.bodyPreview = sanitizeBodyPreview(content);
  }
}

/**
 * 从响应体提取供应商的人类可读报错（仅展示，永不参与判定）。行业通用键名白名单：
 * `message` / `msg` / `error`（JSON 顶层或常见 API 信封内），加 HTML `<title>`。
 * 值必须是短文本（≤200 字符）；URL/长 token 已按 sanitizeBodyPreview 同规则脱敏。
 * 找不到 → 不挂（UI 只显示预览）。禁止在此添加任何具体供应商的专有字段。
 */
export function attachUpstreamMessage(error: unknown, content: string): void {
  const target = error as { upstreamMessage?: string } | null;
  if (!target || typeof target !== 'object' || target.upstreamMessage) return;
  const flat = content.slice(0, BODY_PREVIEW_SAMPLE_CHARS).trim();
  let found: string | undefined;
  if (flat.startsWith('{')) {
    try {
      const obj = JSON.parse(flat) as Record<string, unknown>;
      for (const key of ['message', 'msg', 'error']) {
        const value = obj[key];
        if (typeof value === 'string' && value.trim()) {
          found = value.trim();
          break;
        }
      }
    } catch {
      // 非 JSON：忽略
    }
  }
  if (!found) {
    const title = /<title>([^<]{1,200})<\/title>/i.exec(flat);
    if (title) found = title[1].trim();
  }
  if (found) {
    const redacted = redactText(found);
    target.upstreamMessage = truncate(redacted, 200);
  }
}

/** 任意抛出值 → 持久化诊断记录；空字段一律省略，message 兜底 String(error)。 */
export function buildLastSyncError(error: unknown, at: string): SubscriptionSyncError {
  const source = (error ?? {}) as {
    message?: unknown;
    httpStatus?: unknown;
    contentType?: unknown;
    bodyPreview?: unknown;
    upstreamMessage?: unknown;
  };
  const message =
    typeof source.message === 'string' && source.message
      ? source.message
      : String(error ?? 'unknown error');
  const httpStatus =
    typeof source.httpStatus === 'number' && Number.isFinite(source.httpStatus)
      ? source.httpStatus
      : undefined;
  const contentType = typeof source.contentType === 'string' ? source.contentType : undefined;
  const bodyPreview = typeof source.bodyPreview === 'string' ? source.bodyPreview : undefined;
  const upstreamMessage =
    typeof source.upstreamMessage === 'string' && source.upstreamMessage
      ? source.upstreamMessage
      : undefined;
  return {
    at,
    message: truncate(redactText(message), MAX_MESSAGE_CHARS),
    ...(httpStatus !== undefined ? { httpStatus } : {}),
    ...(contentType ? { contentType } : {}),
    ...(bodyPreview ? { bodyPreview } : {}),
    ...(upstreamMessage ? { upstreamMessage } : {}),
  };
}
