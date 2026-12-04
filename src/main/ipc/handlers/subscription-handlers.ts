import { requestMeasurementRefresh } from '../../services/measurement-refresh';
import { SubscriptionMeasurementService } from '../../services/SubscriptionMeasurementService';
import { ipcEventEmitter } from '../ipc-events';
import { checkSubscriptionConnectivity } from '../../services/subscription-connectivity';
import type { SubscriptionConnectivity } from '../../../shared/subscription-connectivity';
import { IpcMainInvokeEvent, dialog } from 'electron';
import * as fs from 'fs/promises';
import * as path from 'path';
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
import { buildLastSyncError } from '../../../shared/subscription-sync-error';
import { mt } from '../../i18n';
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
      const config = await configManager.loadConfig();
      if (!config.subscriptions) {
        config.subscriptions = [];
      }

      const now = new Date().toISOString();
      const newSubscription: SubscriptionConfig = {
        ...args.subscription,
        id: randomUUID(),
        createdAt: now,
      };

      config.subscriptions.push(newSubscription);
      await configManager.saveConfig(config);

      return newSubscription;
    }
  );

  registerIpcHandler<{ subscription: SubscriptionConfig }, void>(
    IPC_CHANNELS.SUBSCRIPTION_UPDATE,
    async (_event: IpcMainInvokeEvent, args: { subscription: SubscriptionConfig }) => {
      const config = await configManager.loadConfig();
      if (!config.subscriptions) return;

      const index = config.subscriptions.findIndex((s) => s.id === args.subscription.id);
      if (index === -1) {
        throw new Error(`订阅不存在: ${args.subscription.id}`);
      }

      const previous = config.subscriptions[index];
      const next = { ...args.subscription };
      if (previous.url !== next.url) {
        delete next.etag;
        delete next.lastModified;
      }
      config.subscriptions[index] = next;
      await configManager.saveConfig(config);
      requestMeasurementRefresh(configManager, { syncGroupIds: [next.id], groupIds: [next.id] });
    }
  );

  registerIpcHandler<{ subscriptionId: string }, void>(
    IPC_CHANNELS.SUBSCRIPTION_DELETE,
    async (_event: IpcMainInvokeEvent, args: { subscriptionId: string }) => {
      const config = await configManager.loadConfig();
      if (!config.subscriptions) return;

      const index = config.subscriptions.findIndex((s) => s.id === args.subscriptionId);
      if (index === -1) {
        throw new Error(`订阅不存在: ${args.subscriptionId}`);
      }

      config.subscriptions.splice(index, 1);

      config.servers = config.servers.filter((s) => s.subscriptionId !== args.subscriptionId);

      if (config.selectedServerId) {
        const stillExists = config.servers.some((s) => s.id === config.selectedServerId);
        if (!stillExists) {
          config.selectedServerId = null;
        }
      }

      await configManager.saveConfig(config);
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

  // 本地导入选文件：弹系统原生文件对话框 + 读内容回传。替代渲染端 HTML <input type=file>——避开 Chromium 原生
  // 控件英文文案（"Choose File / No file chosen"，受 Chromium app locale 控、非 i18next），系统对话框天然跟随
  // 系统语言、文件名+按钮走 i18next；10 MB 上限与解析门限（local-import-dialog）一致。取消返 canceled，读失败返 error。
  registerIpcHandler<
    void,
    { canceled: boolean; content?: string; fileName?: string; error?: 'too_large' | 'read_failed' }
  >(IPC_CHANNELS.LOCAL_IMPORT_PICK_FILE, async (_event: IpcMainInvokeEvent) => {
    const result = await dialog.showOpenDialog({
      title: mt('localImportPickTitle'),
      filters: [
        { name: mt('localImportFilterConfig'), extensions: ['json', 'yaml', 'yml', 'txt', 'conf'] },
        { name: mt('localImportFilterAll'), extensions: ['*'] },
      ],
      properties: ['openFile'],
    });
    if (result.canceled || result.filePaths.length === 0) {
      return { canceled: true };
    }
    const filePath = result.filePaths[0];
    try {
      const stat = await fs.stat(filePath);
      if (stat.size > 10 * 1024 * 1024) {
        return { canceled: false, error: 'too_large' };
      }
      // 字节级读取后按 BOM 分派编码:Windows 记事本可存出 UTF-16LE(FF FE)/UTF-16BE(FE FF)
      // 与 UTF-8 BOM(EF BB BF);直接 utf-8 读 UTF-16 会得到含 NUL 的乱码,解析必然失败。
      const raw = await fs.readFile(filePath);
      let content: string;
      if (raw.length >= 2 && raw[0] === 0xff && raw[1] === 0xfe) {
        content = raw.subarray(2).toString('utf16le');
      } else if (raw.length >= 2 && raw[0] === 0xfe && raw[1] === 0xff) {
        // Node 无 utf-16be 编码:交换字节序后按 LE 解码。
        const swapped = Buffer.allocUnsafe(raw.length - 2);
        for (let i = 2; i + 1 < raw.length; i += 2) {
          swapped[i - 2] = raw[i + 1];
          swapped[i - 1] = raw[i];
        }
        content = swapped.toString('utf16le');
      } else {
        content = raw.toString('utf-8');
      }
      return { canceled: false, content, fileName: path.basename(filePath) };
    } catch {
      return { canceled: false, error: 'read_failed' };
    }
  });

  // 节点组拖动排序：orderedIds 可混合自定义组 id 与订阅 id——按类型拆分，分别重排 nodeGroups 与 subscriptions
  // 两个数组（同一数组内语义不变：未知 id 忽略、缺失的追加尾部、无变化不写盘）。一次 loadConfig→saveConfig，
  // 成功后广播配置变更；数组顺序即分组展示顺序（自建/组网桶固定在前，不参与排序）。
  // GROUP_REORDER 是同一 handler 的别名（channel 名向后兼容）。
  const reorderGroups = async (_event: unknown, args: { orderedIds: string[] }) => {
    const orderedIds = args?.orderedIds;
    if (!Array.isArray(orderedIds) || orderedIds.some((id) => typeof id !== 'string')) {
      throw new Error('Invalid subscription order');
    }
    const config = await configManager.loadConfig();
    const reorder = <T extends { id: string }>(items: T[] | undefined): T[] | undefined => {
      if (!items?.length) return items;
      const byId = new Map(items.map((item) => [item.id, item]));
      const reordered = orderedIds.flatMap((id) => (byId.has(id) ? [byId.get(id)!] : []));
      for (const item of items) if (!orderedIds.includes(item.id)) reordered.push(item);
      return items.some((item, index) => item !== reordered[index]) ? reordered : items;
    };
    const nextSubscriptions = reorder(config.subscriptions);
    const nextNodeGroups = reorder(config.nodeGroups);
    if (nextSubscriptions === config.subscriptions && nextNodeGroups === config.nodeGroups) return;
    config.subscriptions = nextSubscriptions;
    config.nodeGroups = nextNodeGroups;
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
  const validateGroupName = (config: UserConfig, name: unknown, excludeId?: string): string => {
    if (typeof name !== 'string' || !name.trim()) throw new Error('节点组名称不能为空');
    const trimmed = name.trim();
    const duplicate = (config.nodeGroups ?? []).some(
      (group) => group.id !== excludeId && group.name.trim().toLowerCase() === trimmed.toLowerCase()
    );
    if (duplicate) throw new Error(`节点组名称已存在: ${trimmed}`);
    return trimmed;
  };
  registerIpcHandler<{ name: string }, NodeGroupConfig>(
    IPC_CHANNELS.NODE_GROUP_ADD,
    async (_event, args) => {
      const config = await configManager.loadConfig();
      if (!config.nodeGroups) config.nodeGroups = [];
      const name = validateGroupName(config, args?.name);
      const group: NodeGroupConfig = {
        id: `grp-${randomUUID()}`,
        name,
        createdAt: new Date().toISOString(),
      };
      config.nodeGroups.push(group);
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
      if (typeof args?.id !== 'string') throw new Error('Invalid node group id');
      const config = await configManager.loadConfig();
      const group = config.nodeGroups?.find((item) => item.id === args.id);
      if (!group) throw new Error(`节点组不存在: ${args.id}`);
      group.name = validateGroupName(config, args?.name, args.id);
      await configManager.saveConfig(config);
      ipcEventEmitter.sendToAll(IPC_CHANNELS.EVENT_CONFIG_CHANGED, {
        newValue: { ...config, privacyPassword: undefined },
      });
    }
  );
  registerIpcHandler<{ id: string }, void>(IPC_CHANNELS.NODE_GROUP_DELETE, async (_event, args) => {
    if (typeof args?.id !== 'string') throw new Error('Invalid node group id');
    const config = await configManager.loadConfig();
    const index = config.nodeGroups?.findIndex((item) => item.id === args.id) ?? -1;
    if (index < 0) throw new Error(`节点组不存在: ${args.id}`);
    config.nodeGroups!.splice(index, 1);
    for (const server of config.servers) {
      if (server.groupId === args.id) delete server.groupId;
    }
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
