/**
 * 订阅/导入文本入口归一化(跨平台兼容的关键):
 * - 剥 UTF-8 BOM(Windows 记事本「UTF-8 带 BOM」)——trim() 不去 U+FEFF,BOM 会让 JSON.parse 直接抛、
 *   让首个分享链接 startsWith(scheme) 误判、让 Clash 首行探针失配,症状就是「mac 能识别 Windows 不行」。
 * - CR/LF 折叠:Windows 剪贴板与文件是 \r\n,老式 Mac 文件是孤 \r;统一成 \n 后下游逐行解析不需要各自防御。
 * 在 ingestion 单点调用,下游所有分支(JSON/Clash/链接列表/Base64)共享收益。
 */
export function normalizeSubscriptionInput(text: string): string {
  return (text || '').replace(/^[\uFEFF]+/, '').replace(/\r\n?/g, '\n');
}

/** Host-independent encoding: identical UTF-8/Base64 semantics in Node and Android WebView. */
export function decodeBase64Utf8(value: string): string {
  const normalized = value
    .split('=')[0]
    .replace(/-/g, '+')
    .replace(/_/g, '/')
    .replace(/[^A-Za-z0-9+/]/g, '');
  const usable = normalized.length % 4 === 1 ? normalized.slice(0, -1) : normalized;
  const bytes = Uint8Array.from(atob(usable), (character) => character.charCodeAt(0));
  return new TextDecoder('utf-8', { ignoreBOM: true }).decode(bytes);
}
export function encodeBase64Utf8(value: string, urlSafe = false): string {
  const bytes = new TextEncoder().encode(value);
  let binary = '';
  for (const byte of bytes) binary += String.fromCharCode(byte);
  const encoded = btoa(binary);
  return urlSafe ? encoded.replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '') : encoded;
}
/** URL's IPv6 grammar, with Node-compatible scoped literals. No network lookup. */
export function isIpv6Literal(value: string): boolean {
  if (!value.includes(':') || value.includes('[') || value.includes(']')) return false;
  const [address, zone, ...rest] = value.split('%');
  if (rest.length || (zone !== undefined && !/^[0-9A-Za-z.:-]+$/.test(zone))) return false;
  try {
    return new URL(`http://[${address}]/`).hostname.startsWith('[');
  } catch {
    return false;
  }
}
