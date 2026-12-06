import { IpcMainInvokeEvent } from 'electron';
import { IPC_CHANNELS } from '../../../shared/ipc-channels';
import { registerIpcHandler } from '../ipc-handler';
import { GlobalUpdateService } from '../../services/GlobalUpdateService';
import type { UpdateKind } from '../../../shared/global-update';
import { UpdateService } from '../../services/UpdateService';
import type { UpdateCheckResult } from '../../../shared/types/update';

let updateService: UpdateService | null = null;
let globalUpdates: GlobalUpdateService | null = null;
export function setGlobalUpdateService(service: GlobalUpdateService): void {
  globalUpdates = service;
}

export function setUpdateService(service: UpdateService): void {
  updateService = service;
}

export function registerUpdateHandlers(): void {
  registerIpcHandler<{ includePrerelease?: boolean; statusOnly?: boolean }, UpdateCheckResult>(
    IPC_CHANNELS.UPDATE_CHECK,
    async (_event: IpcMainInvokeEvent, args) => {
      if (!updateService) {
        return { hasUpdate: false, error: 'UpdateService not initialized' };
      }
      if (globalUpdates) {
        const snapshot = args?.statusOnly
          ? globalUpdates.getSnapshot()
          : await globalUpdates.checkVersions();
        return {
          hasUpdate: snapshot.items.some(
            (item) => (item.kind === 'software' || item.kind === 'core') && item.status === 'ready'
          ),
          globalUpdates: snapshot,
        };
      }
      return await updateService.prepareUpdate(args?.includePrerelease ?? false);
    }
  );

  // 渲染端唯一写入口：GlobalUpdates 自动 apply + 侧边栏软件更新按钮都走 kind 形态。
  // 旧 filePath 形态（渲染端手动安装）已随 UI 收敛移除——就绪包的安装由
  // index.ts 空闲闸门自动装 + installPreparedUpdate 收口，不再暴露任意路径安装面。
  registerIpcHandler<{ kind?: UpdateKind }, { success: boolean; error?: string }>(
    IPC_CHANNELS.UPDATE_INSTALL,
    async (_event: IpcMainInvokeEvent, args) => {
      if (!globalUpdates) {
        return { success: false, error: 'GlobalUpdateService not initialized' };
      }
      if (!args?.kind || !['software', 'core', 'data', 'subscriptions'].includes(args.kind)) {
        throw new Error('Invalid update kind');
      }
      await globalUpdates.apply(args.kind);
      return { success: true };
    }
  );
}
