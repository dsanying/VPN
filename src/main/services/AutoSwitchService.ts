import { DEFAULT_SPEED_TEST_URL } from '../../shared/speed-test';
/**
 * 自动换节点服务
 *
 * 职责边界（与崩溃恢复解耦）：
 * - 只负责「当前节点不可达」时换到更优节点。进程崩溃由主进程「原地重启同节点」兜底，
 *   不再触发换节点——崩溃多为瞬时/配置问题，换节点既不对症又会丢失用户选中节点。
 *
 * 工作机制：
 * 1. 心跳检测：每 30 秒做一次「应用层连通性检测」——经本地代理 HTTP 端口请求 generate_204，
 *    真实验证整条代理链是否通（优于裸 TCP Ping 节点地址：端口通不等于代理可用）。连续 3 次失败触发换节点。
 * 2. 换节点：对其他节点测延迟，选最优 → 优先经 clash_api 热切换（switchMode 内部 canHotSwitch，
 *    失败/不适用退回重启）→ 通知渲染进程。
 * 3. 熔断：连续切换达上限仍未恢复（多为整体网络问题，换节点无效）→ 暂停切换一段时间，避免在节点间空转。
 *
 * 注意：同一时刻只允许一个换节点操作在进行，防止并发切换。
 */

import { EventEmitter } from 'events';
import type { BrowserWindow } from 'electron';
import type { ConfigManager } from './ConfigManager';
import type { LogManager } from './LogManager';
import type { ProxyManager } from './ProxyManager';
import { IPC_CHANNELS } from '../../shared/ipc-channels';
import { ProxyErrorCode } from '../../shared/types';
import type { SpeedTestService } from './SpeedTestService';
import type { ServerConfig } from '../../shared/types';
import type { NodeMeasurements } from './NodeMeasurementStore';
import { rankExitCandidates } from '../../shared/exit-selection';
import { nodeRegionCode } from '../../shared/node-identity';
import { isViableFallbackExit } from '../../shared/fallback-exit';

const HEARTBEAT_INTERVAL_MS = 30_000; // 30 秒检测一次
const MAX_CONSECUTIVE_FAILURES = 3; // 连续 3 次失败触发换节点
const SWITCH_COOLDOWN_MS = 60_000; // 换节点冷却 60 秒，防止频繁切换
const MAX_AUTO_SWITCHES = 3; // 熔断阈值：连续切换 3 次仍未恢复则暂停
const BREAKER_COOLDOWN_MS = 10 * 60_000; // 熔断冷却 10 分钟后再放行一次重试

export class AutoSwitchService extends EventEmitter {
  private heartbeatTimer: ReturnType<typeof setInterval> | null = null;
  private consecutiveFailures = 0;
  private isSwitching = false;
  private lastSwitchTime = 0;
  private enabled = false;
  private heartbeatBusy = false;
  private generation = 0;
  // 熔断状态：连续自动切换次数 + 熔断触发时刻
  private consecutiveSwitches = 0;
  private breakerTrippedAt = 0;

  constructor(
    private readonly configManager: ConfigManager,
    private readonly proxyManager: ProxyManager,
    private readonly logManager: LogManager,
    private readonly getMainWindow: () => BrowserWindow | null,
    private readonly speedTestService: SpeedTestService,
    /** 测速记录读取（延迟 + 探测地区），注入防跨层 import；缺省 → 只按新鲜测速排名。 */
    private readonly getMeasurements: (
      servers: ServerConfig[]
    ) => Promise<NodeMeasurements | undefined> = async () => undefined
  ) {
    super();
  }

  // ─── 启用 / 禁用 ─────────────────────────────────────────────────────────

  enable(): void {
    if (this.enabled) return;
    this.enabled = true;
    this.consecutiveFailures = 0;
    this.consecutiveSwitches = 0;
    this.breakerTrippedAt = 0;
    this.startHeartbeat();
    this.logManager.addLog('info', '自动换节点已启用（应用层连通性检测）', 'AutoSwitch');
  }

  disable(): void {
    if (!this.enabled) return;
    this.enabled = false;
    this.generation++;
    this.stopHeartbeat();
    this.logManager.addLog('info', '自动换节点已禁用', 'AutoSwitch');
  }

  isEnabled(): boolean {
    return this.enabled;
  }

  // ─── 心跳检测 ────────────────────────────────────────────────────────────

  private startHeartbeat(): void {
    this.stopHeartbeat();
    this.heartbeatTimer = setInterval(() => {
      this.runHeartbeat().catch((e) => {
        this.logManager.addLog('warn', `心跳检测异常: ${e}`, 'AutoSwitch');
      });
    }, HEARTBEAT_INTERVAL_MS);
  }

  private stopHeartbeat(): void {
    if (this.heartbeatTimer) {
      clearInterval(this.heartbeatTimer);
      this.heartbeatTimer = null;
    }
  }

  /**
   * 链路变化即时探测（单发，不启用心跳）：换网/插拔/唤醒后立刻验一次代理链，避免干等下个 30s 心跳。
   * - enabled：直接跑一次心跳（内部连续失败计数照常累计，达阈值仍会换节点）；
   * - disabled：只探测+告警，不换节点——换节点是用户关掉的自动行为，探测只是观测，语义必须分开。
   * 返回探测结果（null = 代理未运行/无端口可探，视为无事发生）。
   */
  async probeNow(): Promise<boolean | null> {
    if (this.enabled) {
      await this.runHeartbeat();
      return null; // runHeartbeat 不返结果，结果体现在它的失败计数/切换动作上
    }
    const status = this.proxyManager.getStatus();
    if (!status?.running) return null;
    const port = this.proxyManager.getProbePorts()?.proxy;
    if (!port) return null;
    const alive = await this.speedTestService.checkProxyHealth(port).catch(() => null);
    if (alive === null) return null;
    if (!alive) {
      this.logManager.addLog(
        'warn',
        '网络变化后代理连通性检测失败：隧道可能未跟随新链路（自动换节点未启用，请手动切换或检查节点）',
        'AutoSwitch'
      );
    }
    return alive;
  }

  private async runHeartbeat(): Promise<void> {
    if (!this.enabled || this.isSwitching || this.heartbeatBusy) return;
    const generation = this.generation;
    this.heartbeatBusy = true;
    try {
      // 代理没在运行时不需要检测
      const status = this.proxyManager.getStatus();
      if (!status?.running) {
        this.consecutiveFailures = 0;
        return;
      }

      const config = await this.configManager.loadConfig().catch(() => null);
      if (
        !config?.selectedServerId ||
        config.proxyMode === 'direct' ||
        this.proxyManager.isLoginFallbackEngaged()
      )
        return;

      const server = config.servers.find((s) => s.id === config.selectedServerId);
      if (!server) return;

      // 应用层连通性检测：经本地 mixed 代理端口请求 generate_204，验证整条代理链而非裸 TCP 端口
      const port = this.proxyManager.getProbePorts()?.proxy;
      if (!port) return;
      const selectedId = config.selectedServerId;
      const alive = await this.speedTestService.checkProxyHealth(port);
      if (!this.enabled || generation !== this.generation || !this.proxyManager.getStatus().running)
        return;
      const latest = await this.configManager.loadConfig();
      if (latest.selectedServerId !== selectedId || latest.proxyMode === 'direct') return;

      if (alive) {
        if (this.consecutiveFailures > 0) {
          this.logManager.addLog(
            'info',
            `连通性恢复正常（此前连续失败 ${this.consecutiveFailures} 次）`,
            'AutoSwitch'
          );
        }
        this.consecutiveFailures = 0;
        // 恢复联通即视为已稳定，复位熔断计数
        this.consecutiveSwitches = 0;
      } else {
        this.consecutiveFailures++;
        this.logManager.addLog(
          'warn',
          `连通性检测失败 [${this.consecutiveFailures}/${MAX_CONSECUTIVE_FAILURES}]: 当前节点 ${server.name}`,
          'AutoSwitch'
        );

        if (this.consecutiveFailures >= MAX_CONSECUTIVE_FAILURES) {
          this.consecutiveFailures = 0;
          await this.triggerSwitch('连通性检测');
        }
      }
    } finally {
      this.heartbeatBusy = false;
    }
  }

  // ─── 换节点逻辑 ──────────────────────────────────────────────────────────

  private async triggerSwitch(reason: string): Promise<void> {
    if (this.isSwitching) {
      this.logManager.addLog('info', '换节点操作已在进行中，跳过', 'AutoSwitch');
      return;
    }

    // 熔断检查：连续切换达上限仍未恢复 → 多为整体网络问题，换节点无效，暂停切换避免在节点间空转
    if (this.consecutiveSwitches >= MAX_AUTO_SWITCHES) {
      const sinceTrip = Date.now() - this.breakerTrippedAt;
      if (sinceTrip < BREAKER_COOLDOWN_MS) {
        this.logManager.addLog(
          'warn',
          `自动切换已熔断（连续 ${this.consecutiveSwitches} 次切换未恢复连通），` +
            `${Math.ceil((BREAKER_COOLDOWN_MS - sinceTrip) / 1000)}s 内暂停切换，请检查网络/订阅`,
          'AutoSwitch'
        );
        return;
      }
      // 冷却结束，复位熔断，放行一次重试
      this.consecutiveSwitches = 0;
    }

    // 冷却期检查
    const now = Date.now();
    if (now - this.lastSwitchTime < SWITCH_COOLDOWN_MS) {
      const remaining = Math.ceil((SWITCH_COOLDOWN_MS - (now - this.lastSwitchTime)) / 1000);
      this.logManager.addLog('info', `自动换节点冷却中，${remaining}s 后可再次触发`, 'AutoSwitch');
      return;
    }

    const generation = this.generation;
    this.isSwitching = true;
    this.lastSwitchTime = now;

    try {
      const config = await this.configManager.loadConfig();
      const currentId = config.selectedServerId;

      const current = config.servers.find((s) => s.id === currentId);
      // 候选 = 其他节点中经完整出口校验者（isViableFallbackExit：配置齐备 + 承载全出网流量，
      // 排除 subnet-only 组网节点——原代码无此过滤，可能切到不承载公网流量的节点）。
      const candidates = config.servers.filter(
        (s) => s.id !== currentId && isViableFallbackExit(s)
      );
      if (candidates.length === 0) {
        this.logManager.addLog('warn', '没有其他可用节点，无法自动切换', 'AutoSwitch');
        return;
      }

      this.logManager.addLog(
        'info',
        `[${reason}] 开始对 ${candidates.length} 个候选节点测速...`,
        'AutoSwitch'
      );

      // 统一出口排名（exit-selection）：同订阅 > 同地区 > 新鲜延迟。测量记录一并提供候选
      // 与上一出口（被测失败的当前节点）的地区证据；读取失败 → 空记录，退化为纯延迟排名。
      const [measured, records] = await Promise.all([
        this.speedTestService.testAllServers(
          candidates,
          undefined,
          undefined,
          DEFAULT_SPEED_TEST_URL
        ),
        this.getMeasurements(current ? [...candidates, current] : candidates).catch(
          () => undefined
        ),
      ]);
      if (
        !this.enabled ||
        generation !== this.generation ||
        measured.outcome !== 'completed' ||
        !this.proxyManager.getStatus().running
      )
        return;
      const latest = await this.configManager.loadConfig();
      if (latest.selectedServerId !== currentId || latest.proxyMode === 'direct') return;
      const reachable = candidates.filter((s) => {
        const l = measured.results.get(s.id);
        return typeof l === 'number' && l >= 0;
      });
      const ranked = rankExitCandidates(reachable, {
        previousSubscriptionId: current?.subscriptionId ?? undefined,
        previousRegionCode: currentId ? nodeRegionCode(records?.[currentId]?.detail) : undefined,
        latencyMap: Object.fromEntries(measured.results.entries() as Iterable<[string, number]>),
        regionMap: Object.fromEntries(
          Object.entries(records ?? {})
            .filter(([, r]) => r.detail)
            .map(([id, r]) => [id, r.detail!])
        ),
      });

      if (ranked.length === 0) {
        this.logManager.addLog('warn', '所有候选节点均不可达，无法自动切换', 'AutoSwitch');
        return;
      }

      const best = ranked[0];
      const bestLatency = measured.results.get(best.id)!;
      this.logManager.addLog('info', `选中最优节点: ${best.name} (${bestLatency}ms)`, 'AutoSwitch');

      // 切换配置（mutateConfig 临界区：仅当选中项仍是我们观测到的 currentId 时才写入，避免覆盖并发编辑）
      let aborted = false;
      const newConfig = await this.configManager.mutateConfig((config) => {
        if (config.selectedServerId !== currentId || config.proxyMode === 'direct') {
          aborted = true;
          return;
        }
        config.selectedServerId = best.id;
      });
      if (aborted) return;

      // 优先经 clash_api 热切换（switchMode 内部 canHotSwitch，失败/不适用自动退回重启）
      try {
        await this.proxyManager.switchMode(newConfig);
      } catch (error) {
        await this.configManager.mutateConfig((config) => {
          if (config.selectedServerId === best.id) config.selectedServerId = currentId;
        });
        throw error;
      }

      // 计入熔断窗口：连续切换达上限则触发熔断（由后续心跳恢复来复位）
      this.consecutiveSwitches++;
      if (this.consecutiveSwitches >= MAX_AUTO_SWITCHES) {
        this.breakerTrippedAt = Date.now();
      }

      this.logManager.addLog('info', `✅ 自动换节点成功: ${best.name}`, 'AutoSwitch');

      // 通知渲染进程
      const mainWindow = this.getMainWindow();
      if (mainWindow && !mainWindow.isDestroyed() && !mainWindow.webContents.isDestroyed()) {
        mainWindow.webContents.send(IPC_CHANNELS.EVENT_AUTO_NODE_SWITCHED, {
          reason,
          newServerName: best.name,
          latency: bestLatency,
        });
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      // 内核替换窗口期 switchMode 被 core-swap 门控瞬态拒绝（CORE_UPDATE_IN_PROGRESS），非真实失败，降级避免日志噪音
      if ((err as any)?.code === ProxyErrorCode.CORE_UPDATE_IN_PROGRESS) {
        this.logManager.addLog('debug', `自动换节点因内核更新中暂缓: ${msg}`, 'AutoSwitch');
      } else {
        this.logManager.addLog('error', `自动换节点失败: ${msg}`, 'AutoSwitch');
      }
    } finally {
      this.isSwitching = false;
    }
  }

  destroy(): void {
    this.disable();
  }
}
