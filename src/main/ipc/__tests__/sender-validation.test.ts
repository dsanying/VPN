import { isTrustedIpcSenderUrl } from '../sender-validation';

describe('isTrustedIpcSenderUrl', () => {
  it('file: 本地应用内容可信', () => {
    expect(isTrustedIpcSenderUrl('file:///opt/app/renderer/index.html')).toBe(true);
  });

  it('开发期仅 dev server 同源可信，其它 http(s) 拒绝', () => {
    expect(isTrustedIpcSenderUrl('http://localhost:5173/', 'http://localhost:5173')).toBe(true);
    expect(isTrustedIpcSenderUrl('http://localhost:5173/x', 'http://localhost:5173')).toBe(true);
    expect(isTrustedIpcSenderUrl('http://localhost:5174/', 'http://localhost:5173')).toBe(false);
    expect(isTrustedIpcSenderUrl('https://evil.example/', 'http://localhost:5173')).toBe(false);
  });

  it('非开发期拒绝 http(s) 与 data:/about: 等来源', () => {
    expect(isTrustedIpcSenderUrl('http://localhost:5173/')).toBe(false);
    expect(isTrustedIpcSenderUrl('data:text/html,hi')).toBe(false);
    expect(isTrustedIpcSenderUrl('about:blank')).toBe(false);
    expect(isTrustedIpcSenderUrl('')).toBe(false);
    expect(isTrustedIpcSenderUrl(undefined)).toBe(false);
  });
});
