/**
 * 用户可见的错误文本：只取异常消息本身，不把 `Error: ` 前缀带进界面。
 * 状态存储用原文，本地化交给展示层（translateLogMessage）。
 */
export function errorText(reason: unknown): string {
  if (reason instanceof Error) return reason.message || reason.name;
  if (typeof reason === 'string') return reason;
  try {
    return String(reason);
  } catch {
    return 'Unknown error';
  }
}
