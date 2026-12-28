import { prepareAutomaticTakeover } from '../shared/automatic-takeover';
/** 启动安全窗口负责内核落位和用户选择的自动连接；后台检查由统一维护周期负责。 */

import type { LogManager } from './services/LogManager';
import type { ConfigManager } from './services/ConfigManager';
import type { ProxyManager } from './services/ProxyManager';
import type { CoreUpdateService } from './services/CoreUpdateService';
import type { UpdateRestartState } from './services/update-restart-state';
import { getWarpDeregisterQueue } from './services/WarpDeregisterQueue';

/** 注入依赖：服务单例 + proxyManager getter（call-time 取值）+ 托盘状态刷新 + 更新重启标记消费。 */
export interface StartupTaskDeps {
  configManager: ConfigManager;
  coreUpdateService: CoreUpdateService;
  logManager: LogManager;
  getProxyManager: () => ProxyManager | null;
  updateTrayMenuState: (isProxyRunning: boolean, hasError?: boolean) => void;
  /** App 自更新重启后恢复更新前的连接状态（一次性，消费标记）。 */
  consumeUpdateRestart?: () => UpdateRestartState | null;
  /** 更新重启后的附加收尾（如 macOS helper 二进制漂移 → 统一引导重装）；注入 index.ts 侧实现。 */
  onUpdateRestart?: () => Promise<void>;
}

/**
 * 调度自动连接与待注销队列清理，独立于后台维护时钟。
 */
export function scheduleStartupTasks(deps: StartupTaskDeps): void {
  const { configManager, coreUpdateService, logManager, getProxyManager, updateTrayMenuState } =
    deps;

  // 启动时自动连接（延迟 2 秒，等待窗口和服务初始化完成）
  setTimeout(async () => {
    try {
      const proxyManager = getProxyManager();
      const config = prepareAutomaticTakeover(await configManager.loadConfig());

      // 内核自动更新：App 启动序列的安全窗口（代理尚未 autoConnect）→ 先尝试落位上轮暂存的 staged 内核，
      // 再做版本变更检测+autoConnect。落位仅在代理未运行时发生（此刻必然未连），不断流硬不变量。
      try {
        await coreUpdateService.tryApplyStaged('startup');
      } catch (stagedErr) {
        logManager.addLog('warn', `启动期落位 staged 内核异常: ${stagedErr}`, 'Main');
      }

      // 启动期随包核对齐（用户反馈：部署/自更新新随包核后运行时受保护核不自愈、须连接才刷新）：helper 在位=静默 reseed；
      // 无 helper 孤儿态 = 一次性 osascript 授权兜底（首启弹一次，防每启弹）。安全窗口 = 代理未连（此刻必然未连）。
      try {
        const r = await proxyManager?.reseedBundledCoreOnStartup();
        if (r?.needsMacElevatedReseed) {
          await coreUpdateService.tryElevatedReseedProtectedCoreOnStartup(r.bundledVersion);
        }
      } catch (reseedErr) {
        logManager.addLog('warn', `启动期随包核对齐异常: ${reseedErr}`, 'Main');
      }

      // 启动期「内核版本变更」横幅已移除：基线对齐缺收口 → 每次启动重复弹扰民（基线 core-version.json 与实际核不一致
      // 时反复触发）。更新反馈统一经 GlobalUpdateService 快照，故启动期不再主动弹。

      // 更新重启状态恢复：autoConnect 关着的用户，升级前代理在跑 → 重启后也恢复连接（一次性，消费标记）。
      // 标记由 UpdateService 在安装退出前（停代理之前）写入；新鲜窗口 15 分钟，错过窗口按常规逻辑。
      // 无论走哪个分支都先消费（删除文件），开 autoConnect 的用户已由下方恢复，不留陈旧标记。
      let restartState: UpdateRestartState | null = null;
      try {
        restartState = deps.consumeUpdateRestart?.() ?? null;
      } catch (restartErr) {
        logManager.addLog('warn', `消费更新重启标记异常: ${restartErr}`, 'Main');
      }

      // 更新重启收尾（一次性，标记已消费防每启重复）：macOS app 更新携带新 helper → 统一引导重装修复。
      if (restartState) {
        try {
          await deps.onUpdateRestart?.();
        } catch (hookErr) {
          logManager.addLog('warn', `更新重启收尾异常: ${hookErr}`, 'Main');
        }
      }
      if (config.autoConnect && config.selectedServerId) {
        logManager.addLog('info', '启动时自动连接已启用，正在连接...', 'Main');

        if (proxyManager) {
          // 系统代理 enable/clear 已收口于 start()（拆双轨），自动连接不再重复设置。
          await proxyManager.start(config);

          logManager.addLog('info', '启动时自动连接成功', 'Main');
          updateTrayMenuState(true);
        }
      } else if (restartState?.proxyRunning && config.selectedServerId && proxyManager) {
        // autoConnect 未命中但更新前代理在跑 → 恢复连接（更新重启状态恢复，一次性）。
        logManager.addLog(
          'info',
          `检测到更新重启（目标版本 v${restartState.targetVersion}），恢复更新前的代理连接...`,
          'Main'
        );
        await proxyManager.start(config);
        logManager.addLog('info', '更新重启后已恢复代理连接', 'Main');
        updateTrayMenuState(true);
      } else if (config.autoConnect && !config.selectedServerId) {
        logManager.addLog('warn', '启动时自动连接已启用，但未选择服务器', 'Main');
      }
    } catch (error) {
      const errorMessage = error instanceof Error ? error.message : String(error);
      logManager.addLog('error', `启动时自动连接失败: ${errorMessage}`, 'Main');
      updateTrayMenuState(false, true);
    }
  }, 2000);

  // 启动后机会式 drain WARP 待注销队列（延迟 8 秒，让网络/服务先就绪；fire-and-forget 不阻塞、绝不抛）。
  // 与「成功注册 WARP 后」并为两个触发点；无常驻定时器——不重开 app 者既不 drain 也不产生新孤儿（副作用自洽）。
  // 复用进程内单例（与 server-handlers 同实例）：串行链覆盖启动 drain 与删除入队，杜绝跨实例并发写同一队列文件。
  setTimeout(() => {
    try {
      getWarpDeregisterQueue(logManager).drainInBackground();
    } catch (drainErr) {
      logManager.addLog('warn', `启动期 WARP 注销队列清理异常: ${drainErr}`, 'Main');
    }
  }, 8000);
}
