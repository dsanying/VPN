/**
 * 窗口导航边界纯函数：主窗口只允许停留在已加载的本地/开发源；dashboard 窗口只允许停留在本地 api 源。
 * 任何跨源导航/子窗口都交给系统浏览器（仅 http/https），避免带 preload 的窗口加载远端页面后暴露 IPC。
 */

/**
 * target 是否仍属于 allowedUrl 所在的应用内容：
 * - http(s)（dev server）：同 origin 即可（路径可随 dev server/路由变化）。
 * - file:（打包/热更渲染端）：同 host 且同 pathname（允许 query/hash 变化）。
 */
export function isAllowedAppNavigation(targetUrl: string, allowedUrl: string): boolean {
  let target: URL;
  let allowed: URL;
  try {
    target = new URL(targetUrl);
    allowed = new URL(allowedUrl);
  } catch {
    return false;
  }
  if (allowed.protocol === 'http:' || allowed.protocol === 'https:') {
    return target.protocol === allowed.protocol && target.origin === allowed.origin;
  }
  if (allowed.protocol === 'file:') {
    return (
      target.protocol === 'file:' &&
      target.host === allowed.host &&
      target.pathname === allowed.pathname
    );
  }
  return false;
}

/** target 是否与给定 http(s) origin 同源（用于本地 dashboard 窗口）。 */
export function isSameOriginHttpUrl(targetUrl: string, originUrl: string): boolean {
  let target: URL;
  let origin: URL;
  try {
    target = new URL(targetUrl);
    origin = new URL(originUrl);
  } catch {
    return false;
  }
  return (
    (target.protocol === 'http:' || target.protocol === 'https:') && target.origin === origin.origin
  );
}
