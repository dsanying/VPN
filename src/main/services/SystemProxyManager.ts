/**
 * 系统代理管理服务
 * 负责跨平台的系统代理设置和管理
 */

import { exec, execFile } from 'child_process';
import { randomBytes } from 'crypto';
import { promisify } from 'util';
import * as fs from 'fs';
import * as path from 'path';
import { retry } from '../utils/retry';
import { getUserDataPath } from '../utils/paths';
import { system32, powershellPath, isCommandNotFoundError } from '../utils/win-system32';
import type { LogManager } from './LogManager';
import type { LogLevel } from '../../shared/types';
import {
  formatBypassForMac,
  formatBypassForWindows,
  formatBypassForLinux,
} from '../../shared/system-proxy-bypass';

const execAsync = promisify(exec);
// notifyProxyChange 用 execFile（不经 cmd /c）直起 PowerShell：彻底消除 cmd 引号歧义，
// 并保留脚本换行使 Add-Type here-string(@"..."@) 语法成立（原 exec 路径把换行压成空格会破坏 here-string）。
const execFileAsync = promisify(execFile);

export interface SystemProxyStatus {
  enabled: boolean;
  httpProxy?: string;
  httpsProxy?: string;
  socksProxy?: string;
  /**
   * 绕过列表的平台原生序列化形式(Windows=ProxyOverride 原串;macOS=逗号拼接;Linux=JSON 数组)。
   * 快照永不跨平台迁移,保留原生形式即可原样写回。缺省 = 快照来自旧版/读取失败,恢复时不触碰 bypass。
   */
  bypass?: string;
}

export interface SystemProxyMarker {
  /** 本次设置的系统代理 http/https 地址（host:port）。 */
  ourHostPort: string;
  /** 本次设置的系统代理 socks 地址（host:port）；旧 marker 缺省时按 ourHostPort 处理。 */
  ourSocksHostPort?: string;
  originalSettings?: SystemProxyStatus;
}

/**
 * 系统代理是否确实由本次/本应用设置（marker 归属判定）。
 * 必须精确 host:port 匹配（http/https 对 ourHostPort，socks 对 ourSocksHostPort ?? ourHostPort）：
 * 仅按 host 匹配会把同在本机 127.0.0.1 但不同端口的用户代理（Clash/Stash 等）误判成我们的并强关。
 */
export function isSystemProxyOwnedByMarker(
  status: SystemProxyStatus | null | undefined,
  marker: Pick<SystemProxyMarker, 'ourHostPort' | 'ourSocksHostPort'>
): boolean {
  if (!status?.enabled) return false;
  const httpTarget = marker.ourHostPort;
  const socksTarget = marker.ourSocksHostPort ?? marker.ourHostPort;
  return (
    status.httpProxy === httpTarget ||
    status.httpsProxy === httpTarget ||
    status.socksProxy === socksTarget
  );
}

export interface ISystemProxyManager {
  /**
   * 启用系统代理。bypassList = 「绕过局域网」清单（ProxyManager 传入：bypassLAN 关→[]，否则 bypassLANList ?? DEFAULT_BYPASS_LAN）；按平台格式化下发。
   */
  enableProxy(
    address: string,
    httpPort: number,
    socksPort: number,
    bypassList?: string[]
  ): Promise<void>;

  disableProxy(): Promise<void>;

  /**
   * 同步禁用系统代理（用于关机/退出等紧急场景）
   */
  disableProxySync(): void;

  getProxyStatus(): Promise<SystemProxyStatus>;

  /** 注入日志 sink（系统代理日志改走 LogManager 进 app.log）。 */
  setLogManager(lm: LogManager): void;
}

export abstract class SystemProxyBase implements ISystemProxyManager {
  protected originalSettings: SystemProxyStatus | null = null;

  private logManager?: LogManager;
  setLogManager(lm: LogManager): void {
    this.logManager = lm;
  }

  /**
   * 统一日志出口；LogManager 未注入时 fallback console（SystemProxyManager 可能早于 LogManager 初始化，不 brick）
   */
  protected log(level: LogLevel, message: string): void {
    if (this.logManager) {
      this.logManager.addLog(level, message, 'SystemProxy');
      return;
    }
    if (level === 'error' || level === 'fatal') console.error(message);
    else if (level === 'warn') console.warn(message);
    else console.log(message);
  }

  /** 持久化 marker 文件路径（userData/system-proxy.marker.json） */
  private static getMarkerPath(): string {
    return path.join(getUserDataPath(), 'system-proxy.marker.json');
  }

  /**
   * 写入持久化 marker（enableProxy 成功后调用）
   * 记录"系统代理由 暗影VPN 设置"，供崩溃/强杀后下次启动恢复与退出兜底门控使用。
   * 同步 fs API（文件极小）；失败仅告警，绝不抛出影响代理设置结果。
   * 采用唯一后缀 tmp + rename 原子替换，避免崩溃/断电留下半写 JSON 让 marker 失效。
   * originalSettings 可选：保存 enable 前的原始代理快照，供 disableProxySync（关机新建实例路径，
   * 跨平台）读回恢复——否则关机时实例 originalSettings 为 null，恢复分支不可达。
   */
  protected writeMarker(
    ourHostPort: string,
    originalSettings?: SystemProxyStatus | null,
    ourSocksHostPort?: string
  ): void {
    const filePath = SystemProxyBase.getMarkerPath();
    const tmp = `${filePath}.${process.pid}.${randomBytes(6).toString('hex')}.tmp`;
    try {
      const data: Record<string, unknown> = { ourHostPort, at: Date.now() };
      if (ourSocksHostPort) data.ourSocksHostPort = ourSocksHostPort;
      if (originalSettings) data.originalSettings = originalSettings;
      fs.writeFileSync(tmp, JSON.stringify(data));
      fs.renameSync(tmp, filePath);
    } catch (error) {
      try {
        fs.rmSync(tmp, { force: true });
      } catch {
        /* ignore */
      }
      this.log('warn', `写入系统代理 marker 失败: ${error}`);
    }
  }

  /**
   * 删除持久化 marker（disableProxy / disableProxySync 成功后调用）
   * 同步 fs API，可安全用于 process'exit' 等同步退出路径；失败仅告警，绝不抛出。
   */
  protected clearMarker(): void {
    SystemProxyBase.clearMarkerFile();
  }

  /** 删除持久化 marker（静态入口，供启动恢复清理失效 marker）；失败仅告警，绝不抛出 */
  static clearMarkerFile(): void {
    try {
      fs.rmSync(SystemProxyBase.getMarkerPath(), { force: true });
    } catch (error) {
      console.warn('删除系统代理 marker 失败:', error);
    }
  }

  /** 读取持久化 marker；文件不存在或内容损坏一律返回 null（启动恢复/退出门控用） */
  static readMarker(): SystemProxyMarker | null {
    try {
      const raw = fs.readFileSync(SystemProxyBase.getMarkerPath(), 'utf-8');
      const data = JSON.parse(raw);
      if (data && typeof data.ourHostPort === 'string' && data.ourHostPort) {
        return {
          ourHostPort: data.ourHostPort,
          ...(typeof data.ourSocksHostPort === 'string' && data.ourSocksHostPort
            ? { ourSocksHostPort: data.ourSocksHostPort }
            : {}),
          ...(data.originalSettings ? { originalSettings: data.originalSettings } : {}),
        };
      }
      return null;
    } catch {
      // ENOENT / JSON 损坏 → 视为无 marker
      return null;
    }
  }

  /**
   * 防自指：若"原始设置"已指向我们自己的代理（127.0.0.1:&lt;httpPort&gt; 或同 marker），返回 null（视为无原始）。
   * 杜绝 enableProxy 把自己设的代理当原始保存 → 之后 disableProxy 的 restore 把死端口代理设回去致全网断。
   */
  protected static stripSelf(
    status: SystemProxyStatus | null,
    address: string,
    httpPort: number
  ): SystemProxyStatus | null {
    if (!status?.enabled) return status;
    const ours = `${address}:${httpPort}`;
    const marker = SystemProxyBase.readMarker();
    const markerHostPort = marker?.ourHostPort;
    const markerSocksHostPort = marker?.ourSocksHostPort;
    const pointsToUs = (p?: string): boolean =>
      !!p && (p === ours || p === markerHostPort || p === markerSocksHostPort);
    if (
      pointsToUs(status.httpProxy) ||
      pointsToUs(status.httpsProxy) ||
      pointsToUs(status.socksProxy)
    ) {
      return null;
    }
    return status;
  }

  abstract enableProxy(
    address: string,
    httpPort: number,
    socksPort: number,
    bypassList?: string[]
  ): Promise<void>;
  abstract disableProxy(): Promise<void>;
  /** 启动期崩溃恢复的新进程没有内存快照，从持久化 marker 取回用户原始设置再恢复。 */
  protected hydrateOriginalSettingsFromMarker(): void {
    if (this.originalSettings) return;
    const original = SystemProxyBase.readMarker()?.originalSettings;
    if (original) this.originalSettings = original;
  }

  abstract disableProxySync(): void;
  abstract getProxyStatus(): Promise<SystemProxyStatus>;
}

/**
 * Windows 系统代理管理器
 * 使用注册表修改 Internet Settings
 */
export class WindowsSystemProxy extends SystemProxyBase {
  private readonly regPath =
    'HKCU\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings';

  // 用 System32 绝对路径调系统二进制，规避部分设备 PATH 缺失 C:\Windows\System32 致
  //「'reg' 不是内部或外部命令」（根因见 utils/win-system32）。构造时解析一次。
  private readonly regExe = system32('reg.exe');
  private readonly netshExe = system32('netsh.exe');
  private readonly ipconfigExe = system32('ipconfig.exe');
  private readonly psExe = powershellPath();

  async enableProxy(
    address: string,
    httpPort: number,
    socksPort: number,
    bypassList?: string[]
  ): Promise<void> {
    this.log('info', '正在设置 Windows 系统代理');

    // 先捕获原始设置(含 ProxyOverride),再把快照随 marker 落盘——顺序不可颠倒:
    // 崩溃/注销走 disableProxySync 时只有 marker 可读,无快照则原代理服务器与 bypass 均不可恢复。
    try {
      this.originalSettings = SystemProxyBase.stripSelf(
        await this.getProxyStatus(),
        address,
        httpPort
      );
      this.log('info', '已保存原始代理设置');
    } catch (error) {
      this.log('warn', `无法获取原始代理设置: ${error}`);
      // 继续执行，即使无法获取原始设置
    }

    // marker 提前写（intent）：enable 期间崩溃也留 marker，供下次启动恢复。
    this.writeMarker(`${address}:${httpPort}`, this.originalSettings, `${address}:${socksPort}`);

    try {
      // 使用重试机制设置代理
      await retry(
        async () => {
          // 关键修复：只设置 HTTP/HTTPS 代理，不设置 socks=
          // 原因：当 Windows 注册表包含 socks= 时，部分应用（尤其是 Chromium 内核）
          // 会将 WebSocket 等连接通过 SOCKS5 发送，而 SOCKS5 客户端可能先本地解析 DNS
          //（被 GFW 污染），再将污染后的 IP 发给代理 → 路由失败。
          // NekoBox 等工具也不在系统代理中设置 socks=。
          // mixed-only：SOCKS5 与 HTTP 同口（mixed inbound），需 SOCKS 的应用主动指向同一端口即可。
          const proxyServer = `http=${address}:${httpPort};https=${address}:${httpPort}`;
          await execAsync(
            `"${this.regExe}" add "${this.regPath}" /v ProxyServer /t REG_SZ /d "${proxyServer}" /f`
          );

          await execAsync(
            `"${this.regExe}" add "${this.regPath}" /v ProxyEnable /t REG_DWORD /d 1 /f`
          );

          // 代理覆盖（忽略代理列表）= 用户配置的 bypass 清单（缺省业内聚合清单，含私网/保留段 + Apple 连通性 +
          // 国内会被代理打断的 App/网银）。Windows ProxyOverride 不支持 CIDR → CIDR 转通配（v6 CIDR 跳过）、域名原样、补 <local>。
          // 对齐 Clash/Stash 系：保存原列表→开启写入→关闭还原（restoreProxySettings 负责还原）。
          const proxyOverride = formatBypassForWindows(bypassList ?? [], (e) =>
            this.log(
              'warn',
              `Windows 代理 bypass 含 cmd 非法字符，已跳过该项（不静默改写主机名）: ${e}`
            )
          );
          await execAsync(
            `"${this.regExe}" add "${this.regPath}" /v ProxyOverride /t REG_SZ /d "${proxyOverride}" /f`
          );

          // 系统代理**不写防火墙拦 QUIC**（设计决策）：CONNECT 是 TCP-only 隧道、承载不了 QUIC(UDP)→守规矩的 app
          // 在显式系统代理下会自禁 QUIC、回退 TCP→CONNECT（正确走代理）。旧版的「防火墙 block 全部 UDP443」是**blanket**、
          // 会误杀国内 QUIC（与「只拦海外代理域名 QUIC」的 route 设计不符）→ 已移除。选择性 QUIC 阻断（仅海外代理域名、
          // CN 豁免）由 sing-box route 规则在 TUN 模式实现（系统代理下 QUIC 不进核、route 够不着，靠上述 app 自禁）。
          // 仅保留 delete：清理旧版本残留的 暗影VPN_Block_QUIC 规则（升级迁移），不再 add。
          await execAsync(
            `"${this.netshExe}" advfirewall firewall delete rule name="暗影VPN_Block_QUIC"`
          ).catch(() => {});

          await this.notifyProxyChange();
        },
        {
          maxRetries: 2,
          delay: 500,
          shouldRetry: (error) => {
            const message = error.message.toLowerCase();
            if (message.includes('access denied') || message.includes('permission')) {
              return false;
            }
            // 命令未找到（PATH 缺 System32 等）重试无意义——绝对路径化后本不应出现，纵深防御
            if (isCommandNotFoundError(error)) {
              return false;
            }
            return true;
          },
          onRetry: (error, attempt) => {
            this.log('warn', `设置系统代理失败，正在进行第 ${attempt} 次重试: ${error.message}`);
          },
        }
      );

      // marker 已在 enable 前置写入（崩溃/强杀后下次启动据此恢复）
      this.log('info', 'Windows 系统代理设置成功');
    } catch (error) {
      this.log('error', `设置 Windows 系统代理失败: ${error}`);

      // 失败兜底（fail-closed）经 disableProxy 统一收口：有真实旧代理 → 恢复；originalSettings 为 null
      //（原本无代理 / 旧代理是我们自己被 stripSelf 置 null）→ ProxyEnable=0 简单关 + 清 QUIC 规则。
      // 杜绝「ProxyEnable=1 + ProxyServer 半指向我们、又无 marker」的自指残留 → 崩溃后死端口断网。
      // disableProxy 内部成功后会 clearMarker；失败则补清一次。
      try {
        await this.disableProxy();
      } catch (rollbackError) {
        this.log('error', `失败兜底关闭/恢复系统代理失败: ${rollbackError}`);
        this.clearMarker();
      }

      const errorMessage = error instanceof Error ? error.message : String(error);
      // command-not-found 的根因是 PATH 缺 System32 而非权限——给对症诊断，避免误导用户去开管理员
      if (isCommandNotFoundError(error)) {
        throw new Error(
          `设置 Windows 系统代理失败: ${errorMessage}\n\n可能的原因:\n1. 系统命令 reg/netsh 未找到，PATH 可能缺失 C:\\Windows\\System32\n2. 系统环境变量被第三方工具损坏（如 Path 值类型被改为 REG_SZ 致 %SystemRoot% 不展开）\n3. 安全软件拦截了系统命令调用`,
          { cause: error }
        );
      }
      throw new Error(
        `设置 Windows 系统代理失败: ${errorMessage}\n\n可能的原因:\n1. 权限不足，请以管理员身份运行\n2. 注册表访问被阻止\n3. 系统策略限制`,
        { cause: error }
      );
    }
  }

  async disableProxy(): Promise<void> {
    this.log('info', '正在禁用 Windows 系统代理');
    this.hydrateOriginalSettingsFromMarker();

    // 禁用代理时务必清除 QUIC 阻断规则
    await execAsync(
      `"${this.netshExe}" advfirewall firewall delete rule name="暗影VPN_Block_QUIC"`
    ).catch(() => {});

    try {
      if (this.originalSettings) {
        this.log('info', '正在恢复原始代理设置');
        await this.restoreProxySettings(this.originalSettings);
        this.originalSettings = null;
        this.log('info', '已恢复原始代理设置');
      } else {
        await execAsync(
          `"${this.regExe}" add "${this.regPath}" /v ProxyEnable /t REG_DWORD /d 0 /f`
        );
        await this.notifyProxyChange();
        this.log('info', '已禁用系统代理');
      }
      // 拆除成功 → 删除持久化 marker
      this.clearMarker();
    } catch (error) {
      this.log('error', `禁用 Windows 系统代理失败: ${error}`);
      const errorMessage = error instanceof Error ? error.message : String(error);
      throw new Error(`禁用 Windows 系统代理失败: ${errorMessage}\n\n建议手动检查系统代理设置`, {
        cause: error,
      });
    }
  }

  /**
   * 同步禁用系统代理（用于关机/退出等紧急场景）
   */
  disableProxySync(): void {
    const { execSync } = require('child_process');
    try {
      // 禁用代理时务必清除 QUIC 阻断规则
      execSync(`"${this.netshExe}" advfirewall firewall delete rule name="暗影VPN_Block_QUIC"`, {
        stdio: 'ignore',
      });
    } catch {
      /* ignore */
    }

    try {
      // 关机/注销路径:实例 originalSettings 为 null,从 marker 读快照(对齐 Linux 既有行为)。
      // 有原代理 → 恢复服务器+enable+bypass;无 → 仅关 enable(原行为)。
      const marker = SystemProxyBase.readMarker();
      const original = marker?.originalSettings;
      if (original?.enabled && (original.httpProxy || original.httpsProxy || original.socksProxy)) {
        const parts: string[] = [];
        if (original.httpProxy) parts.push(`http=${original.httpProxy}`);
        if (original.httpsProxy) parts.push(`https=${original.httpsProxy}`);
        if (original.socksProxy) parts.push(`socks=${original.socksProxy}`);
        execSync(
          `"${this.regExe}" add "${this.regPath}" /v ProxyServer /t REG_SZ /d "${parts.join(';')}" /f`,
          { stdio: 'ignore' }
        );
        execSync(`"${this.regExe}" add "${this.regPath}" /v ProxyEnable /t REG_DWORD /d 1 /f`, {
          stdio: 'ignore',
        });
      } else {
        execSync(`"${this.regExe}" add "${this.regPath}" /v ProxyEnable /t REG_DWORD /d 0 /f`, {
          stdio: 'ignore',
        });
      }
      if (original?.bypass !== undefined) {
        try {
          if (original.bypass) {
            execSync(
              `"${this.regExe}" add "${this.regPath}" /v ProxyOverride /t REG_SZ /d "${original.bypass.replace(/"/g, '')}" /f`,
              { stdio: 'ignore' }
            );
          } else {
            execSync(`"${this.regExe}" delete "${this.regPath}" /v ProxyOverride /f`, {
              stdio: 'ignore',
            });
          }
        } catch {
          /* bypass 还原失败不阻断 */
        }
      }
      // 禁用成功 → 删除持久化 marker（clearMarker 内部为同步 fs API 且不抛）
      this.clearMarker();
      execSync(`"${this.ipconfigExe}" /flushdns`, { stdio: 'ignore' });
    } catch (error) {
      this.log('error', `同步禁用 Windows 系统代理失败: ${error}`);
    }
  }

  /**
   * 读取当前系统代理。查询失败**如实上抛**（不返回 enabled:false）：调用方各自 catch
   * （index 记日志、Diagnostic/ProxyManager 映 null）。否则清理逻辑会把「查不出」当「无残留」，
   * 跳过真实代理残留。
   */
  async getProxyStatus(): Promise<SystemProxyStatus> {
    // ProxyOverride 捕获须在 enabled 判断前:代理关闭但用户留有 bypass 配置时,
    // enable 覆写后同样需要还原(否则用户配置永久丢失)。
    let bypass: string | undefined;
    try {
      const overrideResult = await execAsync(
        `"${this.regExe}" query "${this.regPath}" /v ProxyOverride`
      );
      const overrideMatch = overrideResult.stdout.match(/ProxyOverride\s+REG_SZ\s+(.+)/);
      if (overrideMatch) bypass = overrideMatch[1].trim();
    } catch {
      /* ProxyOverride 不存在或读取失败 → 快照不含 bypass,恢复时不触碰 */
    }

    const enableResult = await execAsync(`"${this.regExe}" query "${this.regPath}" /v ProxyEnable`);
    const enabled = enableResult.stdout.includes('0x1');

    if (!enabled) {
      return bypass !== undefined ? { enabled: false, bypass } : { enabled: false };
    }

    const serverResult = await execAsync(`"${this.regExe}" query "${this.regPath}" /v ProxyServer`);
    const proxyServerMatch = serverResult.stdout.match(/ProxyServer\s+REG_SZ\s+(.+)/);

    if (!proxyServerMatch) {
      return { enabled: true };
    }

    const proxyServer = proxyServerMatch[1].trim();
    const status: SystemProxyStatus = {
      enabled: true,
      ...(bypass !== undefined ? { bypass } : {}),
    };

    // 格式: http=127.0.0.1:8080;https=127.0.0.1:8080;socks=127.0.0.1:1080
    const parts = proxyServer.split(';');
    for (const part of parts) {
      const [protocol, address] = part.split('=');
      if (protocol && address) {
        const key = `${protocol.toLowerCase()}Proxy` as keyof SystemProxyStatus;
        if (key === 'httpProxy' || key === 'httpsProxy' || key === 'socksProxy') {
          status[key] = address;
        }
      }
    }

    return status;
  }

  private async restoreProxySettings(settings: SystemProxyStatus): Promise<void> {
    if (settings.enabled && (settings.httpProxy || settings.httpsProxy || settings.socksProxy)) {
      const parts: string[] = [];
      if (settings.httpProxy) parts.push(`http=${settings.httpProxy}`);
      if (settings.httpsProxy) parts.push(`https=${settings.httpsProxy}`);
      if (settings.socksProxy) parts.push(`socks=${settings.socksProxy}`);

      if (parts.length > 0) {
        const proxyServer = parts.join(';');
        await execAsync(
          `"${this.regExe}" add "${this.regPath}" /v ProxyServer /t REG_SZ /d "${proxyServer}" /f`
        );
      }

      await execAsync(`"${this.regExe}" add "${this.regPath}" /v ProxyEnable /t REG_DWORD /d 1 /f`);
    } else {
      await execAsync(`"${this.regExe}" add "${this.regPath}" /v ProxyEnable /t REG_DWORD /d 0 /f`);
      await execAsync(
        `"${this.netshExe}" advfirewall firewall delete rule name="暗影VPN_Block_QUIC"`
      ).catch(() => {});
    }

    // bypass 还原(仅快照含原始值时):enable 覆写 ProxyOverride 后不留还原则用户例外清单永久丢失。
    // 快照缺 bypass(旧版/读取失败)→ 不触碰,避免误清。失败不阻断主恢复路径。
    if (settings.bypass !== undefined) {
      try {
        if (settings.bypass) {
          await execAsync(
            `"${this.regExe}" add "${this.regPath}" /v ProxyOverride /t REG_SZ /d "${settings.bypass.replace(/"/g, '')}" /f`
          );
        } else {
          await execAsync(`"${this.regExe}" delete "${this.regPath}" /v ProxyOverride /f`).catch(
            () => {}
          );
        }
      } catch {
        /* bypass 还原失败不阻断代理主恢复 */
      }
    }

    await this.notifyProxyChange();
  }

  private async notifyProxyChange(): Promise<void> {
    // 在 Windows 上，修改注册表后需要通知系统刷新设置（PowerShell 调用 WinAPI）
    const script = `
      Add-Type -TypeDefinition @"
      using System;
      using System.Runtime.InteropServices;
      public class WinInet {
        [DllImport("wininet.dll")]
        public static extern bool InternetSetOption(IntPtr hInternet, int dwOption, IntPtr lpBuffer, int dwBufferLength);
        public const int INTERNET_OPTION_SETTINGS_CHANGED = 39;
        public const int INTERNET_OPTION_REFRESH = 37;
      }
"@
      [WinInet]::InternetSetOption([IntPtr]::Zero, 39, [IntPtr]::Zero, 0) | Out-Null
      [WinInet]::InternetSetOption([IntPtr]::Zero, 37, [IntPtr]::Zero, 0) | Out-Null
    `;

    try {
      // 换行保留：here-string @"..."@ 要求 @" 行尾、"@ 行首，不可压成单行
      // windowsHide：与 ProcessEnumerator 的 powershell 调用对齐，避免闪 PowerShell 控制台窗
      await execFileAsync(this.psExe, ['-NoProfile', '-Command', script], { windowsHide: true });
    } catch (error) {
      // 通知失败不影响代理设置，只记录警告
      this.log('warn', `通知系统刷新代理设置失败: ${error}`);
    }
  }
}

/**
 * macOS 系统代理管理器
 * 使用 networksetup 命令配置网络服务代理
 */
export class MacOSSystemProxy extends SystemProxyBase {
  async enableProxy(
    address: string,
    httpPort: number,
    socksPort: number,
    bypassList?: string[]
  ): Promise<void> {
    this.log('info', '正在设置 macOS 系统代理');

    // 先捕获原始设置(含 bypass)再写 marker——顺序不可颠倒:崩溃/关机走 disableProxySync 时
    // 只有 marker 可读,无快照则原代理与 bypass 均不可恢复(对齐 Linux 既有行为)。
    // 保存原始设置（防自指：已指向我们自己的代理 → 视为无原始，杜绝 disable restore 死端口致断网）。
    // 按"首个服务"读取，与 disable 时 restoreProxySettings 回写**全部**服务的单快照口径对称——勿用 iterate-all 的
    // getProxyStatus(那是给残留检测/清理用，会返回非首服务的代理)，否则多网卡上把以太网代理存为原始 → restore 误铺到
    // Wi-Fi 等全部服务。注：单快照 blanket 回写对"各服务代理不同"仍有损(既有设计限制，罕见配置，见设计文档)。
    try {
      const primary = (await this.getNetworkServices())[0];
      this.originalSettings = primary
        ? SystemProxyBase.stripSelf(await this.readServiceProxy(primary), address, httpPort)
        : null;
      this.log('info', '已保存原始代理设置');
    } catch (error) {
      this.log('warn', `无法获取原始代理设置: ${error}`);
      // 继续执行，即使无法获取原始设置
    }

    // marker 提前写（intent）：enable 期间崩溃也留 marker，供下次启动恢复（disable 成功/失败回滚才会删）。
    this.writeMarker(`${address}:${httpPort}`, this.originalSettings, `${address}:${socksPort}`);

    try {
      await retry(
        async () => {
          const services = await this.getNetworkServices();
          this.log('debug', `找到 ${services.length} 个网络服务`);

          for (const service of services) {
            this.log('debug', `正在为网络服务 "${service}" 设置代理`);

            await execAsync(`networksetup -setwebproxy "${service}" ${address} ${httpPort}`);
            await execAsync(`networksetup -setwebproxystate "${service}" on`);

            await execAsync(`networksetup -setsecurewebproxy "${service}" ${address} ${httpPort}`);
            await execAsync(`networksetup -setsecurewebproxystate "${service}" on`);

            await execAsync(
              `networksetup -setsocksfirewallproxy "${service}" ${address} ${socksPort}`
            );
            await execAsync(`networksetup -setsocksfirewallproxystate "${service}" on`);

            // 代理绕过列表（忽略代理列表）= 用户配置的 bypass 清单（缺省业内聚合清单，对齐 Clash/Stash）。
            // networksetup 原样接受 CIDR(v4/v6) + 域名 + *.通配（空格分隔）。保存原列表→开启写入→关闭还原。
            const bypassDomains = formatBypassForMac(bypassList ?? []);
            // 攻击面：bypass 列表是用户可控输入（设置 UI 编辑 / 备份导入注入），原用 execAsync
            // shell 字符串拼接（${bypassDomains.join(' ')}）→ 含 ;/`/$() 的项可命令注入。改 execFileAsync
            // 数组参数：每个 bypass 项作为独立 argv 元素，不经 /bin/sh -c 解析，从根本上消除注入面。
            // service/address/httpPort 同为 argv（程序内常量/系统输出，虽非外部可控但一并参数化更稳）。
            await execFileAsync('networksetup', [
              '-setproxybypassdomains',
              service,
              ...bypassDomains,
            ]);

            this.log('debug', `网络服务 "${service}" 代理设置完成`);
          }
        },
        {
          maxRetries: 2,
          delay: 500,
          shouldRetry: (error) => {
            const message = error.message.toLowerCase();
            if (message.includes('permission') || message.includes('not authorized')) {
              return false;
            }
            return true;
          },
          onRetry: (error, attempt) => {
            this.log('warn', `设置系统代理失败，正在进行第 ${attempt} 次重试: ${error.message}`);
          },
        }
      );

      // marker 已在 enable 前置写入（崩溃/强杀后下次启动据此恢复）
      this.log('info', 'macOS 系统代理设置成功');
    } catch (error) {
      this.log('error', `设置 macOS 系统代理失败: ${error}`);

      // 失败兜底（fail-closed）经 disableProxy 统一收口：有真实旧代理 → 恢复；originalSettings 为 null
      //（原本无代理，或旧代理就是我们自己被 stripSelf 置 null）→ 简单关掉全部服务。杜绝「部分 service 已
      // 半指向我们、又清掉了 marker」的自指残留——否则崩溃后所有 marker 门控失效 → 死端口断网（H3）。
      // disableProxy 内部成功后会 clearMarker；失败则补清一次。
      try {
        await this.disableProxy();
      } catch (rollbackError) {
        this.log('error', `失败兜底关闭/恢复系统代理失败: ${rollbackError}`);
        this.clearMarker();
      }

      const errorMessage = error instanceof Error ? error.message : String(error);
      throw new Error(
        `设置 macOS 系统代理失败: ${errorMessage}\n\n可能的原因:\n1. 权限不足，请授予应用网络设置权限\n2. networksetup 命令不可用\n3. 网络服务配置异常`,
        { cause: error }
      );
    }
  }

  /**
   * 禁用系统代理
   */
  async disableProxy(): Promise<void> {
    this.log('info', '正在禁用 macOS 系统代理');
    this.hydrateOriginalSettingsFromMarker();

    try {
      if (this.originalSettings) {
        this.log('info', '正在恢复原始代理设置');
        await this.restoreProxySettings(this.originalSettings);
        this.originalSettings = null;
        this.log('info', '已恢复原始代理设置');
      } else {
        const services = await this.getNetworkServices();
        for (const service of services) {
          this.log('debug', `正在禁用网络服务 "${service}" 的代理`);
          await execAsync(`networksetup -setwebproxystate "${service}" off`);
          await execAsync(`networksetup -setsecurewebproxystate "${service}" off`);
          await execAsync(`networksetup -setsocksfirewallproxystate "${service}" off`);
        }
        this.log('info', '已禁用系统代理');
      }
      // 拆除成功 → 删除持久化 marker
      this.clearMarker();
    } catch (error) {
      this.log('error', `禁用 macOS 系统代理失败: ${error}`);
      const errorMessage = error instanceof Error ? error.message : String(error);
      throw new Error(`禁用 macOS 系统代理失败: ${errorMessage}\n\n建议手动检查系统代理设置`, {
        cause: error,
      });
    }
  }

  disableProxySync(): void {
    const { execSync, execFileSync } = require('child_process');
    try {
      const activeInterfaces = execSync('networksetup -listallnetworkservices')
        .toString()
        .split('\n')
        .filter((s: string) => s && !s.includes('*') && !s.includes('Bluetooth'));

      // 关机/强杀路径:实例 originalSettings 为 null,从 marker 读快照(对齐 Linux)。
      // 有原代理 → 恢复服务器+state+bypass;无 → 全关(原行为)。单快照 blanket 口径与 async restore 一致。
      const original = SystemProxyBase.readMarker()?.originalSettings;
      const restore =
        original?.enabled && (original.httpProxy || original.httpsProxy || original.socksProxy);
      let allOff = true;
      for (const service of activeInterfaces) {
        try {
          if (restore && original) {
            for (const [flag, stateFlag, value] of [
              ['-setwebproxy', '-setwebproxystate', original.httpProxy],
              ['-setsecurewebproxy', '-setsecurewebproxystate', original.httpsProxy],
              ['-setsocksfirewallproxy', '-setsocksfirewallproxystate', original.socksProxy],
            ] as const) {
              if (value) {
                const [server, port] = value.split(':');
                execFileSync('networksetup', [flag, service, server, port], { stdio: 'ignore' });
                execFileSync('networksetup', [stateFlag, service, 'on'], { stdio: 'ignore' });
              } else {
                execSync(`networksetup ${stateFlag} "${service}" off`, { stdio: 'ignore' });
              }
            }
            if (original.bypass !== undefined) {
              try {
                const items = original.bypass.split('\n').filter(Boolean);
                // argv 参数化(与 async 路径同口径):bypass 源于用户配置/备份导入,shell 拼接有注入残面。
                execFileSync('networksetup', ['-setproxybypassdomains', service, ...items], {
                  stdio: 'ignore',
                });
              } catch {
                /* bypass 还原失败不阻断 */
              }
            }
          } else {
            execSync(`networksetup -setwebproxystate "${service}" off`, { stdio: 'ignore' });
            execSync(`networksetup -setsecurewebproxystate "${service}" off`, { stdio: 'ignore' });
            execSync(`networksetup -setsocksfirewallproxystate "${service}" off`, {
              stdio: 'ignore',
            });
          }
        } catch {
          allOff = false;
        }
      }
      // 全部服务成功关闭才删 marker；任一失败则保留，交下次启动恢复重试（避免漏关服务而 marker 已删失去兜底）
      if (allOff) this.clearMarker();
    } catch (error) {
      this.log('error', `同步禁用 macOS 系统代理失败: ${error}`);
    }
  }

  async getProxyStatus(): Promise<SystemProxyStatus> {
    // 逐服务检查：代理可能设在非首个服务上（以太网优先 / VPN / 多网卡）。与 enable/disable 遍历全部服务同口径——
    // 任一服务有启用代理即返回它，避免只看 services[0] 漏检非首服务上的残留代理（macOS 误判"无残留"）。
    // 查询失败如实上抛（不返回 enabled:false）：调用方据此保留 marker 待重试，避免「查不出」被当成「非本应用」。
    for (const service of await this.getNetworkServices()) {
      const status = await this.readServiceProxy(service);
      if (status.enabled) return status;
    }
    return { enabled: false };
  }

  /** 读单个网络服务的 http/https/socks 代理（任一启用即 enabled）。DRY 化原三段重复块。 */
  private async readServiceProxy(service: string): Promise<SystemProxyStatus> {
    const read = async (sub: string): Promise<string | undefined> => {
      const { stdout } = await execAsync(`networksetup ${sub} "${service}"`);
      if (!stdout.includes('Enabled: Yes')) return undefined;
      const server = stdout.match(/Server: (.+)/);
      const port = stdout.match(/Port: (\d+)/);
      return server && port ? `${server[1].trim()}:${port[1].trim()}` : undefined;
    };
    const status: SystemProxyStatus = { enabled: false };
    status.httpProxy = await read('-getwebproxy');
    status.httpsProxy = await read('-getsecurewebproxy');
    status.socksProxy = await read('-getsocksfirewallproxy');
    status.enabled = !!(status.httpProxy || status.httpsProxy || status.socksProxy);
    // bypass 捕获:newline 拼接存快照(项为域名/CIDR/通配,不可能含换行)。读取失败不含 bypass → 恢复不触碰。
    try {
      const { stdout } = await execAsync(`networksetup -getproxybypassdomains "${service}"`);
      if (!/there aren't any/i.test(stdout)) {
        status.bypass = stdout
          .trim()
          .split('\n')
          .map((v) => v.trim())
          .filter(Boolean)
          .join('\n');
      } else {
        status.bypass = ''; // 用户显式空清单也是须还原的状态
      }
    } catch {
      /* 读取失败 → 快照不含 bypass */
    }
    return status;
  }

  private async getNetworkServices(): Promise<string[]> {
    try {
      const { stdout } = await execAsync('networksetup -listallnetworkservices');
      const lines = stdout.split('\n');

      // 跳过首行提示 + 空行 + 以 * 开头的禁用服务 + Bluetooth PAN。
      // 排除 Bluetooth 与 disableProxySync 的退出兜底口径统一——否则 async enable 在 Bluetooth PAN 上设了代理，
      // 而 sync 退出兜底跳过它 → 残留无法被关（async/sync 服务集不一致）。
      return lines
        .slice(1)
        .map((line) => line.trim())
        .filter((line) => line && !line.startsWith('*') && !line.includes('Bluetooth'));
    } catch (error) {
      throw new Error(
        `获取网络服务列表失败: ${error instanceof Error ? error.message : String(error)}`,
        { cause: error }
      );
    }
  }

  private async restoreProxySettings(settings: SystemProxyStatus): Promise<void> {
    const services = await this.getNetworkServices();

    for (const service of services) {
      if (settings.enabled) {
        // 恢复 HTTP 代理（攻击面：set*proxy 改 execFileAsync argv，server/port 来自系统原始设置
        // 经 shell 拼接有注入残面，与 enable 路径参数化口径统一）
        if (settings.httpProxy) {
          const [server, port] = settings.httpProxy.split(':');
          await execFileAsync('networksetup', ['-setwebproxy', service, server, port]);
          await execFileAsync('networksetup', ['-setwebproxystate', service, 'on']);
        } else {
          await execFileAsync('networksetup', ['-setwebproxystate', service, 'off']);
        }

        // 恢复 HTTPS 代理
        if (settings.httpsProxy) {
          const [server, port] = settings.httpsProxy.split(':');
          await execFileAsync('networksetup', ['-setsecurewebproxy', service, server, port]);
          await execFileAsync('networksetup', ['-setsecurewebproxystate', service, 'on']);
        } else {
          await execFileAsync('networksetup', ['-setsecurewebproxystate', service, 'off']);
        }

        // 恢复 SOCKS 代理
        if (settings.socksProxy) {
          const [server, port] = settings.socksProxy.split(':');
          await execFileAsync('networksetup', ['-setsocksfirewallproxy', service, server, port]);
          await execFileAsync('networksetup', ['-setsocksfirewallproxystate', service, 'on']);
        } else {
          await execFileAsync('networksetup', ['-setsocksfirewallproxystate', service, 'off']);
        }
      } else {
        // 禁用所有代理（参数化对齐）
        await execFileAsync('networksetup', ['-setwebproxystate', service, 'off']);
        await execFileAsync('networksetup', ['-setsecurewebproxystate', service, 'off']);
        await execFileAsync('networksetup', ['-setsocksfirewallproxystate', service, 'off']);
      }

      // bypass 还原(仅快照含原始值时):enable 覆写绕过列表后不留还原则用户例外清单永久丢失。
      // argv 参数化(与 enable 同口径,杜绝注入);空串 = 用户原本空清单 → 置空还原。失败不阻断主恢复。
      if (settings.bypass !== undefined) {
        try {
          await execFileAsync('networksetup', [
            '-setproxybypassdomains',
            service,
            ...settings.bypass.split('\n').filter(Boolean),
          ]);
        } catch {
          /* bypass 还原失败不阻断代理主恢复 */
        }
      }
    }
  }
}

/**
 * Linux 系统代理管理器
 * 目前主要针对使用 GNOME 桌面环境的发行版（如 Debian/Ubuntu/Fedora）
 * 使用 gsettings 命令配置系统代理
 */
export class LinuxSystemProxy extends SystemProxyBase {
  async enableProxy(
    address: string,
    httpPort: number,
    socksPort: number,
    bypassList?: string[]
  ): Promise<void> {
    this.log('info', '正在设置 Linux 系统代理');

    // 保存原始设置（防自指：已指向我们自己的代理 → 视为无原始，杜绝 disable restore 死端口致断网。
    // 跨平台对齐：Win/macOS enableProxy 都用 stripSelf，原 Linux 直接赋值裸 getProxyStatus，
    // marker 残留指向自身时 originalSettings 会捕获自身代理，disable 恢复回去 = 死端口断网）。
    try {
      this.originalSettings = SystemProxyBase.stripSelf(
        await this.getProxyStatus(),
        address,
        httpPort
      );
      this.log('info', '已保存原始代理设置');
    } catch (error) {
      this.log('warn', `无法获取原始代理设置: ${error}`);
    }

    // marker 提前写（intent）：enable 期间崩溃/强杀也留 marker，供下次启动恢复（disable 成功/失败回滚才会删）。
    this.writeMarker(`${address}:${httpPort}`, this.originalSettings, `${address}:${socksPort}`);

    try {
      await retry(
        async () => {
          await execAsync('gsettings set org.gnome.system.proxy mode "manual"');

          await execAsync(`gsettings set org.gnome.system.proxy.http host "${address}"`);
          await execAsync(`gsettings set org.gnome.system.proxy.http port ${httpPort}`);
          await execAsync('gsettings set org.gnome.system.proxy.http enabled true');

          await execAsync(`gsettings set org.gnome.system.proxy.https host "${address}"`);
          await execAsync(`gsettings set org.gnome.system.proxy.https port ${httpPort}`);

          await execAsync(`gsettings set org.gnome.system.proxy.socks host "${address}"`);
          await execAsync(`gsettings set org.gnome.system.proxy.socks port ${socksPort}`);

          // 设置忽略列表（用户配置的 bypass 清单，缺省业内聚合清单）。gsettings ignore-hosts 为 GVariant 字符串数组，
          // 接受 CIDR + 域名；单引号包裹、逗号分隔。
          // 攻击面（与 mac/win 同源）：原 execAsync shell 双引号拼接 ignoreList，bypass 项含
          // $()/反引号时在双引号内仍展开 → 命令注入（原注释"无注入风险"误判）。改 execFileAsync argv 参数化，
          // ignoreList 作为独立 argv 元素不经 /bin/sh -c 解析，从根本上消除注入面。
          const hosts = formatBypassForLinux(bypassList ?? []);
          const ignoreList = `[${hosts.map((h) => `'${h}'`).join(', ')}]`;
          await execFileAsync('gsettings', [
            'set',
            'org.gnome.system.proxy',
            'ignore-hosts',
            ignoreList,
          ]);
        },
        { maxRetries: 1, delay: 500 }
      );
      this.log('info', 'Linux 系统代理设置成功');
    } catch (error) {
      this.log('error', `设置 Linux 系统代理失败: ${error}`);
      // 失败兜底（fail-closed，与 Win/macOS 同口径）：有真实旧代理 → 恢复；无快照 → 置 none，避免半写残留
      // 指向本应用死端口。disableProxy 成功会清 marker，失败则保留 marker 交下次启动重试。
      try {
        await this.disableProxy();
      } catch (rollbackError) {
        this.log('error', `失败兜底关闭/恢复 Linux 系统代理失败: ${rollbackError}`);
        this.clearMarker();
      }
      throw error;
    }
  }

  /**
   * 从 "host:port" 健壮拆分出 host/port。用 lastIndexOf(':') 取**最后一个**冒号作端口分隔符——
   * getProxyStatus 拼的恒是 `${host}:${port}`（host 为 gsettings 返回的裸地址），故对 IPv4/域名/
   * 裸 IPv6（如 ::1:8080 → host=::1, port=8080）均正确拆分。
   * 缺端口（无 ':' 或端口非数字/越界）→ 返回 null，调用方据此不进恢复分支（置 none）。
   */
  private static splitHostPort(httpProxy?: string): { host: string; port: number } | null {
    if (!httpProxy) return null;
    const idx = httpProxy.lastIndexOf(':');
    if (idx <= 0) return null; // 无 ':' 或以 ':' 开头（无 host）
    const host = httpProxy.slice(0, idx);
    const port = parseInt(httpProxy.slice(idx + 1), 10);
    if (!host || !Number.isFinite(port) || port <= 0 || port > 65535) return null;
    return { host, port };
  }

  /**
   * 三 schema 的恢复计划（capture-three）：hp 非空=回写该快照值；null=该 schema 原本未设，须**清空**
   * （host=''）以**撤销 enableProxy 期对它的写入**——enableProxy 无条件把 https/socks host 写成
   * 127.0.0.1，若不清，disable 后会残留指向 暗影VPN 死端口的 https/socks（且 mode 因 http 存在保持 manual）。
   */
  private static restorePlan(
    snap: SystemProxyStatus | null
  ): Array<{ schema: 'http' | 'https' | 'socks'; hp: { host: string; port: number } | null }> {
    return [
      { schema: 'http', hp: LinuxSystemProxy.splitHostPort(snap?.httpProxy) },
      { schema: 'https', hp: LinuxSystemProxy.splitHostPort(snap?.httpsProxy) },
      { schema: 'socks', hp: LinuxSystemProxy.splitHostPort(snap?.socksProxy) },
    ];
  }

  async disableProxy(): Promise<void> {
    this.log('info', '正在禁用 Linux 系统代理');
    this.hydrateOriginalSettingsFromMarker();
    try {
      // 三平台对称：原仅置 mode=none 丢弃 originalSettings，用户原始代理配置永久丢失
      //（Win/macOS disableProxy 都 restoreProxySettings）。有原始快照（manual + host:port）→ 恢复；否则置 none。
      const restored = await this.restoreOriginalProxyAsync();
      if (!restored) {
        await execFileAsync('gsettings', ['set', 'org.gnome.system.proxy', 'mode', 'none']);
        this.log('info', '已禁用系统代理');
      }
      // 拆除成功 → 删除持久化 marker
      this.clearMarker();
    } catch (error) {
      // 跨平台：恢复/禁用失败时不删 marker——保留供下次启动重试（与 macOS disableProxySync
      // allOff 才删 marker 策略一致）。原 catch 静默吞错 + marker 已清 → 用户原始代理丢失无任何可观测信号。
      this.log('error', `禁用 Linux 系统代理失败（保留 marker 供下次重试）: ${error}`);
    }
  }

  /**
   * 异步恢复原始代理配置（disableProxy 用）。返回 true=已恢复原始代理；false=无有效快照（调用方置 none）。
   */
  private async restoreOriginalProxyAsync(): Promise<boolean> {
    const plan = LinuxSystemProxy.restorePlan(this.originalSettings);
    // bypass 还原独立于代理还原:「无代理但有绕过清单」的用户同样需要拿回 ignore-hosts,
    // 须在 enabled 早退前执行(否则该边缘配置永远丢失)。
    await this.restoreBypassAsync(this.originalSettings?.bypass);
    if (!this.originalSettings?.enabled || plan.every((p) => !p.hp)) return false;
    this.log('info', '正在恢复原始代理设置');
    // capture-three + 对称撤销：set 用户原本设了的 schema、clear 原本未设的（见 restorePlan）。
    // 攻击面收口（与 #213 enable 路径硬化口径统一）：host 来自系统既有 gsettings（可被 dconf 投毒含
    // $()/反引号/分号等），改 execFileAsync argv——host 作独立参数下发、不经 /bin/sh -c 插值，杜绝命令注入。
    await execFileAsync('gsettings', ['set', 'org.gnome.system.proxy', 'mode', 'manual']);
    for (const { schema, hp } of plan) {
      const base = `org.gnome.system.proxy.${schema}`;
      if (hp) {
        await execFileAsync('gsettings', ['set', base, 'host', hp.host]);
        await execFileAsync('gsettings', ['set', base, 'port', String(hp.port)]);
        if (schema === 'http') await execFileAsync('gsettings', ['set', base, 'enabled', 'true']);
      } else {
        // 撤销 enable 期对未设 schema 的写入：清空 host（GNOME 仅 http 有 enabled 键，一并置 false）
        await execFileAsync('gsettings', ['set', base, 'host', '']);
        if (schema === 'http') await execFileAsync('gsettings', ['set', base, 'enabled', 'false']);
      }
    }
    this.originalSettings = null;
    this.log('info', '已恢复原始代理设置');
    return true;
  }

  /** ignore-hosts 还原(仅快照含原始值时):enable 覆写后不留还原则用户例外清单永久丢失。
   * 快照缺 bypass(旧版/读取失败)→ 不触碰。失败不阻断主恢复路径。 */
  private async restoreBypassAsync(bypass: string | undefined): Promise<void> {
    if (bypass === undefined) return;
    try {
      const items = JSON.parse(bypass) as string[];
      if (!Array.isArray(items)) return;
      const gvariant = `[${items.map((h) => `'${h.replace(/'/g, "''")}'`).join(', ')}]`;
      await execFileAsync('gsettings', ['set', 'org.gnome.system.proxy', 'ignore-hosts', gvariant]);
    } catch {
      /* bypass 还原失败不阻断代理主恢复 */
    }
  }

  async getProxyStatus(): Promise<SystemProxyStatus> {
    try {
      // ignore-hosts 捕获须在 mode 判断前:代理关闭(mode none)但用户留有绕过清单时,
      // enable 覆写后同样需要还原(JSON 数组字符串存快照)。读取失败不含 bypass → 恢复不触碰。
      let bypass: string | undefined;
      try {
        const hostsResult = await execAsync('gsettings get org.gnome.system.proxy ignore-hosts');
        const raw = hostsResult.stdout.trim();
        // 仅 GVariant 数组形状("['a', 'b']")才采信——空输出/异常文本按读取失败处理(不含 bypass)。
        if (raw.startsWith('[')) {
          const items = [...raw.matchAll(/'((?:[^']|'')*)'/g)].map((m) => m[1].replace(/''/g, "'"));
          bypass = JSON.stringify(items);
        }
      } catch {
        /* 读取失败 → 快照不含 bypass */
      }

      const modeResult = await execAsync('gsettings get org.gnome.system.proxy mode');
      if (!modeResult.stdout.includes("'manual'"))
        return bypass !== undefined ? { enabled: false, bypass } : { enabled: false };

      // capture-three：分别采集 http/https/socks 三 schema 的 host:port（GNOME manual 三者独立存储）。
      // 只回写用户原本设了的（host 非空），避免恢复时把 http 扇出到未设的 https/socks 制造假 socks。
      const collect = async (schema: string): Promise<string | undefined> => {
        const host = (await execAsync(`gsettings get org.gnome.system.proxy.${schema} host`)).stdout
          .replace(/'/g, '')
          .trim();
        if (!host) return undefined;
        // gsettings guint 端口带 GVariant 前缀（如 "uint32 8080"）→ 剥前缀取纯数字（否则
        // splitHostPort 的 parseInt 恒 NaN → 恢复分支永不触发，假绿测试绕过）。
        const port = (await execAsync(`gsettings get org.gnome.system.proxy.${schema} port`)).stdout
          .replace(/^uint\d+\s+/i, '')
          .trim();
        return `${host}:${port}`;
      };
      const httpProxy = await collect('http');
      const httpsProxy = await collect('https');
      const socksProxy = await collect('socks');
      // 三者全空 = 无实际代理（用户清了 host），不误报 enabled（否则 advisory 弹 ":port"）。
      if (!httpProxy && !httpsProxy && !socksProxy)
        return bypass !== undefined ? { enabled: false, bypass } : { enabled: false };

      return {
        enabled: true,
        httpProxy,
        httpsProxy,
        socksProxy,
        ...(bypass !== undefined ? { bypass } : {}),
      };
    } catch (error) {
      // 查询失败如实上抛（与 Windows/macOS 同口径）：调用方据此保留 marker，不把「查不出」当「未启用」。
      throw error instanceof Error ? error : new Error(String(error));
    }
  }

  /**
   * 同步禁用系统代理（关机/崩溃兜底路径，跨平台：原赤裸置 none 不恢复 originalSettings，
   * 与 disableProxy 行为分裂——正常退出恢复原始代理，异常/关机退出抹成 none）。
   */
  disableProxySync(): void {
    const { execFileSync } = require('child_process');
    // 攻击面收口：gsettings 经 execFileSync argv 下发——host 来自系统 gsettings 可投毒，
    // argv 形式不经 /bin/sh -c 插值。best-effort，关机语境不抛；记录是否有一条真生效（gsettingsOk）。
    let gsettingsOk = false;
    const gset = (args: string[]): void => {
      try {
        execFileSync('gsettings', args, { stdio: 'ignore' });
        gsettingsOk = true;
      } catch {
        /* best-effort，关机语境不抛 */
      }
    };
    // 跨平台：关机时 syncCleanupOnExit 新建实例（originalSettings=null），需从 marker 读回
    // enableProxy 时持久化的原始快照。无 marker 或快照无效 → 置 none（用户原本无代理）。
    const marker = SystemProxyBase.readMarker();
    const snap = this.originalSettings ?? marker?.originalSettings ?? null;
    const plan = LinuxSystemProxy.restorePlan(snap);
    if (snap?.enabled && plan.some((p) => p.hp)) {
      // capture-three + 对称撤销（与 restoreOriginalProxyAsync 一致）：set 原本设了的、clear 原本未设的。
      gset(['set', 'org.gnome.system.proxy', 'mode', 'manual']);
      for (const { schema, hp } of plan) {
        const base = `org.gnome.system.proxy.${schema}`;
        if (hp) {
          gset(['set', base, 'host', hp.host]);
          gset(['set', base, 'port', String(hp.port)]);
          if (schema === 'http') gset(['set', base, 'enabled', 'true']);
        } else {
          gset(['set', base, 'host', '']);
          if (schema === 'http') gset(['set', base, 'enabled', 'false']);
        }
      }
    } else {
      // 无原始代理 → 置 none
      gset(['set', 'org.gnome.system.proxy', 'mode', 'none']);
    }
    // bypass 还原(仅快照含原始值时):独立于代理恢复——无代理用户也可能有 ignore-hosts 配置。
    if (snap?.bypass !== undefined) {
      try {
        const items = JSON.parse(snap.bypass) as string[];
        if (Array.isArray(items)) {
          const gvariant = `[${items.map((h) => `'${h.replace(/'/g, "''")}'`).join(', ')}]`;
          gset(['set', 'org.gnome.system.proxy', 'ignore-hosts', gvariant]);
        }
      } catch {
        /* bypass 还原失败不阻断 */
      }
    }
    this.originalSettings = null; // 与 restoreOriginalProxyAsync 对称置 null
    // 仅当 gsettings 真生效才删 marker（与 async disableProxy 的「失败保 marker 供下次重试」对齐）。
    // 关机时 gsettings 不可用 → 全部 gset 失败 → 保留 marker（含持久化 originalSettings）供下次启动重试恢复，
    // 不静默丢回滚信号。enableProxy 仅走 GNOME 路径，故以 gsettings 是否生效为准。
    if (gsettingsOk) this.clearMarker();
    try {
      // KDE（best-effort，无原始快照恢复——KDE 路径未在 enableProxy 采集 originalSettings）。
      // EdgeAudit L2：KDE Plasma 6 无 kwriteconfig5（改名 kwriteconfig6）→ 单写 5 在新版静默失败，
      // 关机残留代理。5/6 依次尝试，任一成功即止。
      const kwriteArgs = [
        '--file',
        'kioslaverc',
        '--group',
        'Proxy Settings',
        '--key',
        'ProxyType',
        '0',
      ];
      for (const bin of ['kwriteconfig5', 'kwriteconfig6']) {
        try {
          execFileSync(bin, kwriteArgs, { stdio: 'ignore' });
          break;
        } catch (e: any) {
          // ENOENT = 该版本二进制不存在 → 试下一个；其它错误（权限等）同样没有更好出路，继续兜底。
          if (e?.code !== 'ENOENT') break;
        }
      }
    } catch {
      /* ignore */
    }
  }
}

export function createSystemProxyManager(): ISystemProxyManager {
  const platform = process.platform;

  if (platform === 'win32') {
    return new WindowsSystemProxy();
  } else if (platform === 'darwin') {
    return new MacOSSystemProxy();
  } else if (platform === 'linux') {
    return new LinuxSystemProxy();
  }

  throw new Error(`不支持平台: ${platform}`);
}
