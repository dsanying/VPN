import { IpcMainInvokeEvent, app, shell } from 'electron';
import { release } from 'node:os';
import { safeHttpUrl } from '../../../shared/url';
import { IPC_CHANNELS } from '../../../shared/ipc-channels';
import { registerIpcHandler } from '../ipc-handler';
// 内核版本以 core-manifest.json 为权威（构建时随内核打包的真相），非 package.json.singboxVersion（旧值易漂移）。
import coreManifest from '../../../shared/core-manifest.json';
// 构建时刻注入的真实构建日期（scripts/gen-build-info.js 生成），非运行时 new Date（B-1）。
import { BUILD_DATE, BUILD_COMMIT, BUILD_DIRTY } from '../../../shared/build-info';

const BUNDLED_CORE_VERSION = coreManifest.bundledCoreVersion || 'Unknown';

interface VersionInfo {
  appVersion: string;
  appName: string;
  buildDate: string;
  singBoxVersion: string;
  copyright: string;
  repositoryUrl: string;
  platform: string;
  arch: string;
  osVersion: string;
}

import { CoreUpdateService } from '../../services/CoreUpdateService';

export function registerVersionHandlers(
  coreUpdateService?: CoreUpdateService,
  /** 生效版本 getter（渲染端热替换覆盖领先磁盘版本时返回覆盖版本）；缺省 = app.getVersion()。 */
  getEffectiveAppVersion?: () => string
): void {
  registerIpcHandler<void, VersionInfo>(
    IPC_CHANNELS.VERSION_GET_INFO,
    async (_event: IpcMainInvokeEvent) => {
      let currentSingBoxVersion = BUNDLED_CORE_VERSION;
      if (coreUpdateService) {
        try {
          // About 页显示：force=false 读缓存（启动已预热）→ 避免每次进入 spawn 内核子进程致加载转圈。
          const version = await coreUpdateService.getCurrentVersion(false);
          if (version && version !== '未知') {
            currentSingBoxVersion = version;
          }
        } catch (error) {
          console.error('Failed to get core version:', error);
        }
      }

      return {
        appVersion: getEffectiveAppVersion?.() ?? app.getVersion(),
        appName: '暗影VPN',
        buildDate: BUILD_DATE,
        buildCommit: BUILD_COMMIT,
        buildDirty: BUILD_DIRTY,
        singBoxVersion: currentSingBoxVersion,
        copyright: 'Based on 暗影VPN © dododook; MIT License',
        repositoryUrl: 'https://github.com/dsanying/VPN',
        platform: process.platform,
        arch: process.arch,
        osVersion: release(),
      };
    }
  );

  registerIpcHandler<string, boolean>(
    IPC_CHANNELS.SHELL_OPEN_EXTERNAL,
    async (_event: IpcMainInvokeEvent, url: string) => {
      // SecAudit H2：仅放行 http(s)。shell.openExternal 对 file://（macOS 打开/执行本地 bundle）、
      // smb://（NTLM hash 外泄）、自定义 scheme 均原样转发——渲染端任一 XSS 即由此升级为 OS 级执行。
      // 应用内所有外链（releases/changelog/仓库/官网）均为 https。
      const safeUrl = typeof url === 'string' ? safeHttpUrl(url) : null;
      if (!safeUrl) {
        throw new Error('仅允许打开 http(s) 链接');
      }
      await shell.openExternal(safeUrl);
      return true;
    }
  );
}
