import { requestMeasurementRefresh } from '../../services/measurement-refresh';
/**
 * 数据备份与恢复 IPC 处理器（选择性导入导出）
 * 导出：按勾选类别 pickCategories；导入：①PICK 弹文件返回类目录 → ②APPLY 按勾选 mergeCategories（整类替换+空跳过）。
 */

import { IpcMainInvokeEvent, dialog, app } from 'electron';
import * as fs from 'fs/promises';
import { writeFileAtomic } from '../../utils/atomic-write';
import { IPC_CHANNELS } from '../../../shared/ipc-channels';
import { isEndpointProtocol } from '../../../shared/endpoint-routes';
import {
  pickCategories,
  mergeCategories,
  detectCategories,
  countCategory,
  BACKUP_CATEGORIES,
  type BackupCategory,
} from '../../../shared/backup-categories';
import { registerIpcHandler } from '../ipc-handler';
import { ConfigManager } from '../../services/ConfigManager';
import { ipcEventEmitter } from '../ipc-events';
import { mainEventEmitter, MAIN_EVENTS } from '../main-events';
import { CANCELED } from '../../../shared/operation-results';

import {
  parseBackupContent,
  sanitizeCrossPlatformRules,
  buildBackupInfo,
  type BackupFileFormat,
  type BackupInfo,
} from '../../../shared/backup-format';
const IMPORT_FILTERS = [
  { name: '暗影VPN 备份文件', extensions: ['shadowvpn-backup'] },
  { name: 'JSON 文件', extensions: ['json'] },
  { name: '所有文件', extensions: ['*'] },
];

const MAX_BACKUP_BYTES = 16 * 1024 * 1024;

function parseBackupCategories(value: unknown, emptyMeansAll: boolean): BackupCategory[] {
  if (value === undefined && emptyMeansAll) return [...BACKUP_CATEGORIES];
  if (!Array.isArray(value) || value.length === 0) {
    if (emptyMeansAll) return [...BACKUP_CATEGORIES];
    throw new Error('无效备份分类');
  }
  if (value.some((category) => !BACKUP_CATEGORIES.includes(category as BackupCategory))) {
    throw new Error('无效备份分类');
  }
  return [...new Set(value as BackupCategory[])];
}

export function registerBackupHandlers(
  configManager: ConfigManager,
  prepareRoutingData: () => Promise<void>
): void {
  // SecAudit L4：本会话最近一次 PICK 返回的备份路径。APPLY 据此校验 filePath 出身（null=无有效 pick）。
  let lastPickedImportPath: string | null = null;
  // ── 导出备份（按勾选类别）──────────────────────────────────────────────────
  registerIpcHandler<
    { categories?: BackupCategory[] },
    { success: boolean; filePath?: string; error?: string }
  >(IPC_CHANNELS.BACKUP_EXPORT, async (_event: IpcMainInvokeEvent, args) => {
    try {
      const config = await configManager.loadConfig();
      const selected = parseBackupCategories(args?.categories, true);
      const picked = pickCategories(config, selected);

      const backup: BackupFileFormat = {
        version: '1.0',
        appVersion: app.getVersion(),
        platform: process.platform,
        exportedAt: new Date().toISOString(),
        config: picked,
      };

      const result = await dialog.showSaveDialog({
        title: '导出 暗影VPN 配置备份',
        defaultPath: `shadowvpn-backup-${new Date().toISOString().slice(0, 10)}.shadowvpn-backup`,
        filters: [
          { name: '暗影VPN 备份文件', extensions: ['shadowvpn-backup'] },
          { name: '所有文件', extensions: ['*'] },
        ],
      });

      if (result.canceled || !result.filePath) {
        return { success: false, error: CANCELED };
      }

      // 备份包含节点凭据：原子写 + 0600，避免默认 umask 生成全局可读文件。
      await writeFileAtomic(result.filePath, JSON.stringify(backup, null, 2), { mode: 0o600 });
      return { success: true, filePath: result.filePath };
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      console.error('[BackupHandlers] Export failed:', message);
      return { success: false, error: message };
    }
  });

  // ── 导入①PICK：弹文件框 + 解析 → 返回备份含哪些类 + 各类数量（不 apply）──────────
  registerIpcHandler<
    void,
    {
      canceled: boolean;
      filePath?: string;
      available?: BackupCategory[];
      counts?: Partial<Record<BackupCategory, number>>;
      error?: string;
    }
  >(IPC_CHANNELS.BACKUP_IMPORT_PICK, async (_event: IpcMainInvokeEvent) => {
    lastPickedImportPath = null; // 新一轮选择先作废旧路径（取消/解析失败不得沿用上次 pick）
    const result = await dialog.showOpenDialog({
      title: '导入 暗影VPN 配置备份',
      filters: IMPORT_FILTERS,
      properties: ['openFile'],
    });
    if (result.canceled || result.filePaths.length === 0) {
      return { canceled: true };
    }
    const filePath = result.filePaths[0];
    let raw: string;
    try {
      const stat = await fs.stat(filePath);
      if (!stat.isFile() || stat.size > MAX_BACKUP_BYTES) {
        return { canceled: false, error: '无效备份文件' };
      }
      raw = await fs.readFile(filePath, 'utf-8');
    } catch {
      return { canceled: false, error: '读取备份文件失败，请重新选择' };
    }
    const parsed = parseBackupContent(raw);
    if ('error' in parsed) {
      return { canceled: false, error: parsed.error };
    }
    lastPickedImportPath = filePath; // SecAudit L4：APPLY 据此校验 filePath 出身（仅成功解析后放行）
    const available = detectCategories(parsed.config);
    const counts: Partial<Record<BackupCategory, number>> = {};
    for (const cat of available) counts[cat] = countCategory(parsed.config, cat);
    return { canceled: false, filePath, available, counts };
  });

  // ── 导入②APPLY：按所选类整类替换 + 空跳过 + 跨平台 sanitize + 保存 ─────────────
  registerIpcHandler<
    { filePath: string; categories: BackupCategory[] },
    { success: boolean; info?: BackupInfo; skipped?: BackupCategory[]; error?: string }
  >(IPC_CHANNELS.BACKUP_IMPORT_APPLY, async (_event: IpcMainInvokeEvent, args) => {
    try {
      if (!args?.filePath) {
        return { success: false, error: '备份参数无效，请重新选择文件' };
      }
      let selectedCategories: BackupCategory[];
      try {
        selectedCategories = parseBackupCategories(args.categories, false);
      } catch {
        return { success: false, error: '无效备份分类' };
      }
      // SecAudit L4：filePath 必须来自本会话 PICK 返回的路径（对话框产物），拒绝渲染端直传任意路径
      //（如 /etc/ 下攻击者可控的 JSON 被读入并按备份格式覆盖写 config）。PICK 与 APPLY 总是同会话成对调用。
      if (!lastPickedImportPath || args.filePath !== lastPickedImportPath) {
        return { success: false, error: '备份参数无效，请重新选择文件' };
      }
      lastPickedImportPath = null;
      let raw: string;
      try {
        const stat = await fs.stat(args.filePath);
        if (!stat.isFile() || stat.size > MAX_BACKUP_BYTES) {
          return { success: false, error: '无效备份文件' };
        }
        raw = await fs.readFile(args.filePath, 'utf-8');
      } catch {
        return { success: false, error: '读取备份文件失败，请重新选择' };
      }
      const parsed = parseBackupContent(raw);
      if ('error' in parsed) {
        return { success: false, error: parsed.error };
      }

      let skipped: BackupCategory[] = [];
      let merged!: Awaited<ReturnType<typeof configManager.loadConfig>>;
      let crossPlatformDisabledRules = 0;
      // 整个合并/清洗/落盘在 mutateConfig 临界区内，避免用读取时的旧快照覆盖并发写入。
      const fresh = await configManager.mutateConfig((current) => {
        const result = mergeCategories(current, parsed.config, selectedCategories);
        skipped = result.skipped;
        const next = result.config;
        // 仅当导入了自定义规则才需 sanitize（其余类无进程规则）。
        if (selectedCategories.includes('customRules')) {
          crossPlatformDisabledRules = sanitizeCrossPlatformRules(
            next,
            parsed.platform,
            process.platform
          );
          if (crossPlatformDisabledRules > 0) {
            console.log(
              `[BackupHandlers] 跨平台导入（${parsed.platform}→${process.platform}）：禁用 ${crossPlatformDisabledRules} 条进程规则（保留供重映射）`
            );
          }
        }
        // mergeCategories 已处理失效 selectedServerId；将结果替换进当前 draft，由 ConfigManager 统一校验/迁移/落盘。
        for (const key of Object.keys(current))
          delete (current as unknown as Record<string, unknown>)[key];
        Object.assign(current, next);
      });
      merged = fresh;
      ipcEventEmitter.sendToAll('event:configChanged', { newValue: fresh });
      mainEventEmitter.emit(MAIN_EVENTS.CONFIG_CHANGED, fresh);
      const importedGroups = selectedCategories.includes('subscriptions')
        ? (fresh.subscriptions ?? []).map((sub) => sub.id)
        : [];
      requestMeasurementRefresh(configManager, {
        all: ['manualNodes', 'meshNodes', 'subscriptions'].every((category) =>
          selectedCategories.includes(category as BackupCategory)
        ),
        groupIds: importedGroups,
        syncGroupIds: importedGroups,
        nodeIds: fresh.servers
          .filter(
            (node) =>
              !node.subscriptionId &&
              selectedCategories.includes(
                isEndpointProtocol(node.protocol) ? 'meshNodes' : 'manualNodes'
              )
          )
          .map((node) => node.id),
      });

      // Prepare only internal geographic and LAN routing data after restoring settings.
      void prepareRoutingData().catch(() =>
        console.warn('[BackupHandlers] Routing data restore failed')
      );

      const info = buildBackupInfo(merged, crossPlatformDisabledRules);
      return { success: true, info, skipped: skipped.length ? skipped : undefined };
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      console.error('[BackupHandlers] Import apply failed:', message);
      return { success: false, error: message };
    }
  });

  // ── 获取当前配置摘要 ──────────────────────────────────────────────────────
  registerIpcHandler<void, BackupInfo>(
    IPC_CHANNELS.BACKUP_GET_INFO,
    async (_event: IpcMainInvokeEvent) => {
      const config = await configManager.loadConfig();
      return buildBackupInfo(config);
    }
  );
}
