import {
  attachBodyPreview,
  attachUpstreamMessage,
  buildLastSyncError,
  sanitizeBodyPreview,
} from '../subscription-sync-error';

describe('subscription sync error diagnostics', () => {
  it('sanitizes body previews: collapses whitespace, redacts URLs and long tokens, truncates', () => {
    const body = `{"code":0,"message":"OK","data":null}\n\nnext: https://sub.example.com/token?auth=SECRETVALUE1234567890abcdefABCDEF\nvless://11111111-2222-3333-4444-555555555555@host:443?security=tls#${'x'.repeat(400)}`;
    const preview = sanitizeBodyPreview(body);
    expect(preview.startsWith('{"code":0,"message":"OK","data":null}')).toBe(true);
    expect(preview).not.toContain('example.com');
    expect(preview).not.toContain('SECRETVALUE');
    expect(preview).not.toContain('vless://');
    expect(preview).toContain('<redacted-url>');
    expect(preview.length).toBeLessThanOrEqual(241); // 240 chars + ellipsis
  });

  it('keeps short plain bodies intact without redaction', () => {
    expect(sanitizeBodyPreview('{"code":0,"message":"OK","data":null}')).toBe(
      '{"code":0,"message":"OK","data":null}'
    );
  });

  it('attachBodyPreview tags parse failures once and never overwrites an existing preview', () => {
    const error: Error & { bodyPreview?: string } = new Error('无法识别订阅格式');
    attachBodyPreview(error, 'bad body https://secret.example.com/x');
    const first = error.bodyPreview;
    expect(first).toContain('bad body');
    expect(first).not.toContain('secret.example.com');
    attachBodyPreview(error, 'second body that should be ignored');
    expect(error.bodyPreview).toBe(first);
  });

  it('attachUpstreamMessage extracts provider text via generic keys only, redacted', () => {
    const fromMessage: Error & { upstreamMessage?: string } = new Error('x');
    attachUpstreamMessage(fromMessage, '{"code":50,"message":"使用环境异常，请在客户端中使用"}');
    expect(fromMessage.upstreamMessage).toBe('使用环境异常，请在客户端中使用');

    const fromMsg: Error & { upstreamMessage?: string } = new Error('x');
    attachUpstreamMessage(fromMsg, '{"code":1,"msg":"套餐已过期"}');
    expect(fromMsg.upstreamMessage).toBe('套餐已过期');

    const fromError: Error & { upstreamMessage?: string } = new Error('x');
    attachUpstreamMessage(
      fromError,
      '{"error":"account suspended https://a.example.com/t?k=SECRETVALUE123456"}'
    );
    expect(fromError.upstreamMessage).toBe('account suspended <redacted-url>');

    const fromTitle: Error & { upstreamMessage?: string } = new Error('x');
    attachUpstreamMessage(fromTitle, '<html><title>Please log in</title></html>');
    expect(fromTitle.upstreamMessage).toBe('Please log in');

    const none: Error & { upstreamMessage?: string } = new Error('x');
    attachUpstreamMessage(none, '{"code":0,"data":null}');
    expect(none.upstreamMessage).toBeUndefined();
    attachUpstreamMessage(none, 'plain text without keys');
    expect(none.upstreamMessage).toBeUndefined();
  });

  it('builds a persisted diagnostic record, omitting empty optional fields', () => {
    const record = buildLastSyncError(
      Object.assign(new Error('拉取订阅失败: HTTP Error: 503 Service Unavailable'), {
        httpStatus: 503,
        contentType: 'text/html',
      }),
      '2026-11-30T01:21:21.000Z'
    );
    expect(record).toEqual({
      at: '2026-11-30T01:21:21.000Z',
      message: '拉取订阅失败: HTTP Error: 503 Service Unavailable',
      httpStatus: 503,
      contentType: 'text/html',
    });

    const minimal = buildLastSyncError('boom', '2026-11-30T01:21:21.000Z');
    expect(minimal.message).toBe('boom');
    expect(minimal.httpStatus).toBeUndefined();
    expect(minimal.contentType).toBeUndefined();
    expect(minimal.bodyPreview).toBeUndefined();
    expect(Object.keys(minimal)).toEqual(['at', 'message']);
  });
});
