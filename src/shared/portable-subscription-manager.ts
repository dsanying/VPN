import type { ConfigRepository } from './config-repository';
import { PortableSubscriptionParser } from './subscription-content-parser';
import { commitSubscriptionResult, type SubscriptionCommitResult } from './subscription-commit';
import {
  createHostTextRequester,
  isRetryableHostTextError,
  type HostTextResponse,
  type HostTextTransport,
} from './host-text-request';
import { requestSubscription } from './subscription-request';
import { classifySubscriptionError, type SubscriptionPreviewResult } from './subscription-preview';
import { parseSubscriptionUserInfo } from './subscription-usage';
import { buildLastSyncError } from './subscription-sync-error';
import { enrichUpstreamEmpty, unwrapNestedContainer } from './subscription-upstream-empty';

/** Durable business orchestration. Native hosts supply network facts and post-commit work. */
export class PortableSubscriptionManager {
  private flights = new Map<
    string,
    { url: string; abort: AbortController; promise: Promise<SubscriptionCommitResult> }
  >();
  private request;
  constructor(
    private readonly config: ConfigRepository,
    host: HostTextTransport,
    private readonly proxyAvailable: () => Promise<boolean>,
    private readonly afterCommit: (groupId: string, restartRequired: boolean) => Promise<void>
  ) {
    this.request = createHostTextRequester(host);
  }
  private async fetch(url: string, signal: AbortSignal) {
    const available = await this.proxyAvailable();
    const response = await requestSubscription(
      'auto',
      () => available,
      async (proxy) => {
        const result = await this.request(url, proxy ? 'current' : 'direct', signal);
        if (result.status < 200 || result.status >= 300) {
          const error = new Error(`Subscription HTTP ${result.status}`);
          Object.assign(error, {
            httpStatus: result.status,
            code:
              result.status === 429 || result.status >= 500
                ? 'HTTP_REQUEST_FAILED'
                : 'HTTP_INVALID_RESPONSE',
          });
          throw error;
        }
        return result;
      },
      isRetryableHostTextError
    );
    return response;
  }
  private previews = new Map<
    string,
    { abort: AbortController; promise: Promise<SubscriptionPreviewResult> }
  >();
  async preview(url: string): Promise<SubscriptionPreviewResult> {
    const existing = this.previews.get(url);
    if (existing) return existing.promise;
    const abort = new AbortController();
    const promise = (async (): Promise<SubscriptionPreviewResult> => {
      try {
        const response = await this.fetch(url, abort.signal);
        const parser = new PortableSubscriptionParser(
          async (provider, signal) => (await this.fetch(provider, signal)).body
        );
        const body = response.body.trim();
        const parsed = await parser.parseSubscriptionContent(
          unwrapNestedContainer(body) ?? body,
          'preview',
          { allowProviders: true }
        );
        if (abort.signal.aborted) throw new DOMException('请求已取消', 'AbortError');
        const counts = new Map<string, number>();
        for (const node of parsed.servers)
          counts.set(node.protocol, (counts.get(node.protocol) ?? 0) + 1);
        return {
          ok: parsed.servers.length > 0,
          nodeCount: parsed.servers.length,
          protocols: [...counts].map(([protocol, count]) => ({ protocol, count })),
          ...(parsed.servers.length ? {} : { errorKind: 'empty' as const }),
        };
      } catch (error) {
        const code =
          error && typeof error === 'object' && 'code' in error ? String(error.code) : undefined;
        return {
          ok: false,
          ...classifySubscriptionError({
            code,
            httpStatus:
              error && typeof error === 'object' && 'httpStatus' in error
                ? Number(error.httpStatus)
                : undefined,
            message: error instanceof Error ? error.message : '',
          }),
        };
      }
    })();
    this.previews.set(url, { abort, promise });
    try {
      return await promise;
    } finally {
      if (this.previews.get(url)?.promise === promise) this.previews.delete(url);
    }
  }
  async sync(id: string): Promise<SubscriptionCommitResult> {
    const source = (await this.config.read()).subscriptions?.find((group) => group.id === id);
    if (!source) throw new Error('Subscription not found');
    const existing = this.flights.get(id);
    if (existing?.url === source.url) return existing.promise;
    existing?.abort.abort();
    const abort = new AbortController();
    const task = (async () => {
      let parsed!: Awaited<ReturnType<PortableSubscriptionParser['parseSubscriptionContent']>>;
      let headers!: HostTextResponse['headers'];
      let usage: ReturnType<typeof parseSubscriptionUserInfo>;
      try {
        const response = await this.fetch(source.url, abort.signal);
        headers = response.headers;
        usage = parseSubscriptionUserInfo(headers['subscription-userinfo'] ?? null);
        const body = response.body.trim();
        // 信封 data 内含节点配置（机场把 Clash/sing-box 包进 data）→ 解包后继续原解析，不误报；
        // 空内容（任何形态）由解析器统一抛 EmptySubscriptionContentError，catch 统一归一为语义化错误。
        const unwrapped = unwrapNestedContainer(body);
        const parser = new PortableSubscriptionParser(
          async (url, signal) => (await this.fetch(url, signal)).body
        );
        parsed = await parser.parseSubscriptionContent(unwrapped ?? body, id, {
          allowProviders: true,
        });
        if (abort.signal.aborted) throw new DOMException('请求已取消', 'AbortError');
      } catch (error) {
        // 失败诊断持久化（仅拉取/解析阶段；节点保留原样，防穿仓）：写盘失败阶段不得再改配置，
        // 否则破坏「durable write 失败保留原配置」不变量。订阅被并发删除时静默放弃。
        // 结构化「空内容」→ 用标准用量头归一为语义化错误；本次响应若携带用量头则一并回写
        //（流量用尽时用户能看到最新余量，而非冻结在旧值）。
        if (!abort.signal.aborted) {
          const enriched = enrichUpstreamEmpty(error, usage);
          await this.config
            .update((draft) => {
              const live = draft.subscriptions?.find((group) => group.id === id);
              if (live && live.url === source.url) {
                live.lastSyncError = buildLastSyncError(enriched, new Date().toISOString());
                if (usage) live.userInfo = usage;
              }
            })
            .catch(() => undefined);
        }
        throw error;
      }
      let committed!: ReturnType<typeof commitSubscriptionResult>;
      await this.config.update((draft) => {
        if (abort.signal.aborted) throw new DOMException('请求已取消', 'AbortError');
        committed = commitSubscriptionResult(
          draft,
          source,
          {
            ...parsed,
            userInfo: usage,
            etag: headers.etag,
            lastModified: headers['last-modified'],
            // This host always fetches fresh content. Provider resources cannot be hidden by a 304.
            hasProviders: parsed.servers.some((server) => server.providerName !== undefined),
          },
          new Date().toISOString()
        );
      });
      await this.afterCommit(id, committed.restartRequired);
      return committed.result;
    })();
    const flight = { url: source.url, abort, promise: task };
    this.flights.set(id, flight);
    try {
      return await task;
    } finally {
      if (this.flights.get(id) === flight) this.flights.delete(id);
    }
  }
  cancel(id: string): void {
    this.flights.get(id)?.abort.abort();
  }
  close(): void {
    for (const preview of this.previews.values()) preview.abort.abort();
    for (const flight of this.flights.values()) flight.abort.abort();
  }
}
