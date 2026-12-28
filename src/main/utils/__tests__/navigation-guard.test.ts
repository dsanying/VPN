import { isAllowedAppNavigation, isSameOriginHttpUrl } from '../navigation-guard';

describe('navigation-guard', () => {
  it('file 内容：仅同 host+path 允许，跨文件/跨协议拒绝', () => {
    const base = 'file:///opt/app/renderer/index.html';
    expect(isAllowedAppNavigation('file:///opt/app/renderer/index.html#/settings', base)).toBe(
      true
    );
    expect(isAllowedAppNavigation('file:///opt/app/renderer/other.html', base)).toBe(false);
    expect(isAllowedAppNavigation('https://evil.example/', base)).toBe(false);
    expect(isAllowedAppNavigation('javascript:alert(1)', base)).toBe(false);
  });

  it('dev http 内容：同 origin 允许，跨 origin/协议拒绝', () => {
    const base = 'http://localhost:5173';
    expect(isAllowedAppNavigation('http://localhost:5173/settings', base)).toBe(true);
    expect(isAllowedAppNavigation('http://localhost:5174/', base)).toBe(false);
    expect(isAllowedAppNavigation('https://localhost:5173/', base)).toBe(false);
    expect(isAllowedAppNavigation('file:///etc/passwd', base)).toBe(false);
  });

  it('非法 URL 拒绝', () => {
    expect(isAllowedAppNavigation('not a url', 'file:///x')).toBe(false);
    expect(isAllowedAppNavigation('https://example.com', 'not a url')).toBe(false);
  });

  it('dashboard 同源检查仅接受同源 http(s)', () => {
    const origin = 'http://127.0.0.1:9090';
    expect(isSameOriginHttpUrl('http://127.0.0.1:9090/dashboard/?x=1', origin)).toBe(true);
    expect(isSameOriginHttpUrl('http://127.0.0.1:9091/dashboard/', origin)).toBe(false);
    expect(isSameOriginHttpUrl('http://127.0.0.1:9090.evil.example/', origin)).toBe(false);
    expect(isSameOriginHttpUrl('file:///dashboard/', origin)).toBe(false);
  });
});
