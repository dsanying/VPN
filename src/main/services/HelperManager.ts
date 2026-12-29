import { assertPersistentHelperProfile } from '../validation-profile';
/**
 * macOS 提权 helper 管理器
 *
 * 解决：未签名应用在 TUN 模式下每次启停 sing-box（含切节点重启）都弹 osascript 管理员授权框。
 * 方案：一次性安装一个 root LaunchDaemon（Go 二进制，见 helper/helper.go），之后 app 经 token 鉴权的
 *       unix socket 零提权驱动 sing-box 启停。本类负责安装/卸载/状态探测 + socket 客户端（HTTP JSON-RPC 2.0）。
 *
 * 仅 macOS 有意义；其余平台所有方法均安全降级（supported=false / ready=false）。
 * 未安装时由 ProxyManager 回退到 PR-M1 的 root 看护脚本（osascript 启动一次授权）。
 */

import { app } from 'electron';
import { spawn, execFile } from 'child_process';
import * as fs from 'fs';
import { requestHelper, formatHelperResult, waitForHelperStopped } from './helper-rpc-client';
import * as path from 'path';
import { randomBytes } from 'crypto';
import type { HelperStatus } from '../../shared/types';
import type { IPrivilegedHelper, HelperStartResult } from './IPrivilegedHelper';
import type { ILogManager } from './LogManager';
import { resourceManager } from './ResourceManager';
import { getUserDataPath } from '../utils/paths';
import { shq } from '../utils/shell-quote';
import { sha256File } from '../../shared/file-hash';
import { stageHelperInstallation } from './helper-install-staging';
import { dirsEquivalent, plistFlagValue } from './helper-plist';

// plist 5 使用标准 ESM；仅在读取 macOS 后台记录时加载。

const LABEL = 'com.dsanying.shadowvpn.helper';
const HELPER_DEST = `/Library/PrivilegedHelperTools/${LABEL}`;
const PLIST_PATH = `/Library/LaunchDaemons/${LABEL}.plist`;
const SYSTEM_SUPPORT = '/Library/Application Support/ShadowVPN';
const SOCKET_PATH = `${SYSTEM_SUPPORT}/helper.sock`;
const CORE_PINS_DEST = `${SYSTEM_SUPPORT}/core-pins.json`;
// 通信使用 JSON-RPC 2.0；助手应用版本与功能列表来自 ping 元数据。
/** launchctl 加载态探测缓存 TTL：getStatus 被主界面/设置页高频轮询，避免每次都 spawn launchctl。 */
const LOADED_PROBE_TTL_MS = 10_000;
/** SMAppService 上次权威读数(1/2)的保持窗口：sm 偶发返回 0(NotRegistered，多在装卸过渡期)/3/null 时，30s 内仍用上次
 *  权威值、跳过 BTM/launchctl 启发式（消除装卸瞬间「修复」按钮抖动）。须 > TTL(10s)+卡片轮询(5s)×2，保证稳态自动续期。 */
const SM_HOLD_MS = 30_000;
/** SMAppService 探测缓存 TTL：3s（与设置卡轮询同步）。比 launchctl 的 10s 短——开关变化要尽快反映，osascript ~33ms 廉价。 */
const SM_CACHE_TTL_MS = 3_000;

export class HelperManager implements IPrivilegedHelper {
  /** 路径不符 warn 仅首次记（getStatus 被设置页/主界面高频调用，避免刷屏）。 */
  private pathMismatchWarned = false;
  private helperBinaryMismatchWarned = false;
  /** confdir 不符 warn 同理仅首次记。 */
  private confdirMismatchWarned = false;

  // ── 「允许在后台」检测状态（仅 macOS）──────────────────────────────────
  /** launchctl 探测结果缓存（TTL 见 LOADED_PROBE_TTL_MS；null=探测不可用）。 */
  private loadedProbe: { value: boolean | null; at: number } | null = null;
  /** 去抖：首次 fresh 探测到 not-loaded 的时刻（连续 ≥2 次、跨 ≥3s 均 not-loaded 才判 backgroundDisabled）。 */
  private firstNotLoadedAt: number | null = null;
  /** 连续 fresh 探测到 not-loaded 的次数（缓存命中不计；探测到已加载/未知即清零）。 */
  private notLoadedProbes = 0;
  /** BTM disposition 缓存，key=最新 .btm 的 path:mtime:size（失效条件与数据变化精确对齐 → 根治旧 TTL 缓存的 null
   *  毒化 + 落盘窗口：btmd 改写 .btm 后 mtime 变、缓存下次访问即失效重读；plutil 执行失败不写缓存，留待回退启发式）。 */
  private dispositionCache: { key: string; value: number | null } | null = null;
  /** SMAppService.statusForLegacyURL 缓存（backgroundDisabled 的权威首通道，TTL 同 LOADED_PROBE_TTL_MS）。 */
  private smStatusCache: { value: number | null; at: number } | null = null;
  /** 诊断单次日志闸（高频 getStatus 防刷屏）：sm 上次已记的值 / BTM 直读失败已记一次。 */
  private smLoggedValue: number | null = null;
  private btmReadFailLogged = false;
  /** SMAppService 最近一次权威读数(1/2)：仅 fresh 探测写入，供 sm 偶发 0/3/null 时在 SM_HOLD_MS 内保持（消抖）。 */
  private smLastAuthoritative: { value: 1 | 2; at: number } | null = null;
  /** 装/卸互斥窗口：getStatus 在 install/uninstall 进行中、或本次探测跨越了一次装卸(epoch 变)时，返回最近稳定快照而非
   *  半拆的 TOCTOU 快照（修「卸载 bootout→rm 区间被并发 getStatus 采样拼出 installed∧!ready∧!disabled → 修复按钮闪现」）。 */
  private mutationEpoch = 0;
  private mutationInFlight = false;
  private lastStableStatus: HelperStatus | null = null;

  constructor(private logManager?: ILogManager | null) {}

  private log(level: 'info' | 'warn' | 'error', message: string): void {
    this.logManager?.addLog(level, message, 'Helper');
  }

  private get supported(): boolean {
    return process.platform === 'darwin';
  }

  // ── token ──────────────────────────────────────────────────────────────
  // 刻意独立成文件（非 UserConfig 字段）：渲染端 saveConfig 整体回写 config.json 时永远碰不到它，
  // 杜绝「装好后 token 被携旧快照的 saveConfig 清零 → 需修复」的竞态；也避免 token 经 IPC 全量下发渲染端。
  private tokenFilePath(): string {
    return path.join(getUserDataPath(), 'helper-client.token');
  }

  /** app 侧持有的 socket 鉴权 token（与 root 侧 helper.token 同值）。 */
  private token(): string {
    try {
      return fs.readFileSync(this.tokenFilePath(), 'utf8').trim();
    } catch {
      return '';
    }
  }

  // ── 状态探测 ─────────────────────────────────────────────────────────────
  private filesPresent(): boolean {
    try {
      return fs.existsSync(HELPER_DEST) && fs.existsSync(PLIST_PATH);
    } catch {
      return false;
    }
  }

  /**
   * daemon 是否被 launchd 加载：`launchctl print system/<LABEL>` 退出码 0=已加载，非零=未加载
   * （「允许在后台」被关 → BTM 阻止 bootstrap → 不在 system 域）。普通用户可读 system 域单服务，无需 root。
   * 返回 null=探测不可用（超时/spawn 失败），调用方不得据此判定 backgroundDisabled。
   * 带 ~10s TTL 缓存（仅 supported && installed && !ready 路径会调用，见 getStatus）。
   * 注意：退出码语义须 Mac 真机验证（macOS 13/14/15 可能有差异），见设计文档必测项 1。
   */
  private probeLoaded(): Promise<boolean | null> {
    const cached = this.loadedProbe;
    if (cached && Date.now() - cached.at < LOADED_PROBE_TTL_MS) {
      return Promise.resolve(cached.value);
    }
    return new Promise((resolve) => {
      execFile('/usr/bin/launchctl', ['print', `system/${LABEL}`], { timeout: 2000 }, (err) => {
        let value: boolean | null;
        if (!err) {
          value = true; // 退出码 0 → 已加载
        } else if (err.killed || typeof (err as { code?: unknown }).code !== 'number') {
          value = null; // 超时被杀 / spawn 失败（如 ENOENT，code 为字符串）→ 未知，不参与判定
        } else {
          value = false; // 非零退出码 → 未加载
        }
        this.loadedProbe = { value, at: Date.now() };
        // 去抖计数仅随 fresh 探测推进：TTL ≥10s 保证两次 fresh 探测天然跨 ≥3s
        if (value === false) {
          if (this.firstNotLoadedAt === null) this.firstNotLoadedAt = Date.now();
          this.notLoadedProbes += 1;
        } else {
          this.firstNotLoadedAt = null;
          this.notLoadedProbes = 0;
        }
        resolve(value);
      });
    });
  }

  /** 完整状态：供设置页展示 + 安装/卸载按钮判态。装/卸互斥期返回最近稳定快照，避免 TOCTOU 半拆快照（见字段注释）。 */
  async getStatus(force = false): Promise<HelperStatus> {
    if (this.mutationInFlight && this.lastStableStatus) return this.lastStableStatus;
    const epoch = this.mutationEpoch;
    const s = await this.computeStatus(force);
    // 探测期间发生过装/卸（epoch 变）或 mutation 仍在途 → 本快照可能跨越互斥区，作废、返回上一稳定快照
    if ((this.mutationInFlight || this.mutationEpoch !== epoch) && this.lastStableStatus) {
      return this.lastStableStatus;
    }
    this.lastStableStatus = s;
    return s;
  }

  /** 实际计算状态（无互斥保护）。force=true 强制 sm fresh（窗口 focus：用户切回 app=刚改过开关，立即绕缓存重读）。 */
  private async computeStatus(force = false): Promise<HelperStatus> {
    if (!this.supported) {
      return {
        supported: false,
        installed: false,
        ready: false,
        version: null,
        loaded: null,
        needsRepair: false,
        helperBinaryMismatch: false,
        backgroundDisabled: false,
        pathMismatch: false,
        confdirMismatch: false,
        installedSingboxPath: null,
      };
    }
    const installed = this.filesPresent();
    let version: string | null = null;
    let ready = false;
    if (installed && this.token()) {
      try {
        const resp = await this.sendCommand(['ping'], 1500);
        const m = resp.match(/^OK pong uid=0 v(\d+\.\d+\.\d+)$/);
        if (m) {
          version = m[1];
          ready = this.capabilities.includes('start');
        }
      } catch {
        /* 未就绪 */
      }
    }

    // 「允许在后台」backgroundDisabled 判定三级链（按可靠性降序），与 ready/loaded 解耦（install-over-top 让 daemon
    // 在跑 ready=true 但开关仍关的混合态）：
    //  1) SMAppService.statusForLegacyURL（macOS 13+，权威、无 FDA 依赖）：2=RequiresApproval 即开关关、1=开关开。
    //     这是首通道——BTM .btm 目录受 TCC Full Disk Access 保护、GUI 进程读不到（btmDisposition 在生产恒 null，
    //     R4 起「0 条 [BTM] 日志」的真根因），而 SMAppService 查框架不读受保护文件、零 FDA、~30ms。
    //  2) BTM disposition 直读（FDA 环境/dev/SSH 仍有效，bit 级细节）。
    //  3) launchctl 去抖启发式（仅 1+2 双不可用才兜底）。
    let loaded: boolean | null = installed ? true : null;
    let backgroundDisabled = false;
    if (installed) {
      const sm = await this.smLegacyStatus(force || !ready); // force(focus) 或 !ready → 强制 fresh,拿最新 sm
      const held = this.smLastAuthoritative;
      if (sm === 1 || sm === 2) {
        // 权威即时：2=需批准=开关关；1=已启用=开关开（开关切换零延迟反映）
        backgroundDisabled = sm === 2;
        if (!ready) loaded = await this.probeLoaded();
        this.firstNotLoadedAt = null;
        this.notLoadedProbes = 0;
      } else if (held && Date.now() - held.at < SM_HOLD_MS) {
        // sm 偶发 0/3/null（多在装卸过渡）且 SM_HOLD_MS 内有过权威读数 → 保持上次值，跳过 BTM/启发式（消抖）
        backgroundDisabled = held.value === 2;
        if (!ready) loaded = await this.probeLoaded();
        this.firstNotLoadedAt = null;
        this.notLoadedProbes = 0;
      } else if (sm === 0) {
        // 稳态「无注册记录」（开关关时 SM 返 2 而非 0）：不是 backgroundDisabled；installed 但注册丢失 → 经 needsRepair
        // 引导「修复」(reinstall 重新 bootstrap) 才是正解，不该误导用户去系统设置找不存在的条目。
        backgroundDisabled = false;
        if (!ready) loaded = await this.probeLoaded();
        this.firstNotLoadedAt = null;
        this.notLoadedProbes = 0;
      } else {
        // sm === 3(NotFound 框架错误态) 或 null（探测不可用）→ 落 BTM 直读 → launchctl 去抖启发式
        const d = await this.btmDisposition();
        if (d !== null) {
          backgroundDisabled = (d & 0x3) !== 0x3;
          if (!ready) loaded = await this.probeLoaded();
          this.firstNotLoadedAt = null;
          this.notLoadedProbes = 0;
        } else if (!ready) {
          loaded = await this.probeLoaded();
          backgroundDisabled =
            loaded === false &&
            this.notLoadedProbes >= 2 &&
            this.firstNotLoadedAt !== null &&
            Date.now() - this.firstNotLoadedAt >= 3000;
        } else {
          this.firstNotLoadedAt = null;
          this.notLoadedProbes = 0;
        }
      }
    } else {
      this.firstNotLoadedAt = null;
      this.notLoadedProbes = 0;
    }

    // 烧录路径不符检测（仅打包版）：app 被移动后 plist 里烧死的 --singbox 路径会指向旧位置 → TUN
    // 免提权启动静默失败。dev 跑 repo 路径必然与生产安装不同，属预期差异，且 dev「修复」会把 repo
    // 路径烧进生产 plist 弄坏它，故 app.isPackaged 闸门跳过。plist 644 可读，无需 root。
    let installedSingboxPath: string | null = null;
    let pathMismatch = false;
    if (installed && app.isPackaged) {
      installedSingboxPath = this.installedSingboxPath();
      if (installedSingboxPath) {
        const expected = resourceManager.getSingBoxPath();
        // App Translocation：带 quarantine 的未签名 app 从 Downloads 直接打开会被挪到随机临时路径，
        // 每次启动都不同 → 报 mismatch 修复也只会烧进临时路径、下次又不符（死循环）。此时不报 mismatch
        // （真正解法是把 app 移入「应用程序」去 translocation，移好后再正常检测）。
        const translocated = expected.includes('/AppTranslocation/');
        pathMismatch =
          !translocated &&
          path.resolve(installedSingboxPath).toLowerCase() !== path.resolve(expected).toLowerCase();
        if (pathMismatch && !this.pathMismatchWarned) {
          this.pathMismatchWarned = true; // 状态高频刷新，仅首次记日志
          this.log('warn', `helper 烧录路径不符: plist=${installedSingboxPath} 当前=${expected}`);
        }
      }
    }

    // --confdir 不符检测：plist 烧录的允许配置目录 ≠ 当前 userData（数据目录改名/迁移后）。
    // 此状态 daemon ping 仍通（ready=true、卡片显示就绪），但 helper 的
    // cfgAllowed 会拒绝 start（config-path-denied）→ 每次启停静默回退 osascript 裸弹授权框（实测如此）。
    // 与 pathMismatch 不同，本检测不限 isPackaged：dev/prod 共用同一 userData（resolveUserDataPath 恒为
    // ShadowVPN），差异在任何模式下都是真实失配；plist 缺 --confdir 的旧 helper 恒拒全部 start → 同样算不符。
    let confdirMismatch = false;
    if (installed) {
      const confdir = this.installedConfdir();
      // undefined = plist 读失败（未知，不误报）；null = 无 --confdir flag（旧版，必拒 start）→ 不符。
      if (confdir !== undefined) {
        confdirMismatch =
          confdir === null || !dirsEquivalent(confdir, getUserDataPath(), fs.realpathSync);
        if (confdirMismatch && !this.confdirMismatchWarned) {
          this.confdirMismatchWarned = true;
          this.log(
            'warn',
            `helper 配置目录不符: plist=${confdir ?? '(无 --confdir)'} 当前=${getUserDataPath()}（启动将被 config-path-denied 拒绝，需修复重登记）`
          );
        }
      }
    }

    // helper 二进制漂移检测（仅打包版）：已装 helper sha256 ≠ 随包 helper → app 更新携带了新 helper。
    // 此状态 daemon 就绪照常工作（协议向后兼容），但新 helper 的能力不会生效（如 v10 父死还原 DNS）——
    // 没有本检测，app 更新后 helper 永远静默停留旧版。dev 不启用：每次重构建都算漂移会反复提示重装
    // （与 pathMismatch 的 isPackaged 闸门同理）。两个文件均 755/644 可读，sha256 零提权。
    let helperBinaryMismatch = false;
    if (installed && app.isPackaged) {
      const bundledHelper = resourceManager.getMacHelperPath();
      try {
        if (fs.existsSync(bundledHelper)) {
          const [installedSha, bundledSha] = await Promise.all([
            sha256File(HELPER_DEST),
            sha256File(bundledHelper),
          ]);
          helperBinaryMismatch = installedSha !== bundledSha;
          if (helperBinaryMismatch && !this.helperBinaryMismatchWarned) {
            this.helperBinaryMismatchWarned = true; // 状态高频刷新，仅首次记日志
            this.log(
              'warn',
              `helper 二进制漂移: 已装 ≠ 随包（app 更新携带新 helper），建议修复重装`
            );
          }
        }
      } catch {
        /* 读失败（权限/IO 异常）不误报，保持 false */
      }
    }

    return {
      supported: true,
      installed,
      ready,
      version,
      capabilities: this.capabilities,
      loaded,
      needsRepair: installed && (!ready || pathMismatch || confdirMismatch || helperBinaryMismatch),
      backgroundDisabled,
      pathMismatch,
      confdirMismatch,
      helperBinaryMismatch,
      installedSingboxPath,
    };
  }

  /** 快速判定能否零提权驱动（ProxyManager 启动路由用）。 */
  async isReady(): Promise<boolean> {
    if (!this.supported || !this.filesPresent() || !this.token()) return false;
    try {
      const resp = await this.sendCommand(['ping'], 1500);
      const m = resp.match(/^OK pong uid=0 v(\d+\.\d+\.\d+)$/);
      return !!m && this.capabilities.includes('start');
    } catch {
      return false;
    }
  }

  // ── sing-box 启停（socket，零提权）────────────────────────────────────────
  /** 经 helper 启动 sing-box（root）。logPath 为早期 stdout 重定向目标；forward=allowLan。 */
  async startCore(
    configPath: string,
    logPath: string,
    forward: boolean,
    engine: 'sing-box' | 'mihomo' = 'sing-box',
    dnsMarkerPath = ''
  ): Promise<HelperStartResult> {
    try {
      if (engine === 'mihomo' && !this.capabilities.includes('start-mihomo'))
        return { ok: false, error: '提权助手需要更新才能启动 Mihomo' };
      // 起前先停掉可能残留的旧 child（app 上次崩溃 → daemon 仍托管着旧 sing-box），幂等。
      if (!(await this.stopCore())) return { ok: false, error: '旧内核尚未停止' };
      const resp = await this.sendCommand(
        // 行6=父 app PID（helper v2 父死看护：本进程消失 → helper 自行 TERM→KILL 收割 sing-box）。
        // HelperManager 跑在 Electron 主进程内，process.pid 即 GUI 父 PID → ProxyManager 零改动。
        // 行7=系统 DNS 接管 marker 路径（helper v10，可选）：父死收割后 helper 按 marker 兜底还原
        // 系统 DNS——应用已死无人还原，残留窗口从「到下次启动」压到 ≈0。旧 helper 读到多余行忽略
        // （向后兼容）；本参数缺省 "" 时新 helper 同样不启用。
        [
          engine === 'mihomo' ? 'start-mihomo' : 'start',
          configPath,
          logPath || '',
          forward ? '1' : '0',
          String(process.pid),
          dnsMarkerPath,
        ],
        8000
      );
      const m = resp.match(/^OK (?:started|already) (\d+)/);
      if (m) return { ok: true, pid: parseInt(m[1], 10) };
      return { ok: false, error: resp || 'helper 无响应' };
    } catch (e) {
      return { ok: false, error: e instanceof Error ? e.message : String(e) };
    }
  }

  /** 经 helper 停止 sing-box（root），零提权。 */
  async stopCore(): Promise<boolean> {
    try {
      const resp = await this.sendCommand(['stop'], 5000);
      if (!resp.startsWith('OK')) return false;
      return await waitForHelperStopped(() => this.sendCommand(['status'], 1500));
    } catch {
      return false;
    }
  }

  /** 经 helper(root) 在内核接口装/删受约束路由（出口托管）。proto<7 旧 helper 回 ERR unknown → {ok:false}。 */
  async routeAdd(iface: string, cidrs: string[]): Promise<{ ok: boolean; error?: string }> {
    return this.route('route-add', iface, cidrs);
  }
  async routeDel(iface: string, cidrs: string[]): Promise<{ ok: boolean; error?: string }> {
    return this.route('route-del', iface, cidrs);
  }
  private async route(
    cmd: 'route-add' | 'route-del',
    iface: string,
    cidrs: string[]
  ): Promise<{ ok: boolean; error?: string }> {
    if (!cidrs.length) return { ok: true };
    try {
      const resp = await this.sendCommand([cmd, iface, cidrs.join(',')], 5000);
      return resp.startsWith('OK') ? { ok: true } : { ok: false, error: resp.trim() };
    } catch (e) {
      return { ok: false, error: e instanceof Error ? e.message : String(e) };
    }
  }

  /** 经 helper(root, v8) 补回被 sing-tun setRoutes EEXIST 善后误删的 en0 全局默认路由（停核后断网安全网）。
   *  proto<8 旧 helper 回 ERR unknown → {ok:false}。 */
  async restoreDefaultRoute(gateway: string): Promise<{ ok: boolean; error?: string }> {
    try {
      const resp = await this.sendCommand(['default-restore', gateway], 5000);
      return resp.startsWith('OK') ? { ok: true } : { ok: false, error: resp.trim() };
    } catch (e) {
      return { ok: false, error: e instanceof Error ? e.message : String(e) };
    }
  }

  /** 经 helper(root, v9) 刷系统 DNS 缓存（dscacheutil + killall -HUP mDNSResponder，两层全清）。
   *  dscacheutil 成功而 HUP 失败时 helper 回 `OK flushed-partial <原因>` → {ok:true, partial:应答原文}（不降级：
   *  用户级同样无权 HUP，重复无益；partial 供调用方降格 warn 留痕）；proto<9 旧 helper 回 ERR unknown →
   *  {ok:false}，调用方（os-dns-flush）降级用户级 dscacheutil。 */
  async flushDns(): Promise<{ ok: boolean; partial?: string; error?: string }> {
    try {
      const resp = await this.sendCommand(['flush-dns'], 5000);
      if (resp.startsWith('OK flushed-partial')) return { ok: true, partial: resp.trim() };
      return resp.startsWith('OK') ? { ok: true } : { ok: false, error: resp.trim() };
    } catch (e) {
      return { ok: false, error: e instanceof Error ? e.message : String(e) };
    }
  }

  /** 经 helper 停止本服务托管的内核，等待进程退出，不扫描其他客户端。 */
  async cleanup(): Promise<boolean> {
    return this.stopCore();
  }

  /** 经 helper root 侧按端口清占用者（v4 freeport）：占用者是本助手托管内核则终止，否则回报身份（不杀）。
   *  返回 freed=true（已空闲/已杀）/ foreign=占用者名（非 sing-box，未杀）/ error。彻底摆脱 cmdline 匹配（L2）。 */
  async freePort(port: number): Promise<{ freed?: boolean; foreign?: string; error?: string }> {
    try {
      const resp = await this.sendCommand(['freeport', String(port)], 5000);
      if (resp.startsWith('OK free')) return { freed: true };
      const pending = resp.match(/^OK stopping (\d+)/);
      if (pending)
        return (await waitForHelperStopped(() => this.sendCommand(['status'], 1500)))
          ? { freed: true }
          : { error: '内核尚未退出' };
      const m = resp.match(/^OK foreign (.+)/);
      if (m) return { foreign: m[1].trim() };
      return { error: resp || 'helper 无响应' };
    } catch (e) {
      return { error: e instanceof Error ? e.message : String(e) };
    }
  }

  /** helper 当前是否在托管一个 sing-box（孤儿探测）。 */
  async coreStatus(): Promise<{ running: boolean; pid?: number }> {
    try {
      const resp = await this.sendCommand(['status'], 2000);
      const m = resp.match(/^OK (?:running|stopping) (\d+)/);
      return m ? { running: true, pid: parseInt(m[1], 10) } : { running: false };
    } catch {
      return { running: false };
    }
  }

  /** 经 helper（root, v5）把源目录 srcDir（含 sing-box + libcronet 等配套）整体写入锁定的受保护目录（install-core，
   *  B 块持久化更新）：校验主二进制 sing-box 的 sha256，配套随目录复制。proto<5 的 helper 不认（返回 ERR unknown）
   *  → 调用方据 status.ready 走 fallback。 */
  async installCore(srcDir: string): Promise<{ ok: boolean; error?: string }> {
    try {
      const path = require('path') as typeof import('path');
      const hash = sha256File(path.join(srcDir, 'sing-box'));
      const resp = await this.sendCommand(['install-core', srcDir, hash], 30_000);
      if (resp.startsWith('OK')) return { ok: true };
      // pin-mismatch（SecAudit H1 pins 白名单）：该核摘要不在 helper 的安装授权清单内——新版官方核须先更新
      // helper 获取新 pin（重装一次密码框）；同 UID 攻击者自备的任意核同样被此码拒。
      if (resp.includes('pin-mismatch'))
        return {
          ok: false,
          error: 'pin-mismatch: 该内核不在提权助手的安装白名单内，请先更新/修复提权助手',
        };
      return { ok: false, error: resp };
    } catch (e) {
      return { ok: false, error: e instanceof Error ? e.message : String(e) };
    }
  }

  /** Installs only the protected Mihomo executable, independently of legacy core updates. */
  async installMihomo(source: string): Promise<{ ok: boolean; error?: string }> {
    try {
      if (!this.capabilities.includes('install-mihomo'))
        return { ok: false, error: '提权助手需要更新才能安装 Mihomo' };
      const resp = await this.sendCommand(['install-mihomo', source, sha256File(source)], 30_000);
      if (resp.startsWith('OK')) return { ok: true };
      if (resp.includes('pin-mismatch'))
        return {
          ok: false,
          error: 'pin-mismatch: 该 Mihomo 内核不在提权助手的安装白名单内，请先更新/修复提权助手',
        };
      return { ok: false, error: resp };
    } catch (error) {
      return { ok: false, error: error instanceof Error ? error.message : String(error) };
    }
  }

  // ── socket 客户端（HTTP JSON-RPC 2.0：token\n cmd\n [args...]）────────────────────────
  private capabilities: string[] = [];
  private async sendCommand(rest: string[], timeoutMs: number): Promise<string> {
    const result = await requestHelper(
      SOCKET_PATH,
      this.token(),
      rest[0],
      rest.slice(1),
      timeoutMs
    );
    if (rest[0] === 'ping') this.capabilities = result.capabilities ?? [];
    return formatHelperResult(result);
  }

  // ── 安装 / 卸载（osascript 一次授权）──────────────────────────────────────
  /** 安装/修复 helper：生成随机 token 并持久化，osascript 以 root 跑安装脚本（弹一次密码框）。 */
  async install(): Promise<{ success: boolean; error?: string; status: HelperStatus }> {
    assertPersistentHelperProfile();
    if (!this.supported) {
      return {
        success: false,
        error: '仅 macOS 支持提权 helper',
        status: await this.computeStatus(),
      };
    }
    this.mutationInFlight = true;
    this.mutationEpoch++;
    try {
      const srcBinary = resourceManager.getMacHelperPath();
      if (!fs.existsSync(srcBinary)) {
        this.log('error', `helper 二进制缺失: ${srcBinary}`);
        return {
          success: false,
          error: 'helper 二进制缺失（构建未包含）',
          status: await this.computeStatus(),
        };
      }

      // token：复用已有，否则生成并写入独立 token 文件(0600)；root 侧安装脚本写同值。
      let token = this.token();
      if (!token) {
        token = randomBytes(16).toString('hex');
        try {
          fs.writeFileSync(this.tokenFilePath(), token, { mode: 0o600 });
          try {
            fs.chmodSync(this.tokenFilePath(), 0o600);
          } catch {
            /* best effort */
          }
        } catch (e) {
          return {
            success: false,
            error: `写入 token 失败: ${e instanceof Error ? e.message : String(e)}`,
            status: await this.computeStatus(),
          };
        }
      }

      const confDir = getUserDataPath();
      const staged = stageHelperInstallation(
        srcBinary,
        resourceManager.getBundledSingBoxPath(),
        resourceManager.getProtectedCoreDir()
      );
      let result: { success: boolean; error?: string };
      try {
        const script = this.buildInstallScript(
          staged.helper,
          staged.core,
          staged.pins,
          confDir,
          token,
          resourceManager.getProtectedCoreDir(),
          staged.helperSha256,
          staged.coreSha256,
          staged.pinsSha256
        );
        result = await this.runRootScript('shadowvpn-helper-install.sh', script);
      } finally {
        staged.dispose();
      }
      if (!result.success) {
        return { success: false, error: result.error, status: await this.computeStatus() };
      }
      // 刚 bootstrap 过 → 作废探测缓存与去抖计数（注册被重写，旧 sm 权威值/disposition 失义，不让 stale 值误导）
      this.loadedProbe = null;
      this.smStatusCache = null;
      this.smLastAuthoritative = null;
      this.firstNotLoadedAt = null;
      this.notLoadedProbes = 0;

      // 等 daemon 起来绑定 socket，再确认就绪
      let status = await this.computeStatus();
      for (let i = 0; i < 10 && !status.ready; i++) {
        await new Promise((r) => setTimeout(r, 300));
        status = await this.computeStatus();
      }
      if (status.ready) this.log('info', 'helper 安装并就绪');
      else this.log('warn', 'helper 已安装但未在预期内就绪');
      // BTM 落盘延迟由 dispositionCache mtime-key 自动处理；UI 后续 getStatus（聚焦/轮询）会读准 backgroundDisabled，
      // 仍「后台被禁用」则引导去系统设置手动开启（不走 deepRepair 自动恢复）。
      this.lastStableStatus = status; // mutation 结束后的新稳定基准
      return status.ready
        ? { success: true, status }
        : { success: false, error: '助手已安装，但未就绪；请检查系统后台权限', status };
    } catch (error) {
      return {
        success: false,
        error: error instanceof Error ? error.message : String(error),
        status: await this.computeStatus(),
      };
    } finally {
      this.mutationInFlight = false;
      this.mutationEpoch++;
    }
  }

  /** 卸载 helper：osascript 以 root 注销 daemon 并删除文件（弹一次密码框）。 */
  async uninstall(): Promise<{ success: boolean; error?: string; status: HelperStatus }> {
    assertPersistentHelperProfile();
    if (!this.supported) {
      return {
        success: false,
        error: '仅 macOS 支持提权 helper',
        status: await this.computeStatus(),
      };
    }
    this.mutationInFlight = true;
    this.mutationEpoch++;
    try {
      const result = await this.runRootScript(
        'shadowvpn-helper-uninstall.sh',
        this.buildUninstallScript()
      );
      if (!result.success) {
        return { success: false, error: result.error, status: await this.computeStatus() };
      }
      // 已 bootout → 作废探测缓存（未安装态 loaded=null，旧 sm 权威值失义）
      this.loadedProbe = null;
      this.smStatusCache = null;
      this.smLastAuthoritative = null;
      this.firstNotLoadedAt = null;
      this.notLoadedProbes = 0;
      // 清掉 app 侧 token 文件（重装会重新生成）
      try {
        fs.unlinkSync(this.tokenFilePath());
      } catch {
        /* 不存在则忽略 */
      }
      this.log('info', 'helper 已卸载');
      const status = await this.computeStatus();
      this.lastStableStatus = status; // mutation 结束后的新稳定基准（已卸载态）
      return { success: true, status };
    } finally {
      this.mutationInFlight = false;
      this.mutationEpoch++;
    }
  }

  /**
   * 后台开关状态的**权威首通道**（macOS 13+）：经 osascript JXA 调 SMAppService.statusForLegacyURL 查本 helper plist
   * 的注册状态。返回 0=NotRegistered 1=Enabled(开关开) 2=RequiresApproval(开关关) 3=NotFound；旧系统/超时/解析失败
   * → null（落到 BTM 直读）。**不读 BTM .btm 目录**——该目录受 TCC Full Disk Access 保护、GUI 进程无 FDA 恒读不到
   * （btmDisposition 在生产恒 null = R4 起「0 条 [BTM] 日志」的真根因），SMAppService 查框架零 FDA、~30ms。TTL 缓存。
   */
  private smLegacyStatus(force = false): Promise<number | null> {
    const c = this.smStatusCache;
    // force=true（!ready 时）绕 TTL 缓存强制 fresh：daemon 不运行往往是用户刚关「允许在后台」，须拿最新 sm 而非缓存
    // 旧值（否则关开关后 10s 内缓存的旧 1 会使 backgroundDisabled 误判 false → 闪「修复」按钮，过缓存窗口才转正）。
    if (!force && c && Date.now() - c.at < SM_CACHE_TTL_MS) return Promise.resolve(c.value);
    return new Promise((resolve) => {
      const js =
        `ObjC.import("ServiceManagement"); ` +
        `$.SMAppService.statusForLegacyURL($.NSURL.fileURLWithPath(${JSON.stringify(PLIST_PATH)}))`;
      execFile(
        '/usr/bin/osascript',
        ['-l', 'JavaScript', '-e', js],
        { timeout: 4000 },
        (err, stdout) => {
          let value: number | null = null;
          if (!err) {
            const n = parseInt((stdout || '').trim(), 10);
            if (!Number.isNaN(n)) value = n;
          }
          this.smStatusCache = { value, at: Date.now() };
          // 仅权威读数(1/2)记为「上次有效值」，供 computeStatus 在 sm 偶发 0/3/null 时保持（消抖，见 SM_HOLD_MS）
          if (value === 1 || value === 2) this.smLastAuthoritative = { value, at: Date.now() };
          if (value !== null && value !== this.smLoggedValue) {
            this.smLoggedValue = value;
            this.log(
              'info',
              `[SM] statusForLegacyURL=${value}（0=未注册 1=已启用 2=需批准/「允许在后台」关 3=未找到）`
            );
          }
          resolve(value);
        }
      );
    });
  }

  /** 找最新（mtime 最大）的 .btm 文件元信息；目录不可读/无文件返回 null。替代旧的 shell `ls -t`（少一次 spawn）。 */
  private findNewestBtm(): { path: string; mtimeMs: number; size: number } | null {
    try {
      const dir = '/private/var/db/com.apple.backgroundtaskmanagement';
      let best: { path: string; mtimeMs: number; size: number } | null = null;
      for (const f of fs.readdirSync(dir)) {
        if (!/^BackgroundItems-v\d+\.btm$/.test(f)) continue;
        const p = path.join(dir, f);
        const st = fs.statSync(p);
        if (!best || st.mtimeMs > best.mtimeMs)
          best = { path: p, mtimeMs: st.mtimeMs, size: st.size };
      }
      return best;
    } catch (e) {
      // 观测性：生产 GUI 无 TCC 完全磁盘访问 → EPERM/EACCES（btmDisposition 恒 null，已由 SMAppService 兜住）。单次记。
      const code = (e as { code?: string })?.code;
      if (!this.btmReadFailLogged) {
        this.btmReadFailLogged = true;
        const fda = code === 'EPERM' || code === 'EACCES';
        this.log(
          'warn',
          `[BTM] 读 .btm 目录失败 code=${code ?? '?'}${fda ? '（无完全磁盘访问/TCC，BTM 直读不可用，已改用 SMAppService 判后台开关）' : ''}`
        );
      }
      return null;
    }
  }

  /**
   * disposition 直读（带 mtime-key 缓存）。「允许在后台」(BTM allowed 位) 与「launchd 是否加载」是独立维度——
   * install-over-top 会让 loaded=true 但 allowed 位仍被清，故必须直读 disposition 判后台开关、不能用 loaded 当代理。
   * 缓存以最新 .btm 的 path:mtime:size 为 key：文件未变返缓存，btmd 改写（mtime 变）后下次访问自动失效重读 → 根治旧
   * TTL 缓存的「落盘窗口内缓存 null 毒化 ~10s」。plutil 执行/解析失败返 null 且不缓存（留待回退启发式）。
   */
  private async btmDisposition(): Promise<number | null> {
    const f = this.findNewestBtm();
    if (!f) return null; // 无文件：不缓存
    const key = `${f.path}:${f.mtimeMs}:${f.size}`;
    if (this.dispositionCache?.key === key) return this.dispositionCache.value;
    const r = await this.btmDispositionFresh(f.path);
    if (r.ok) this.dispositionCache = { key, value: r.disp }; // 仅执行成功才缓存（含「成功但无记录」=null）
    return r.ok ? r.disp : null;
  }

  /**
   * 结构化解析 .btm（NSKeyedArchiver）取本 helper 的 disposition（0x1=enabled, 0x2=allowed/「允许在后台」开关）：
   * plutil 转 xml1 → plist.parse → 遍历 $objects，对每个含 disposition 的 record 解引用其 identifier(CF$UID) 字符串、
   * 匹配本 LABEL 命中读其内联 disposition。不可用「就近 disposition」文本启发式（$objects 扁平去重、identifier 串与
   * record dict 位置无关，就近取必张冠李戴，实测如此）。多条记录（gc 窗口内新旧并存）取 generation 最大者，gen 并列
   * 取含 allowed 位者（乐观：误报<漏报）。返回 {ok:false}=plutil 执行/解析失败（回退启发式、不缓存）；{ok:true,disp:null}
   * =成功但无本 helper 记录；{ok:true,disp:N}=命中。plutil -convert json 对 CF$UID 报错，必须 xml1。.btm 644 可读零 root。
   */
  private btmDispositionFresh(
    btmPath: string
  ): Promise<{ ok: true; disp: number | null } | { ok: false }> {
    return new Promise((resolve) => {
      execFile(
        '/usr/bin/plutil',
        ['-convert', 'xml1', '-o', '-', btmPath],
        { timeout: 4000, maxBuffer: 16 * 1024 * 1024 },
        async (err, stdout) => {
          if (err || !stdout) {
            if (!this.btmReadFailLogged) {
              this.btmReadFailLogged = true;
              const k = (err as { code?: unknown })?.code;
              this.log(
                'warn',
                `[BTM] plutil 读 .btm 失败 code=${k ?? '?'}（生产 GUI 无 FDA 属预期，已改用 SMAppService 判后台开关）`
              );
            }
            resolve({ ok: false });
            return;
          }
          try {
            const { parse } = await import('plist');
            const root = parse(stdout) as { $objects?: unknown[] };
            const objs = root?.$objects;
            if (!Array.isArray(objs)) {
              resolve({ ok: false });
              return;
            }
            const deref = (v: unknown): unknown =>
              v && typeof v === 'object' && 'CF$UID' in (v as Record<string, unknown>)
                ? objs[(v as { CF$UID: number })['CF$UID']]
                : v;
            const hits: { gen: number; disp: number }[] = [];
            for (const o of objs) {
              if (
                o &&
                typeof o === 'object' &&
                typeof (o as Record<string, unknown>).disposition === 'number' &&
                'identifier' in (o as Record<string, unknown>)
              ) {
                const rec = o as { disposition: number; identifier: unknown; generation?: unknown };
                const ident = deref(rec.identifier);
                if (typeof ident === 'string' && ident.includes(LABEL)) {
                  hits.push({
                    gen: typeof rec.generation === 'number' ? rec.generation : -1,
                    disp: rec.disposition,
                  });
                }
              }
            }
            if (hits.length === 0) {
              resolve({ ok: true, disp: null }); // 成功解析、无本 helper 记录
              return;
            }
            // generation 降序；gen 并列时含 allowed 位(0x2)者优先（乐观取值）
            hits.sort((a, b) => b.gen - a.gen || (b.disp & 0x2) - (a.disp & 0x2));
            const best = hits[0];
            this.log(
              'info',
              hits.length > 1
                ? `[BTM] 多记录 matched=${hits.length}: ${hits
                    .map((h) => `gen${h.gen}=${h.disp}`)
                    .join(',')} → 取 disp=${best.disp}`
                : `[BTM] disposition=${best.disp}（0x1=enabled 0x2=allowed；&0x3===0x3 为开关开）`
            );
            resolve({ ok: true, disp: best.disp });
          } catch {
            resolve({ ok: false });
          }
        }
      );
    });
  }

  // ── 脚本生成 ─────────────────────────────────────────────────────────────
  private xmlEscape(s: string): string {
    return s
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  /** 读已装 plist 原文；读失败返回 null（视为未知，不报 mismatch）。 */
  private readPlistXml(): string | null {
    try {
      return fs.readFileSync(PLIST_PATH, 'utf8');
    } catch {
      return null;
    }
  }

  /** 读已装 plist 中烧录的 --singbox 路径；不存在/解析失败返回 null（视为未知，不报 mismatch）。 */
  private installedSingboxPath(): string | null {
    const xml = this.readPlistXml();
    return xml ? plistFlagValue(xml, '--singbox') : null;
  }

  /**
   * 读已装 plist 中烧录的 --confdir（helper 放行配置文件的目录）。
   * - 读文件失败 → undefined（未知，调用方不报 mismatch）。
   * - 有文件但无 flag → null（旧版 helper confDir=""，pathAllowed 恒拒全部 start → 真失配）。
   * - 有 flag → 烧录值原文（解 xml 实体）。
   */
  private installedConfdir(): string | null | undefined {
    const xml = this.readPlistXml();
    if (xml === null) return undefined;
    return plistFlagValue(xml, '--confdir');
  }

  private buildInstallScript(
    srcBinary: string,
    bundledSingbox: string,
    pinsSource: string,
    confDir: string,
    token: string,
    coreDir: string,
    helperSha256: string,
    coreSha256: string,
    pinsSha256: string
  ): string {
    // plist 在 JS 侧完整成形（含转义），脚本用「带引号 heredoc」原样写出，避免 shell 二次展开。
    const plist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>${LABEL}</string>
  <key>ProgramArguments</key>
  <array>
    <string>${this.xmlEscape(HELPER_DEST)}</string>
    <string>--singbox</string><string>${this.xmlEscape(coreDir + '/sing-box')}</string>
    <string>--confdir</string><string>${this.xmlEscape(confDir)}</string>
    <string>--support</string><string>${this.xmlEscape(SYSTEM_SUPPORT)}</string>
    <string>--coredir</string><string>${this.xmlEscape(coreDir)}</string>
    <string>--pins</string><string>${this.xmlEscape(CORE_PINS_DEST)}</string>
  </array>
  <key>KeepAlive</key><true/>
  <key>RunAtLoad</key><true/>
</dict>
</plist>`;

    return `#!/bin/bash
set -e
umask 077
SRC=${shq(srcBinary)}
DEST=${shq(HELPER_DEST)}
SUPPORT=${shq(SYSTEM_SUPPORT)}
PLIST=${shq(PLIST_PATH)}
# 在修改已安装服务前校验临时资源，避免用户目录权限或文件变化留下半安装状态。
test "$(/usr/bin/shasum -a 256 "$SRC" | /usr/bin/awk '{print $1}')" = ${shq(helperSha256)}
test "$(/usr/bin/shasum -a 256 ${shq(bundledSingbox)} | /usr/bin/awk '{print $1}')" = ${shq(coreSha256)}
test "$(/usr/bin/shasum -a 256 ${shq(pinsSource)} | /usr/bin/awk '{print $1}')" = ${shq(pinsSha256)}
mkdir -p /Library/PrivilegedHelperTools "$SUPPORT"
# 关键：umask 077 会把新建目录设成 700 → 普通用户 app 无法穿越该目录连接 socket(EACCES)。
# 目录必须 755 可穿越（socket 内部仍靠 token 鉴权 + token 文件 600 保护）。
chmod 755 /Library/PrivilegedHelperTools "$SUPPORT"
cp "$SRC" "$DEST.new"
chown root:wheel "$DEST.new"; chmod 755 "$DEST.new"
launchctl bootout system "$PLIST" 2>/dev/null || true
mv -f "$DEST.new" "$DEST"
printf '%s' ${shq(token)} > "$SUPPORT/helper.token"
chown root:wheel "$SUPPORT/helper.token"; chmod 600 "$SUPPORT/helper.token"
# pins 白名单（SecAudit H1）：helper 对 install-core/install-mihomo 的安装授权只认此文件。
# 拷到 root 专属位置（root:wheel 0644：helper 可读、普通用户只读不可写）——锚定后 app bundle 被同 UID
# 攻击者改写不影响已装 pins。每次装/修 helper 都用 app 当前 manifest 刷新（让新版 app 能带新核）。
install -o root -g wheel -m 0644 ${shq(pinsSource)} ${shq(CORE_PINS_DEST)}
# B 块 seed：把内置内核播种进受保护目录，作为 macOS 现役核「单一稳定真相」（root owner、755 → all 读/exec，
# 仅 root 可写）。plist 的 --singbox 锁定 $COREDIR/sing-box，故 seed 后「写/读/执行」三处路径恒一致。
# 守卫「仅当受保护目录尚无可执行 sing-box」→ 重装/修复 helper 不覆盖用户已更新的核；v4→v5 升级时目录为空、
# 从 bundle 播种当前核。macOS cronet 静态编入 sing-box，无需额外 libcronet 文件。
COREDIR=${shq(coreDir)}
BUNDLED_SB=${shq(bundledSingbox)}
mkdir -p "$COREDIR"
chown root:wheel "$COREDIR"; chmod 755 "$COREDIR"
if [ ! -x "$COREDIR/sing-box" ]; then
  cp "$BUNDLED_SB" "$COREDIR/sing-box.seed.new"
  mv -f "$COREDIR/sing-box.seed.new" "$COREDIR/sing-box"
  chown root:wheel "$COREDIR/sing-box"; chmod 755 "$COREDIR/sing-box"
  xattr -cr "$COREDIR" 2>/dev/null || true
  codesign --force --sign - "$COREDIR/sing-box" 2>/dev/null || true
fi
cat > "$PLIST" <<'SHADOWVPN_PLIST_EOF'
${plist}
SHADOWVPN_PLIST_EOF
chown root:wheel "$PLIST"; chmod 644 "$PLIST"
# launchctl enable 清的是 launchd override 层（/var/db/com.apple.xpc.launchd/disabled.*.plist），
# **不是** BTM 层（「登录项与扩展」开关，存 /var/db/com.apple.backgroundtaskmanagement/）。
# 作用：与随后的 bootstrap 配合，即便 BTM disposition 为 disallowed 也能让本会话 spawn 成功、daemon 正常跑。
# 但它**不会**恢复系统设置里的开关（开关仍显示关、重启后可能不自动加载）——程序无法翻动用户关掉的 BTM allowed 位
# （Apple SMAppService 无此 API），须由用户去「系统设置 > 通用 > 登录项与扩展」手动重新开启。幂等、无副作用。
launchctl enable system/${LABEL} 2>/dev/null || true
launchctl bootstrap system "$PLIST"
echo installed-ok
`;
  }

  private buildUninstallScript(): string {
    return `#!/bin/bash
PLIST=${shq(PLIST_PATH)}
launchctl bootout system "$PLIST" 2>/dev/null || true
rm -f "$PLIST" ${shq(HELPER_DEST)}
rm -rf ${shq(SYSTEM_SUPPORT)}
echo uninstalled-ok
`;
  }

  /** 把路径安全嵌入 osascript `do shell script "..."`：先 shq 做 shell 单引号(防 shell 注入)，再对结果做
   *  AppleScript 字符串转义(反斜杠翻倍、双引号转义)。两层引号缺一层，含撇号/引号的家目录路径即击穿引号 →
   *  静默失败或以 root 注入命令。 */
  private osaShellArg(p: string): string {
    return shq(p).replace(/\\/g, '\\\\').replace(/"/g, '\\"');
  }

  /** 写脚本到 userData 私有子目录后用 osascript 以 root 执行（弹一次密码框）。用户取消(-128)与脚本失败分开判定。
   *  TOCTOU 加固：脚本落到 0700 私有子目录 + 随机不可预测文件名 + O_EXCL 独占创建(flag 'wx' 拒绝已存在文件防抢占) +
   *  权限 0700 —— 收窄「fs 写入 → osascript root 执行」之间同用户进程改写脚本内容致任意代码以 root 运行的窗口
   *  （原落用户可写、名字可预测的 getUserDataPath()/<name>，任意本地进程可预置/改写）。 */
  private runRootScript(
    name: string,
    script: string
  ): Promise<{ success: boolean; error?: string }> {
    return new Promise((resolve) => {
      let scriptPath: string;
      try {
        // 仅当前用户可访问的私有子目录（0700）；父目录若已存在则强制收紧权限。
        const privDir = path.join(getUserDataPath(), 'priv');
        fs.mkdirSync(privDir, { recursive: true, mode: 0o700 });
        try {
          fs.chmodSync(privDir, 0o700);
        } catch {
          /* 已 0700 或无权改 → 忽略 */
        }
        // 随机文件名(不可预测) + O_EXCL 独占创建 + 0700：防攻击者预置同名文件/符号链接抢占落点。
        scriptPath = path.join(privDir, `${randomBytes(12).toString('hex')}-${name}`);
        fs.writeFileSync(scriptPath, script, { mode: 0o700, flag: 'wx' });
      } catch (e) {
        resolve({ success: false, error: e instanceof Error ? e.message : String(e) });
        return;
      }
      // 路径经 shq(shell 单引号) + AppleScript 转义嵌入，容忍空格/撇号/引号（含撇号家目录不再引号破裂）。
      const proc = spawn('/usr/bin/osascript', [
        '-e',
        `do shell script "/bin/bash ${this.osaShellArg(scriptPath)}" with administrator privileges`,
      ]);
      let stderr = '';
      proc.stderr?.on('data', (d) => {
        stderr += d.toString();
      });
      proc.on('exit', (code) => {
        try {
          fs.unlinkSync(scriptPath);
        } catch {
          /* 忽略 */
        }
        if (code === 0) resolve({ success: true });
        // 用户取消授权 → osascript 报 -128 / "User canceled"；其余非零为脚本/安装失败，透传 stderr。
        else if (/-128|User canceled/i.test(stderr))
          resolve({ success: false, error: '已取消管理员授权' });
        else resolve({ success: false, error: stderr.trim() || `osascript 退出码 ${code}` });
      });
      proc.on('error', (err) => {
        try {
          fs.unlinkSync(scriptPath);
        } catch {
          /* 退出清理已完成 */
        }
        resolve({ success: false, error: err.message });
      });
    });
  }
}
