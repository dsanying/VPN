/**
 * IPC 发送方校验：只信任应用主窗口加载的本地内容（file: 或开发期 dev server 同源）。
 * 防止任何被导航到远端源/非预期窗口的渲染进程调用主进程 privileged IPC。
 */
export function isTrustedIpcSenderUrl(url: string | undefined, devUrl?: string): boolean {
  if (!url) return false;
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return false;
  }
  if (parsed.protocol === 'file:') return true;
  if (!devUrl) return false;
  try {
    const dev = new URL(devUrl);
    return parsed.protocol === dev.protocol && parsed.origin === dev.origin;
  } catch {
    return false;
  }
}
