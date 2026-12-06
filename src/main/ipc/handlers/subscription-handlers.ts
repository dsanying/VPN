import { requestMeasurementRefresh } from '../../services/measurement-refresh';
import { SubscriptionMeasurementService } from '../../services/SubscriptionMeasurementService';
import { ipcEventEmitter } from '../ipc-events';
import { mainEventEmitter, MAIN_EVENTS } from '../main-events';
import { checkSubscriptionConnectivity } from '../../services/subscription-connectivity';
import type { SubscriptionConnectivity } from '../../../shared/subscription-connectivity';
import { IpcMainInvokeEvent } from 'electron';
import {
  addNodeGroup,
  renameNodeGroup,
  deleteNodeGroup,
  reorderSubscriptionGroups,
} from '../../../shared/node-group-operations';
import { IPC_CHANNELS } from '../../../shared/ipc-channels';
import type {
  SubscriptionConfig,
  ImportParseResult,
  UserConfig,
  NodeGroupConfig,
} from '../../../shared/types';
import { registerIpcHandler } from '../ipc-handler';
import { SubscriptionService, SubscriptionUpdateResult } from '../../services/SubscriptionService';
import type { SubscriptionPreviewResult } from '../../../shared/subscription-preview';
import { ConfigManager } from '../../services/ConfigManager';
import type { LogManager } from '../../services/LogManager';
import { getNodeMeasurementStore } from '../../services/speed-test-runner';
import { DEFAULT_SPEED_TEST_URL } from '../../../shared/speed-test';
import { commitSubscriptionResult } from '../../../shared/subscription-commit';
import {
  validateSubscriptionSource,
  mergeSubscriptionUpdate,
  removeSubscriptionCascade,
} from '../../../shared/subscription-operations';
import { buildLastSyncError } from '../../../shared/subscription-sync-error';
import { randomUUID } from 'crypto';

/**
 * @param applyConfigForcingRestart §16.3.4b：手动订阅更新（节点集变化）→ 强制核去抖重启入池（绕 P2-A）。call-time 取
 *   proxyManager（对齐 scheduler 装配、防循环依赖）；缺省=不重启（如单测/无代理实例）。
 */
export function registerSubscriptionHandlers(
  subscriptionService: SubscriptionService,
  configManager: ConfigManager,
  applyConfigForcingRestart?: (config: UserConfig) => void,
  directPortProvider: () => number | null = () => null,
  logManager?: LogManager
): void {
  const measurements =
    typeof configManager.getConfigPath === 'function'
      ? new SubscriptionMeasurementService(
          configManager,
          directPortProvider,
          (records) =>
            ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_SUBSCRIPTION_MEASUREMENTS, records),
          (value) =>
            ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_SUBSCRIPTION_PROBE_PROGRESS, value)
        )
      : undefined;
  subscriptionMeasurements.set(configManager, measurements);
  registerIpcHandler(
    IPC_CHANNELS.SUBSCRIPTION_MEASUREMENTS,
    async () => measurements?.read() ?? {}
  );
  registerIpcHandler<{ subscriptionId: string }, SubscriptionConnectivity>(
    IPC_CHANNELS.SUBSCRIPTION_CONNECTIVITY,
    async (_event, args) => {
      if (typeof args?.subscriptionId !== 'string') throw new Error('Invalid subscription ID');
      if (measurements) return measurements.check(args.subscriptionId);
      const config = await configManager.loadConfig();
      const subscription = config.subscriptions?.find((item) => item.id === args.subscriptionId);
      if (!subscription) throw new Error('Subscription not found');
      return checkSubscriptionConnectivity(subscription, directPortProvider());
    }
  );
  registerIpcHandler<
    { subscription: Omit<SubscriptionConfig, 'id' | 'createdAt'> },
    SubscriptionConfig
  >(
    IPC_CHANNELS.SUBSCRIPTION_ADD,
    async (
      _event: IpcMainInvokeEvent,
      args: { subscription: Omit<SubscriptionConfig, 'id' | 'createdAt'> }
    ) => {
      // 校验/合并语义与便携层共享(@shared/subscription-operations);mutateConfig 原子写,
      // 杜绝 load→改→save 与并发写方互相整份覆盖的 lost-update。
      validateSubscriptionSource(args.subscription);
      const now = new Date().toISOString();
      const newSubscription: SubscriptionConfig = {
        ...args.subscription,
        id: randomUUID(),
        createdAt: now,
      };
      await configManager.mutateConfig((config) => {
        (config.subscriptions ??= []).push(newSubscription);
      });

      return newSubscription;
    }
  );

  registerIpcHandler<{ subscription: SubscriptionConfig }, void>(
    IPC_CHANNELS.SUBSCRIPTION_UPDATE,
    async (_event: IpcMainInvokeEvent, args: { subscription: SubscriptionConfig }) => {
      let next!: SubscriptionConfig;
      await configManager.mutateConfig((config) => {
        const index = (config.subscriptions ?? []).findIndex((s) => s.id === args.subscription.id);
        if (index === -1) {
          throw new Error(`订阅不存在: ${args.subscription.id}`);
        }
        next = mergeSubscriptionUpdate(config.subscriptions![index], args.subscription);
        config.subscriptions![index] = next;
      });
      requestMeasurementRefresh(configManager, { syncGroupIds: [next.id], groupIds: [next.id] });
    }
  );

  registerIpcHandler<{ subscriptionId: string }, void>(
    IPC_CHANNELS.SUBSCRIPTION_DELETE,
    async (_event: IpcMainInvokeEvent, args: { subscriptionId: string }) => {
      // 级联语义共享:选中节点被删回落 DIRECT 哨兵(绝不写 null——null 下次启动判「未选节点」直接拒绝),
      // 悬空规则禁用,与便携层同一实现。
      const config = await configManager.mutateConfig((config) => {
        if (!config.subscriptions?.some((sub) => sub.id === args.subscriptionId))
          throw new Error(`订阅不存在: ${args.subscriptionId}`);
        removeSubscriptionCascade(config, args.subscriptionId);
      });
      // F-1 恒双播(对齐服务器删除):级联删了节点/改了选中,重启分类归 switchMode,
      // 事件不发则徽标随机延迟、运行核停留在已删节点上。
      ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_CONFIG_CHANGED, {
        newValue: { ...config, privacyPassword: undefined },
      });
      mainEventEmitter.emit(MAIN_EVENTS.CONFIG_CHANGED, config);
    }
  );

  const syncFlights = new Map<string, Promise<SubscriptionUpdateResult>>();
  let commitTail = Promise.resolve();
  const commit = <T>(work: () => Promise<T>): Promise<T> => {
    const task = commitTail.then(work);
    commitTail = task.then(
      () => {},
      () => {}
    );
    return task;
  };
  const syncSubscription = async (
    subscriptionId: string,
    options?: { prepareOnly?: boolean }
  ): Promise<SubscriptionUpdateResult> => {
    const existing = syncFlights.get(subscriptionId);
    if (existing) return existing;
    const task = (async (): Promise<SubscriptionUpdateResult> => {
      let config = await configManager.loadConfig();
      if (!config.subscriptions) throw new Error('没有订阅配置');

      const candidate = config.subscriptions.find((s) => s.id === subscriptionId);
      if (!candidate) {
        throw new Error(`订阅不存在: ${subscriptionId}`);
      }

      let subscription = { ...candidate }; // Keep the request source stable across concurrent edits.
      try {
        // §16.3.4：条件 GET——provider 型订阅豁免（主正文 304 会掩盖 provider 独立变化）；否则带上次 validator。
        const conditional = subscription.hasProviders
          ? undefined
          : { etag: subscription.etag, lastModified: subscription.lastModified };
        const result = await subscriptionService.fetchSubscription(
          subscription.url,
          subscription.id,
          'auto',
          undefined,
          conditional
        );

        return await commit(async () => {
          const fresh = await configManager.loadConfig();
          const live = fresh.subscriptions?.find((item) => item.id === subscriptionId);
          if (!live || live.url !== subscription.url) {
            return {
              success: false,
              addedServers: 0,
              updatedServers: 0,
              deletedServers: 0,
              error: 'Subscription changed during synchronization',
            };
          }
          config = fresh;
          subscription = live;

          const prevSelectedId = config.selectedServerId;
          // 统一出口重选上下文：把已测延迟/地区记录喂给同订阅>同地区>延迟排序；
          // store 失败降级为无测量兜底（列表序），不阻断订阅提交。
          const records = await getNodeMeasurementStore(configManager)
            ?.get(config.servers, DEFAULT_SPEED_TEST_URL)
            .catch(() => undefined);
          const committed = commitSubscriptionResult(
            config,
            subscription,
            result,
            new Date().toISOString(),
            SubscriptionService.reconcileServers,
            SubscriptionService.leftoverToKeep,
            {
              latencyMap: Object.fromEntries(
                Object.entries(records ?? {}).map(([id, r]) => [id, r.latency])
              ),
              regionMap: Object.fromEntries(
                Object.entries(records ?? {})
                  .filter(([, r]) => r.detail)
                  .map(([id, r]) => [id, r.detail!])
              ),
            }
          );
          if (config.selectedServerId !== prevSelectedId) {
            const nextName =
              config.servers.find((s) => s.id === config.selectedServerId)?.name ??
              String(config.selectedServerId);
            logManager?.addLog(
              'warn',
              `订阅 ${subscription.name ?? subscriptionId} 更新下架了选中节点，已自动重选为 ${nextName}` +
                `（deleted=${committed.result.deletedServers}）`,
              'Subscription'
            );
          }
          await configManager.saveConfig(config);
          ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_CONFIG_CHANGED, {
            newValue: { ...config, privacyPassword: undefined },
          });
          if (committed.restartRequired && !options?.prepareOnly)
            applyConfigForcingRestart?.(config);
          return committed.result;
        });
      } catch (error: any) {
        // 失败诊断持久化：节点保留原样（防穿仓），把失败原因+响应体预览写到订阅记录，
        // UI 无需翻 app.log 即可看到原因；成功/304 提交时由 commitSubscriptionResult 清除。
        // 仅在订阅仍存在且 URL 未被并发编辑时写入（防覆盖 rename/delete）。
        try {
          const fresh = await configManager.loadConfig();
          const live = fresh.subscriptions?.find((item) => item.id === subscriptionId);
          if (live && live.url === candidate.url) {
            live.lastSyncError = buildLastSyncError(error, new Date().toISOString());
            // 失败响应若携带用量头（流量用尽/停用时机场仍回 200+用量头）→ 一并回写，
            // UI 用量条即时反映最新余量，不冻结在旧值。
            if (error?.userInfo) live.userInfo = error.userInfo;
            await configManager.saveConfig(fresh);
            ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_CONFIG_CHANGED, {
              newValue: { ...fresh, privacyPassword: undefined },
            });
          }
        } catch {
          // 诊断写入失败不改变同步失败本身的语义。
        }
        return {
          success: false,
          addedServers: 0,
          updatedServers: 0,
          deletedServers: 0,
          error: error.message,
        };
      }
    })();
    syncFlights.set(subscriptionId, task);
    try {
      return await task;
    } finally {
      syncFlights.delete(subscriptionId);
    }
  };
  subscriptionSynchronizers.set(configManager, syncSubscription);
  registerIpcHandler<{ subscriptionId: string }, SubscriptionUpdateResult>(
    IPC_CHANNELS.SUBSCRIPTION_UPDATE_SERVERS,
    async (_event, args) => syncSubscription(args.subscriptionId)
  );

  // 订阅预检（新增订阅前先行，不写 config）：拉取+解析 URL 返回节点数或分类错误，成功才建记录（避免先加后删闪现）。
  registerIpcHandler<
    {
      url: string;
    },
    SubscriptionPreviewResult
  >(
    IPC_CHANNELS.SUBSCRIPTION_PREVIEW,
    async (
      _event: IpcMainInvokeEvent,
      args: {
        url: string;
      }
    ) => {
      return subscriptionService.previewSubscription(args.url);
    }
  );

  // 本地导入解析（不联网）：文件/文本 → 预览（自建节点 + Clash 订阅条目 + 统计）。不可识别格式 throw → 渲染端门控报错。
  registerIpcHandler<{ text: string }, ImportParseResult>(
    IPC_CHANNELS.LOCAL_IMPORT_PARSE,
    async (_event: IpcMainInvokeEvent, args: { text: string }) => {
      return subscriptionService.parseLocalContent(args?.text ?? '');
    }
  );

  // 节点组拖动排序：orderedIds 可混合自定义组 id 与订阅 id——按类型拆分，分别重排 nodeGroups 与 subscriptions
  // 两个数组（同一数组内语义不变：未知 id 忽略、缺失的追加尾部、无变化不写盘）。一次 loadConfig→saveConfig，
  // 成功后广播配置变更；数组顺序即分组展示顺序（自建/组网桶固定在前，不参与排序）。
  // GROUP_REORDER 是同一 handler 的别名（channel 名向后兼容）。
  const reorderGroups = async (_event: unknown, args: { orderedIds: string[] }) => {
    // 排序语义唯一实现归 @shared/node-group-operations(便携层共用,禁止两端各写一份漂移)。
    const config = await configManager.loadConfig();
    if (!reorderSubscriptionGroups(config, args?.orderedIds)) return;
    await configManager.saveConfig(config);
    ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_CONFIG_CHANGED, {
      newValue: { ...config, privacyPassword: undefined },
    });
  };
  registerIpcHandler<{ orderedIds: string[] }, void>(
    IPC_CHANNELS.SUBSCRIPTION_REORDER,
    reorderGroups
  );
  registerIpcHandler<{ orderedIds: string[] }, void>(IPC_CHANNELS.GROUP_REORDER, reorderGroups);

  // 自定义节点组 CRUD：仅组织无 subscriptionId 的自建节点；空名/重复名（trim 后大小写不敏感）拒绝。
  // 删除组不删节点——组内节点 groupId 清除、回落自建默认桶（不丢节点是硬约束）。
  registerIpcHandler<{ name: string }, NodeGroupConfig>(
    IPC_CHANNELS.NODE_GROUP_ADD,
    async (_event, args) => {
      const config = await configManager.loadConfig();
      const group = addNodeGroup(config, args?.name);
      await configManager.saveConfig(config);
      ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_CONFIG_CHANGED, {
        newValue: { ...config, privacyPassword: undefined },
      });
      return group;
    }
  );
  registerIpcHandler<{ id: string; name: string }, void>(
    IPC_CHANNELS.NODE_GROUP_RENAME,
    async (_event, args) => {
      const config = await configManager.loadConfig();
      renameNodeGroup(config, args?.id, args?.name);
      await configManager.saveConfig(config);
      ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_CONFIG_CHANGED, {
        newValue: { ...config, privacyPassword: undefined },
      });
    }
  );
  registerIpcHandler<{ id: string }, void>(IPC_CHANNELS.NODE_GROUP_DELETE, async (_event, args) => {
    const config = await configManager.loadConfig();
    deleteNodeGroup(config, args?.id);
    await configManager.saveConfig(config);
    ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_CONFIG_CHANGED, {
      newValue: { ...config, privacyPassword: undefined },
    });
  });

  // 周期更新由 GlobalUpdateService 接管，手动同步共用同一入口，不另设 UPDATE_ALL。
}

const subscriptionMeasurements = new WeakMap<
  ConfigManager,
  SubscriptionMeasurementService | undefined
>();
export function getSubscriptionMeasurements(
  manager: ConfigManager
): SubscriptionMeasurementService | undefined {
  return subscriptionMeasurements.get(manager);
}

const subscriptionSynchronizers = new WeakMap<
  ConfigManager,
  (id: string, options?: { prepareOnly?: boolean }) => Promise<SubscriptionUpdateResult>
>();
export function getSubscriptionSynchronizer(manager: ConfigManager) {
  return subscriptionSynchronizers.get(manager);
}
