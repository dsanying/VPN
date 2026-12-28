import {
  EmptySubscriptionContentError,
  enrichUpstreamEmpty,
  unwrapNestedContainer,
  upstreamEmptyReason,
  type ParseFailureContext,
} from '../subscription-upstream-empty';
import type { SubscriptionConfig } from '../types';

type Usage = NonNullable<SubscriptionConfig['userInfo']>;

describe('generic upstream-empty enrichment', () => {
  it('infers reason from standard usage header: exhausted quota first, then expiry, else suspended', () => {
    const exhausted: Usage = { upload: 1, download: 2, total: 3 };
    expect(upstreamEmptyReason(exhausted)).toBe('quota-exhausted');
    const expired: Usage = { upload: 1, download: 1, total: 100, expire: 1 };
    expect(upstreamEmptyReason(expired)).toBe('expired');
    expect(upstreamEmptyReason(undefined)).toBe('suspended');
    expect(upstreamEmptyReason({ total: 100 })).toBe('suspended');
  });

  it('enriches structured empty-content errors with reason and recovery path', () => {
    const error = new EmptySubscriptionContentError('无法识别订阅格式：…');
    const enriched = enrichUpstreamEmpty(error, {
      upload: 128858769458,
      download: 128858769457,
      total: 257717538915,
    });
    expect(enriched.message).toContain('上游未下发任何节点');
    expect(enriched.message).toContain('流量已用尽');
    expect(enriched.message).not.toContain('无法识别'); // 确定性原因以语义化文案为主消息
  });

  it('keeps parser detail and appends guidance only when the reason is inconclusive', () => {
    const error = new EmptySubscriptionContentError('无法识别订阅格式：既非 sing-box JSON…');
    const enriched = enrichUpstreamEmpty(error, undefined);
    expect(enriched.message).toContain('无法识别订阅格式');
    expect(enriched.message).toContain('请确认套餐状态');
  });

  it('carries display-layer context (preview, provider message) through enrichment', () => {
    const error: EmptySubscriptionContentError = new EmptySubscriptionContentError(
      '解析得到 0 个可用节点'
    );
    error.bodyPreview = '{"code":50,"message":"使用环境异常"}';
    error.upstreamMessage = '使用环境异常';
    const enriched = enrichUpstreamEmpty(error, undefined) as Error & ParseFailureContext;
    expect(enriched.bodyPreview).toBe('{"code":50,"message":"使用环境异常"}');
    expect(enriched.upstreamMessage).toBe('使用环境异常');
  });

  it('passes non-empty-content errors (network, size) through unchanged', () => {
    const network = new Error('HTTP Error: 503 Service Unavailable');
    expect(enrichUpstreamEmpty(network, undefined)).toBe(network);
    expect(enrichUpstreamEmpty('boom', undefined).message).toBe('boom');
  });

  it('unwrapNestedContainer opens one standard wrapper level only when it holds a node container', () => {
    const inner = JSON.stringify({
      proxies: [{ name: 'ok', type: 'vless', server: '1.2.3.4', port: 443, uuid: 'u' }],
    });
    expect(JSON.parse(unwrapNestedContainer(`{"code":0,"data":${inner}}`)!)).toEqual(
      JSON.parse(inner)
    );
    expect(JSON.parse(unwrapNestedContainer(`{"data":${inner}}`)!)).toEqual(JSON.parse(inner));
    expect(JSON.parse(unwrapNestedContainer(`\uFEFF{"data":${inner}}`)!)).toEqual(
      JSON.parse(inner)
    );
    expect(JSON.parse(unwrapNestedContainer(`{"result":{"outbounds":[]}}`)!)).toEqual({
      outbounds: [],
    });
    // 顶层本身就是配置 → 不解包
    expect(unwrapNestedContainer(inner)).toBeUndefined();
    // 包装层下没有节点容器 → 不解包（交由空内容判定）
    expect(unwrapNestedContainer('{"code":0,"message":"OK","data":null}')).toBeUndefined();
    expect(unwrapNestedContainer('{"data":{"message":"hi"}}')).toBeUndefined();
    // 两层嵌套 → 不递归（避免无限猜测）
    expect(unwrapNestedContainer(`{"data":{"result":${inner}}}`)).toBeUndefined();
    // 非 JSON / 数组 / 超大 → undefined
    expect(unwrapNestedContainer('not json')).toBeUndefined();
    expect(unwrapNestedContainer('[{"proxies":[]}]')).toBeUndefined();
    expect(
      unwrapNestedContainer(
        '{"data":' + JSON.stringify({ proxies: [] }) + ',' + `"pad":"${'x'.repeat(70 * 1024)}"}`
      )
    ).toBeUndefined();
  });
});
