import { fetchPublisherReleases } from './github-release-source';
import { readPublisherResponse } from './github-release-network';
import { createHash, randomUUID } from 'crypto';
import { normalizeAssetDigest } from './singbox-asset';
/**
 * 更新检查服务
 * 通过 GitHub API 检查新版本并支持下载
 */

import { app, shell, BrowserWindow, dialog, net, type Session } from 'electron';
import * as fs from 'fs';
import * as path from 'path';
import { LogManager } from './LogManager';
import type { UpdateInfo, UpdateCheckResult, UpdateProgress } from '../../shared/types/update';
import { UpdateRestartStateStore } from './update-restart-state';
import { effectiveAppVersion, tryRendererHotSwap } from './renderer-hot-swap';
import { APP_USER_AGENT } from '../../shared/constants';
import { getUserDataPath } from '../utils/paths';
import { system32 } from '../utils/win-system32';
import { compareSemver } from '../../shared/version';
import { githubDownloadCandidates, normalizeGhProxyPrefix } from '../../shared/gh-proxy';
import type { UserConfig } from '../../shared/types';
import { IPC_CHANNELS } from '../../shared/ipc-channels';
import { createIdleTimeout, parseExpectedBytes } from './download-hardening';
import { findSuitableUpdateAsset } from './update-asset';
import { UpdateNetwork } from './UpdateNetwork';
import {
  buildWindowsUpdateVbs,
  buildLinuxAppImageScript,
  buildLinuxDebScript,
  buildMacUpdateScript,
  macAppBundleFromExe,
} from './update-install-script';
import { mt } from '../i18n';

// 下载停滞超时：连接/下载 30s 无数据即视为卡死 → abort + 失败兜底（github 链接依次尝试候选镜像）。
// 防永久挂起致更新永不 resolve（进度窗/对话框永久转圈）。正常下载持续有 data、不断重置、不会误触发。
const DOWNLOAD_IDLE_TIMEOUT_MS = 30_000;

export class UpdateService {
  private preparation: Promise<UpdateCheckResult> | null = null;
  private installation: Promise<boolean> | null = null;
  private readyUpdate: { info: UpdateInfo; filePath: string; attempted: boolean } | null = null;

  /** Scheduling belongs to GlobalUpdateService. Kept for legacy startup callers. */

  async installPreparedUpdate(): Promise<void> {
    if (!this.readyUpdate) throw new Error('No prepared software update');
    if (!(await this.installUpdate(this.readyUpdate.filePath)))
      throw new Error('Software update installation failed');
  }

  /**
   * 整包软件更新的「无打扰自动安装」可行性判定（index.ts 空闲自动安装闸门用）:
   * - 已有已校验的就绪安装包;
   * - 且不需要途中再向用户征询——Linux deb 形态安装前必经 confirmDebElevation 授权说明框,
   *   自动路径弹出它是惊吓,故 deb 留给页脚「重启更新」手动入口;其余形态(hot-swap /
   *   mac dmg / win nsis / AppImage)安装途中无任何交互。
   */
  canAutoInstallPreparedUpdate(): boolean {
    return (
      !!this.readyUpdate &&
      !this.readyUpdate.attempted &&
      !this.isDebUpdateForm(this.readyUpdate.filePath)
    );
  }

  confirmUpdateStartup(): void {
    if (!app.isPackaged) return;
    const token = process.argv
      .find((arg) => arg.startsWith('--shadow-vpn-update-token='))
      ?.split('=')[1];
    if (!token || !/^[0-9a-f-]{36}$/i.test(token)) return;
    const directory = path.dirname(this.pendingPath());
    fs.mkdirSync(directory, { recursive: true });
    fs.writeFileSync(path.join(directory, `confirm-${token}`), app.getVersion(), { mode: 0o600 });
  }

  private pendingPath(): string {
    return path.join(getUserDataPath(), 'updates', 'pending.json');
  }

  private savePending(): void {
    if (!this.readyUpdate) return;
    const target = this.pendingPath();
    fs.mkdirSync(path.dirname(target), { recursive: true });
    const record = {
      schema: 1,
      platform: process.platform,
      arch: process.arch,
      info: this.readyUpdate.info,
      attempted: this.readyUpdate.attempted,
    };
    fs.writeFileSync(`${target}.tmp`, JSON.stringify(record), { mode: 0o600 });
    fs.renameSync(`${target}.tmp`, target);
  }

  private async restorePending(): Promise<boolean> {
    const target = this.pendingPath();
    if (!fs.existsSync(target)) return false;
    let record;
    try {
      record = JSON.parse(fs.readFileSync(target, 'utf8'));
    } catch {
      fs.unlinkSync(target);
      return false;
    }
    if (
      !record ||
      typeof record.info?.version !== 'string' ||
      record.schema !== 1 ||
      record.platform !== process.platform ||
      record.arch !== process.arch ||
      // 用生效版本（含热更覆盖）判定：热替换已生效的版本的遗留 pending 记录视为过期清除。
      !this.isNewerVersion(record.info?.version?.replace(/^v/, '') ?? '', effectiveAppVersion())
    ) {
      fs.unlinkSync(target);
      return false;
    }
    const info = record.info as UpdateInfo;
    let filePath: string;
    try {
      filePath = this.installerPath(info);
    } catch {
      fs.unlinkSync(target);
      return false;
    }
    // 恢复时重新取得官方摘要，不能信任可编辑的本地状态文件提供的摘要。
    const digest = await this.officialAssetDigest(info.downloadUrl);
    const hash = createHash('sha256');
    if (!fs.existsSync(filePath)) {
      fs.unlinkSync(target);
      return false;
    }
    for await (const chunk of fs.createReadStream(filePath)) hash.update(chunk);
    if (hash.digest('hex') !== digest) {
      fs.unlinkSync(target);
      fs.unlinkSync(filePath);
      return false;
    }
    this.verifiedDownloads.set(filePath, digest);
    this.readyUpdate = { info, filePath, attempted: record.attempted === true };
    this.updateProgress({ status: 'downloaded', percentage: 100, message: mt('updReadyTitle') });
    return true;
  }

  private installerPath(info: UpdateInfo): string {
    if (
      !info.fileName ||
      path.basename(info.fileName) !== info.fileName ||
      info.fileName === '.' ||
      info.fileName === '..' ||
      decodeURIComponent(new URL(info.downloadUrl).pathname.split('/').pop() ?? '') !==
        info.fileName ||
      !/^https:\/\/github\.com\/dsanying\/VPN\/releases\/download\//.test(info.downloadUrl)
    )
      throw new Error('Invalid official update asset');
    const dir = path.join(getUserDataPath(), 'updates');
    fs.mkdirSync(dir, { recursive: true });
    return path.join(dir, info.fileName);
  }

  /** 手动与自动入口都先静默下载，完成后才允许安装。 */
  prepareUpdate(includePrerelease = false): Promise<UpdateCheckResult> {
    if (this.preparation) return this.preparation;
    this.preparation = (async () => {
      if (!app.isPackaged) return { hasUpdate: false, error: mt('updDevelopment') };
      if (!this.readyUpdate) await this.restorePending();
      if (this.readyUpdate) return { hasUpdate: true, updateInfo: this.readyUpdate.info };
      const result = await this.checkForUpdate(includePrerelease);
      if (result.hasUpdate && result.updateInfo) {
        const filePath = await this.downloadUpdate(result.updateInfo);
        if (!filePath) return { hasUpdate: false, error: this.downloadProgress.error };
      }
      return result;
    })()
      .catch((error: unknown) => ({ hasUpdate: false, error: String(error) }))
      .finally(() => {
        this.preparation = null;
      });
    return this.preparation;
  }

  private verifiedDownloads = new Map<string, string>();
  private assetDigests = new Map<string, string>();
  private async officialAssetDigest(url: string): Promise<string> {
    if (!this.assetDigests.has(url)) {
      const releases = await this.fetchReleases();
      for (const release of releases)
        for (const asset of release.assets ?? []) {
          const digest = normalizeAssetDigest(asset);
          if (digest && typeof asset.browser_download_url === 'string')
            this.assetDigests.set(asset.browser_download_url, digest);
        }
    }
    const digest = this.assetDigests.get(url);
    if (!digest) throw new Error('无法取得应用安装包的官方 SHA-256，已中止下载');
    return digest;
  }

  private logManager: LogManager;
  private mainWindow: BrowserWindow | null = null;
  private downloadProgress: UpdateProgress = {
    status: 'idle',
    percentage: 0,
    message: '',
  };
  private cleanupCallback: (() => Promise<void>) | null = null;
  // #60：注入配置读取器（仅用于读 ghProxyPrefix 下载镜像前缀），构造后注入。未配置→null（直连，旧行为）。
  // 与 CoreUpdateService.configProvider / CoreDownloader 同口径——App 自更新与内核/资源下载共用同一 gh 加速前缀。
  private configProvider: (() => Promise<UserConfig | null>) | null = null;
  // 更新重启状态恢复：退出前记录「代理当时是否在跑」（index.ts 注入），重启后 startup-tasks 据此恢复连接。
  private stateProvider: (() => { proxyRunning: boolean }) | null = null;
  private updateRestartStore: UpdateRestartStateStore | null = null;
  // 更新链路统一会话层（类2：viaProxy/port 决策已收口到 UpdateNetwork.resolveSessionForMainUpdate，providers
  // 由 index.ts 一次注入 updateNetwork.setMainUpdateProviders；本服务只持 updateNetwork 引用）。
  // 未注入 → updateSession 返回 undefined（net.request 回落 default session，旧行为兜底）。
  private updateNetwork: UpdateNetwork | null = null;

  constructor(logManager: LogManager) {
    this.logManager = logManager;
  }

  /**
   * 设置清理回调函数
   * 在安装更新前会调用此函数来停止代理进程等资源
   */
  setCleanupCallback(callback: () => Promise<void>): void {
    this.cleanupCallback = callback;
  }

  /** #60：注入配置读取器（读 ghProxyPrefix）。仿 CoreUpdateService.setConfigProvider，构造后由 index.ts 注入。 */
  setConfigProvider(provider: () => Promise<UserConfig | null>): void {
    this.configProvider = provider;
  }

  /**
   * 注入代理运行态读取器 + 更新重启标记存储（均构造后由 index.ts 注入）。
   * 安装更新退出前记录「代理当时是否在跑」，供重启后恢复更新前的连接状态。
   */
  setUpdateRestartCapture(
    stateProvider: () => { proxyRunning: boolean },
    store: UpdateRestartStateStore
  ): void {
    this.stateProvider = stateProvider;
    this.updateRestartStore = store;
  }

  /** 安装更新退出前记录运行态（失败安全：标记写不出时行为退化为现状——重启后按 autoConnect 决定）。 */
  private captureUpdateRestartState(targetVersion: string): void {
    if (!this.stateProvider || !this.updateRestartStore) return;
    try {
      this.updateRestartStore.write({
        reason: 'app-update',
        proxyRunning: this.stateProvider().proxyRunning,
        targetVersion,
        at: new Date().toISOString(),
      });
      this.logManager.addLog('info', '已记录更新前运行态，重启后恢复连接', 'UpdateService');
    } catch (error) {
      this.logManager.addLog(
        'warn',
        `记录更新前运行态失败（重启后按常规逻辑启动）: ${error instanceof Error ? error.message : String(error)}`,
        'UpdateService'
      );
    }
  }

  /** 注入更新链路统一会话层（类2：决策 providers 改由 index.ts 注入 updateNetwork.setMainUpdateProviders）。 */
  setUpdateNetwork(updateNetwork: UpdateNetwork): void {
    this.updateNetwork = updateNetwork;
  }

  /**
   * 更新链路（检查/下载）统一会话。viaProxy/port 决策收口到 UpdateNetwork.resolveSessionForMainUpdate（类2，
   * 三链路单点防漂移）：proxyRunning×updateInPort 求值、端口不可用回落直连、
   * 经 sessionForOrDirect 绝不消费 default session。未注入 updateNetwork → undefined（旧行为兜底）；
   * 极罕见 direct 也 reject → undefined 守 net.request「绝不抛」契约。
   */
  private async updateSession(): Promise<Session | undefined> {
    if (!this.updateNetwork) return undefined;
    return this.updateNetwork.resolveSessionForMainUpdate().catch(() => undefined);
  }

  /** 读用户配置的 GitHub 加速前缀（规范化）。未配置/读失败 → undefined（直连兜底，不抛）。 */
  private async resolveGhPrefix(): Promise<string | undefined> {
    try {
      const cfg = this.configProvider ? await this.configProvider() : null;
      const raw = cfg?.ghProxyPrefix;
      return raw ? (normalizeGhProxyPrefix(raw) ?? undefined) : undefined;
    } catch {
      return undefined;
    }
  }

  setMainWindow(window: BrowserWindow | null): void {
    this.mainWindow = window;
  }

  /** 网络切换/断连瞬态错误（TUN 起来、断网重连，启动期常见）：不报刺眼 error，延迟重试一次再定论。 */
  private isTransientNetworkError(msg: string): boolean {
    return /ERR_NETWORK_CHANGED|ERR_INTERNET_DISCONNECTED|ERR_NETWORK_IO_SUSPENDED|ERR_NAME_NOT_RESOLVED|ECONNRESET|ETIMEDOUT|socket hang up/i.test(
      msg
    );
  }

  /**
   * 检查更新（retried：内部一次性重试标记，瞬态网络错误延迟后自重试用）
   */
  async checkForUpdate(includePrerelease = false, retried = false): Promise<UpdateCheckResult> {
    try {
      this.logManager.addLog('info', '开始检查更新...', 'UpdateService');
      this.updateProgress({ status: 'checking', percentage: 0, message: '正在检查更新...' });

      const releases = await this.fetchReleases();

      const validReleases = releases
        .filter((r: any) => includePrerelease || !r.prerelease)
        .sort(
          (a: any, b: any) =>
            new Date(b.published_at).getTime() - new Date(a.published_at).getTime()
        );

      if (validReleases.length === 0) {
        this.logManager.addLog('warn', '未找到任何发布版本', 'UpdateService');
        this.updateProgress({ status: 'no-update', percentage: 0, message: '未找到发布版本' });
        return { hasUpdate: false };
      }

      const latestRelease = validReleases[0];
      // 生效版本 = 磁盘版本与热更覆盖版本取新：渲染端热替换已把界面更到 N 时，不再把 N 当「新版本」
      // 重复弹窗重复下载（app.getVersion() 仍是磁盘旧版本，直到某个 dist/main 有变化的版本触发整包安装）。
      const currentVersion = effectiveAppVersion();
      const latestVersion = latestRelease.tag_name.replace(/^v/, '');

      if (!this.isNewerVersion(latestVersion, currentVersion)) {
        this.logManager.addLog('info', `当前已是最新版本: ${currentVersion}`, 'UpdateService');
        this.updateProgress({ status: 'no-update', percentage: 0, message: '当前已是最新版本' });
        return { hasUpdate: false };
      }

      const asset = this.findSuitableAsset(latestRelease.assets);

      if (!asset) {
        this.logManager.addLog('warn', '未找到适合当前平台的安装包', 'UpdateService');
        this.updateProgress({
          status: 'no-update',
          percentage: 0,
          message: '未找到适合当前平台的安装包',
        });
        return { hasUpdate: false };
      }

      const digest = normalizeAssetDigest(asset);
      if (digest) this.assetDigests.set(asset.browser_download_url, digest);
      const updateInfo: UpdateInfo = {
        version: latestRelease.tag_name,
        title: latestRelease.name || latestRelease.tag_name,
        releaseNotes: latestRelease.body || '',
        downloadUrl: asset.browser_download_url,
        fileSize: asset.size,
        publishedAt: latestRelease.published_at,
        isPrerelease: latestRelease.prerelease,
        fileName: asset.name,
      };

      this.logManager.addLog('info', `发现新版本: ${latestVersion}`, 'UpdateService');
      this.updateProgress({
        status: 'update-available',
        percentage: 0,
        message: `发现新版本 ${latestVersion}`,
      });

      return { hasUpdate: true, updateInfo };
    } catch (error: any) {
      const errorMessage = error?.message || '检查更新失败';
      const transient = this.isTransientNetworkError(errorMessage);
      // 网络切换/瞬态（TUN 起来、断网重连，启动期常见）：不报刺眼 error；首次延迟 5s 自重试一次（等网络稳定）。
      if (transient && !retried) {
        this.logManager.addLog(
          'info',
          `网络切换中，5s 后重试检查更新: ${errorMessage}`,
          'UpdateService'
        );
        await new Promise((r) => setTimeout(r, 5000));
        return this.checkForUpdate(includePrerelease, true);
      }
      // 重试后仍失败的瞬态 → warn + 静默（no-update），不弹 error UI；其它 → error。
      this.logManager.addLog(
        transient ? 'warn' : 'error',
        `检查更新失败: ${errorMessage}`,
        'UpdateService'
      );
      this.updateProgress({
        status: transient ? 'no-update' : 'error',
        percentage: 0,
        message: '检查更新失败',
        error: errorMessage,
      });
      return { hasUpdate: false, error: errorMessage };
    }
  }

  async downloadUpdate(updateInfo: UpdateInfo): Promise<string | null> {
    // 手动下载不传 cancel token → 不可取消、与弹窗流的取消 token 完全隔离（无跨流污染）。
    try {
      this.logManager.addLog('info', `开始下载更新: ${updateInfo.version}`, 'UpdateService');
      this.updateProgress({ status: 'downloading', percentage: 0, message: '正在下载更新...' });

      const filePath = this.installerPath(updateInfo);

      if (fs.existsSync(filePath)) {
        fs.unlinkSync(filePath);
      }

      await this.downloadFile(updateInfo.downloadUrl, filePath, updateInfo.fileSize);

      const previousReady = this.readyUpdate;
      this.readyUpdate = { info: updateInfo, filePath, attempted: false };
      try {
        this.savePending();
      } catch (error) {
        this.readyUpdate = previousReady;
        throw error;
      }
      this.logManager.addLog('info', `更新下载完成: ${filePath}`, 'UpdateService');
      this.updateProgress({ status: 'downloaded', percentage: 100, message: '下载完成' });

      return filePath;
    } catch (error: any) {
      const errorMessage = error?.message || '下载更新失败';
      this.logManager.addLog('error', `下载更新失败: ${errorMessage}`, 'UpdateService');
      this.updateProgress({
        status: 'error',
        percentage: 0,
        message: '下载失败',
        error: errorMessage,
      });
      return null;
    }
  }

  /** Linux deb 安装态判定（双守卫，与 installUpdate 分派逻辑同源）：非 AppImage 运行 + .deb 资产。 */
  private isDebUpdateForm(installerPath: string): boolean {
    return process.platform === 'linux' && !process.env.APPIMAGE && installerPath.endsWith('.deb');
  }

  /** deb 更新前的一次性授权说明框（后续 pkexec 弹的 polkit 通用框文案改不了，先在 app 内解释缘由）。返回 true=继续更新。 */
  private async confirmDebElevation(): Promise<boolean> {
    const opts = {
      type: 'info' as const,
      title: mt('debUpdateElevationTitle'),
      message: mt('debUpdateElevationMessage'),
      detail: mt('debUpdateElevationDetail'),
      buttons: [mt('debUpdateElevationContinue'), mt('debUpdateElevationCancel')],
      defaultId: 0,
      cancelId: 1,
    };
    const win = this.mainWindow && !this.mainWindow.isDestroyed() ? this.mainWindow : null;
    const { response } = win
      ? await dialog.showMessageBox(win, opts)
      : await dialog.showMessageBox(opts);
    return response === 0;
  }

  installUpdate(installerPath: string): Promise<boolean> {
    if (this.installation) return this.installation;
    this.installation = this.installVerifiedUpdate(installerPath).finally(() => {
      this.installation = null;
    });
    return this.installation;
  }

  private async installVerifiedUpdate(installerPath: string): Promise<boolean> {
    try {
      this.logManager.addLog('info', `准备安装更新: ${installerPath}`, 'UpdateService');

      if (!fs.existsSync(installerPath)) {
        this.logManager.addLog('error', `安装包不存在: ${installerPath}`, 'UpdateService');
        return false;
      }

      const expected = this.verifiedDownloads.get(installerPath);
      if (!expected) throw new Error('安装包未经官方 SHA-256 校验，拒绝安装');
      const hash = createHash('sha256');
      for await (const chunk of fs.createReadStream(installerPath)) hash.update(chunk);
      if (hash.digest('hex') !== expected) throw new Error('安装包已变化，SHA-256 校验失败');

      // Linux deb 安装态：后续 pkexec apt 会弹 polkit 通用授权框（文案不可改）——先在 app 内弹一个说清缘由的确认框。
      // 仅 deb 形态（AppImage/portable/mac/win 全跳过）；取消=不更新。**必须在下方 cleanupCallback 停代理之前** →
      // 取消即真 no-op（代理未停、脚本未写、未 app.exit），不留「代理被停但没更新」的坏态。
      if (this.isDebUpdateForm(installerPath)) {
        const proceed = await this.confirmDebElevation();
        if (!proceed) {
          this.logManager.addLog('info', 'deb 更新被用户取消（授权说明框）', 'UpdateService');
          return false;
        }
      }

      if (!app.isPackaged) throw new Error(mt('updDevelopment'));

      // 渲染端热替换（免整包重启）：候选包 dist/main 与当前运行逐字节一致（preload 未变 ⇒ IPC 面一致）
      // 时只换 dist/renderer + reload 主窗口——主进程/代理全程不动，代理不断流。
      // main-changed / unsupported（Windows 无法离线提取）/ failed → 全部回退下方整包安装路径。
      const hotVersion =
        this.readyUpdate?.filePath === installerPath ? this.readyUpdate.info.version : 'unknown';
      const hotOutcome = await tryRendererHotSwap(installerPath, hotVersion, this.logManager);
      if (hotOutcome === 'applied') {
        // 热替换不退出进程：清 pending 记录（防下次启动重复提示已生效版本）、
        // 删整包（dist/main 无变化的版本无需换包；下个有主进程变化的版本会重新下载）。
        if (this.readyUpdate?.filePath === installerPath) {
          this.readyUpdate = null;
          try {
            fs.rmSync(this.pendingPath(), { force: true });
          } catch {
            /* pending 清理失败无害：effectiveAppVersion 已挡重复提示 */
          }
        }
        try {
          fs.unlinkSync(installerPath);
        } catch {
          /* 安装包删除失败无害（临时目录） */
        }
        this.updateProgress({
          status: 'downloaded',
          percentage: 100,
          message: '界面已热更新，无需重启',
        });
        if (this.mainWindow && !this.mainWindow.isDestroyed()) {
          this.mainWindow.webContents.reload();
        }
        this.logManager.addLog('info', '更新以渲染端热替换方式生效（未重启应用）', 'UpdateService');
        return true;
      }

      if (this.readyUpdate?.filePath === installerPath) {
        this.readyUpdate.attempted = true;
        this.savePending();
      }

      // 更新重启状态恢复（三平台共用）：退出前记录代理运行态，重启后 startup-tasks 据此恢复连接。
      // 必须在 cleanupCallback 停代理之前取态——停完再取永远是 false。
      this.captureUpdateRestartState(
        this.readyUpdate?.filePath === installerPath ? this.readyUpdate.info.version : 'unknown'
      );

      // 在安装更新前，先清理资源（停止代理进程等）
      // 这是关键步骤，否则 Windows 上会因为文件被占用而安装失败
      if (this.cleanupCallback) {
        this.logManager.addLog('info', '正在停止代理进程...', 'UpdateService');
        try {
          await this.cleanupCallback();
          this.logManager.addLog('info', '代理进程已停止', 'UpdateService');
        } catch (error: any) {
          this.logManager.addLog('warn', `停止代理进程时出错: ${error?.message}`, 'UpdateService');
          throw error; // 未停止内核时保留安装包，不冒险退出。
        }
      }

      if (process.platform === 'win32') {
        // Windows: 用 VBScript 隐藏窗口运行。便携态(PORTABLE_EXECUTABLE_FILE)=覆盖回原 exe 原位更新；
        // 否则=跑 NSIS setup（注册表记住目录原位升级）。两者都只动产物、不碰 data。
        const { spawn } = require('child_process');
        const vbsPath = path.join(app.getPath('temp'), 'shadow-vpn-update.vbs');

        const portableTarget = process.env.PORTABLE_EXECUTABLE_FILE || null;
        // 移入新版本名 + 删旧版本名：新版本名文件放回原目录（原目录 + 下载件文件名），保留 GitHub release
        // 带版本号的命名。
        const portableNewPath = portableTarget
          ? path.join(path.dirname(portableTarget), path.basename(installerPath))
          : null;
        this.logManager.addLog(
          'info',
          portableTarget ? '便携版：移入新版本名文件 + 删旧版本名' : 'NSIS：运行安装器原位升级',
          'UpdateService'
        );
        const vbsContent = buildWindowsUpdateVbs({
          installerPath,
          portableTarget,
          portableNewPath,
          fallbackMessage: mt('portableUpdateManualReplace'),
        });

        // .vbs 必须 UTF-16 LE + BOM：wscript 只认它为 Unicode；UTF-8 无 BOM 会按系统 ANSI 代码页解读 →
        // 非 ASCII 用户名/路径（如中文账户的 %TEMP%/便携目录）错乱致文件操作失败、多语 MsgBox 乱码。
        fs.writeFileSync(vbsPath, '\ufeff' + vbsContent, 'utf16le');

        // 使用 wscript 运行 VBS（完全无窗口）
        const vbs = spawn(system32('wscript.exe'), [vbsPath], {
          detached: true,
          stdio: 'ignore',
          shell: false,
        });
        await new Promise<void>((resolve, reject) => {
          vbs.once('spawn', resolve);
          vbs.once('error', reject);
        });
        vbs.unref();

        this.logManager.addLog('info', '更新脚本已启动，正在退出应用...', 'UpdateService');

        // 给一点时间让 VBS 启动，然后退出应用
        setTimeout(() => {
          this.destroyTrayForExit();
          app.exit(0);
        }, 500);
      } else if (process.platform === 'darwin') {
        // macOS: 自动挂载 DMG → 原子替换 .app（定位到则自动；定位不到回退手动 open DMG）。只换 .app、不碰 data。
        const { spawn } = require('child_process');
        const scriptPath = path.join(app.getPath('temp'), 'shadow-vpn-update.sh');

        const appBundlePath = macAppBundleFromExe(app.getPath('exe'));
        this.logManager.addLog(
          'info',
          appBundlePath ? `自动替换 .app: ${appBundlePath}` : '定位 .app 失败，回退手动拖拽',
          'UpdateService'
        );
        const scriptContent = buildMacUpdateScript({
          dmgPath: installerPath,
          appBundlePath,
          processId: process.pid,
          confirmation: this.readyUpdate
            ? {
                token: randomUUID(),
                directory: path.dirname(this.pendingPath()),
                version: this.readyUpdate.info.version,
              }
            : undefined,
        });

        fs.writeFileSync(scriptPath, scriptContent, { mode: 0o755 });

        // 使用 spawn 启动独立进程执行脚本
        const child = spawn('/bin/bash', [scriptPath], {
          detached: true,
          stdio: 'ignore',
        });
        await new Promise<void>((resolve, reject) => {
          child.once('spawn', resolve);
          child.once('error', reject);
        });
        child.unref();

        this.logManager.addLog('info', 'DMG 文件将在应用退出后打开...', 'UpdateService');

        setTimeout(() => {
          this.destroyTrayForExit();
          app.exit(0);
        }, 1000);
      } else {
        // Linux: AppImage(loose, $APPIMAGE) → 覆盖原 AppImage 原位更新 + 重启（只换文件、不碰 ~/.config）；
        // deb(installed) → pkexec apt-get install 原位升级 + 重启（取代旧 shell.openPath(.deb)：Ubuntu 24.04+
        // 默认 .deb 处理器 App Center 对本地 deb 不做版本升级、只显示 Installed，见 buildLinuxDebScript）。
        // 两路统一走 spawn detached bash 脚本（不再依赖系统默认 .deb 关联）。
        const appImageTarget = process.env.APPIMAGE || null;
        const isAppImage = !!appImageTarget && installerPath.endsWith('.AppImage');
        // deb 脚本严格按【运行形态 + 资产形态】双守卫：仅「非 AppImage 运行（=deb 安装态）+ .deb 资产」
        // 才走 root apt 安装。杜绝「AppImage(loose) 用户因 release 只发 deb 被跨形态兜底选中 → 被 system-wide 装 deb」。
        const isDeb = this.isDebUpdateForm(installerPath); // 与顶部确认框谓词同源（双守卫单一真值）
        if (isAppImage || isDeb) {
          const { spawn } = require('child_process');
          const scriptPath = path.join(app.getPath('temp'), 'shadow-vpn-update.sh');
          const scriptContent = isAppImage
            ? buildLinuxAppImageScript({ installerPath, appImageTarget: appImageTarget as string })
            : buildLinuxDebScript({ installerPath, exePath: app.getPath('exe') });
          fs.writeFileSync(scriptPath, scriptContent, { mode: 0o755 });
          const child = spawn('/bin/bash', [scriptPath], { detached: true, stdio: 'ignore' });
          await new Promise<void>((resolve, reject) => {
            child.once('spawn', resolve);
            child.once('error', reject);
          });
          child.unref();
          this.logManager.addLog(
            'info',
            isAppImage
              ? `AppImage 原位更新: ${appImageTarget}`
              : 'deb 原位升级（pkexec apt-get install + 重启）',
            'UpdateService'
          );
        } else {
          // 形态错配（AppImage 运行却拿到 .deb / deb 态拿到 .AppImage 等跨形态兜底）：不强制 root 安装，回退交系统
          // 处理（openPath）让用户手动决定，安全优先。
          await shell.openPath(installerPath);
          this.logManager.addLog(
            'warn',
            `更新包形态与运行形态不匹配，交系统处理: ${installerPath}`,
            'UpdateService'
          );
        }
        setTimeout(() => {
          this.destroyTrayForExit();
          app.exit(0);
        }, 1000);
      }

      return true;
    } catch (error: any) {
      this.logManager.addLog('error', `安装更新失败: ${error?.message}`, 'UpdateService');
      return false;
    }
  }

  /**
   * app.exit() 绕过 before-quit/will-quit 退出管线（含托盘销毁）→ 安装更新前主动销毁托盘，
   * 否则 Windows 上残留幽灵图标（hover 才消失）。延迟 require 避免与 index.ts 顶层循环依赖；best-effort。
   */
  private destroyTrayForExit(): void {
    try {
      const { getTrayManager } = require('../index');
      getTrayManager()?.destroyTray();
    } catch {
      /* 托盘销毁失败不阻断更新退出 */
    }
  }

  // ========== 私有方法 ==========

  private async fetchReleases(): Promise<any[]> {
    const session = await this.updateSession();
    return fetchPublisherReleases('dsanying/VPN', (url, accept, signal) =>
      readPublisherResponse(url, accept, session, signal)
    );
  }

  private findSuitableAsset(assets: any[]): any | null {
    // 纯逻辑在 update-asset，此处仅注入 process 平台/架构 + 运行形态（loose vs installed），
    // 使每平台各取对应包（#72）。loose 检测：win=PORTABLE_EXECUTABLE_DIR / linux=APPIMAGE
    // （均 electron-builder 运行时注入，与 paths/ResourceManager 的便携判定同源）；mac 只有 DMG、不用。
    const looseForm =
      process.platform === 'win32'
        ? !!process.env.PORTABLE_EXECUTABLE_DIR
        : process.platform === 'linux'
          ? !!process.env.APPIMAGE
          : false;
    return findSuitableUpdateAsset(assets, process.platform, process.arch, looseForm);
  }

  private isNewerVersion(latest: string, current: string): boolean {
    // 收口到 shared/version.compareSemver（与 CoreUpdateService 共用单一权威）：原 split('.').map(Number)
    // 遇 prerelease（"1.2.3-beta"）某段算成 NaN → 比较恒 false 误判「非新版本」漏更新；compareSemver 容忍 -/+ 后缀。
    return compareSemver(latest, current) > 0;
  }

  /** App 安装包下载（进度发 mainWindow，EVENT_UPDATE_PROGRESS）。 */
  private async downloadFile(
    url: string,
    destPath: string,
    totalSize: number,
    isRetry = false
  ): Promise<void> {
    return this.downloadWithHardening(url, destPath, totalSize, isRetry, {
      onMirror: () => {
        this.updateProgress({
          status: 'downloading',
          percentage: 0,
          message: '正在尝试通过镜像下载...',
        });
      },
      onProgress: (downloaded, total) => {
        if (total > 0) {
          const percentage = Math.round((downloaded / total) * 100);
          this.updateProgress({
            status: 'downloading',
            percentage,
            message: `正在下载更新... ${percentage}%`,
          });
        }
      },
    });
  }

  /**
   * 对齐 CoreUpdateService.downloadFile 的三项加固：
   *   ① idle/stall 停滞超时——30s 无 data 即 abort，防网络中断/被拦截致永久挂起、更新永不 resolve（转圈不退）。
   *   ② Content-Length 完整性校验——end 时比对实收字节与响应头 totalSize，被截断的下载 reject（github 链接自动换镜像重试）。
   *   ③ 背压——file.write 返回 false（写盘慢于收流）时 response.pause()，drain 后 resume，防大包下内存堆积。
   * mirror 兜底：原 mirror.ghproxy.com 已停服，复用 shared/gh-proxy 内置 preset[0]（末尾带 '/'）。
   */
  private async downloadWithHardening(
    url: string,
    destPath: string,
    totalSize: number,
    isRetry: boolean,
    cb: {
      onMirror: () => void;
      onProgress: (downloadedBytes: number, totalSize: number) => void;
    },
    expectedSha256?: string,
    redirects = 0,
    sources?: string[],
    sourceIndex = 0
  ): Promise<void> {
    const sourceUrl = new URL(url);
    if (
      sourceUrl.protocol !== 'https:' ||
      sourceUrl.username ||
      sourceUrl.password ||
      redirects > 5
    )
      throw new Error('更新下载地址或重定向不安全');
    const digest = expectedSha256 ?? (await this.officialAssetDigest(url));
    if (!/^[a-f0-9]{64}$/.test(digest)) throw new Error('应用安装包缺少有效的官方 SHA-256');
    this.verifiedDownloads.delete(destPath);
    const ghPrefix = await this.resolveGhPrefix();
    const candidates = sources ?? (isRetry ? [url] : githubDownloadCandidates(url, ghPrefix));
    const sess = await this.updateSession();
    return new Promise((resolve, reject) => {
      const file = fs.createWriteStream(destPath);
      const hash = createHash('sha256');
      let downloadedBytes = 0;
      let settled = false;
      // 完整性校验用：优先响应头 content-length，缺失回落调用方传入的 totalSize（GitHub asset size）。
      let expectedBytes = NaN;

      // ① 停滞看门狗：每收到 data / 连接阶段 arm；30s 无进展 → abort + handleError。收口 download-hardening。
      const idle = createIdleTimeout(() => {
        try {
          request.abort();
        } catch {
          /* ignore */
        }
        handleError(new Error('下载停滞超时（30s 无数据，网络中断或被拦截）'));
      }, DOWNLOAD_IDLE_TIMEOUT_MS);

      const handleError = (err: any) => {
        if (settled) return;
        settled = true;
        idle.clear();
        const cleanup = async () => {
          await new Promise<void>((done) => {
            if (file.closed) done();
            else {
              file.once('close', done);
              file.destroy();
            }
          });
          await fs.promises.rm(destPath, { force: true });
        };
        void cleanup()
          .then(() => {
            if (sourceIndex + 1 < candidates.length) {
              this.logManager.addLog(
                'warn',
                `下载出错，尝试使用加速镜像: ${err.message}`,
                'UpdateService'
              );
              cb.onMirror();
              // 各渠道沿用同一官方摘要，关闭并清理旧文件后才开始下一次请求。
              const mirrorUrl = candidates[sourceIndex + 1];
              this.downloadWithHardening(
                mirrorUrl,
                destPath,
                totalSize,
                true,
                cb,
                digest,
                redirects,
                candidates,
                sourceIndex + 1
              )
                .then(resolve)
                .catch(reject);
              return;
            }
            reject(err);
          })
          .catch(reject);
      };

      file.on('error', handleError);
      let request: ReturnType<typeof net.request>;
      try {
        request = net.request({ url, method: 'GET', session: sess });
        request.setHeader('User-Agent', APP_USER_AGENT);
      } catch (error) {
        handleError(error);
        return;
      }
      let followedRedirects = redirects;
      request.on('redirect', (_status, _method, location) => {
        try {
          const next = new URL(location, url);
          if (
            next.protocol !== 'https:' ||
            next.username ||
            next.password ||
            ++followedRedirects > 5
          ) {
            request.abort();
            handleError(new Error('应用下载重定向不安全'));
          }
        } catch {
          request.abort();
          handleError(new Error('应用下载重定向无效'));
        }
      });

      request.on('response', (response) => {
        if (response.statusCode === 302 || response.statusCode === 301) {
          const redirectUrl = response.headers.location;
          if (redirectUrl) {
            if (settled) return;
            settled = true;
            idle.clear();
            const closed = new Promise<void>((done) => {
              if (file.closed) done();
              else {
                file.once('close', done);
                file.destroy();
              }
            });
            void closed
              .then(() => fs.promises.rm(destPath, { force: true }))
              .then(() =>
                this.downloadWithHardening(
                  Array.isArray(redirectUrl) ? redirectUrl[0] : redirectUrl,
                  destPath,
                  totalSize,
                  isRetry,
                  cb,
                  digest,
                  redirects + 1,
                  candidates,
                  sourceIndex
                )
              )
              .then(resolve)
              .catch(reject);
            return;
          }
        }

        if (response.statusCode !== 200) {
          handleError(new Error(`下载失败: HTTP ${response.statusCode}`));
          return;
        }

        // ② 完整性校验基准：响应头 content-length 优先，缺失回落调用方 totalSize。
        expectedBytes = parseExpectedBytes(response.headers['content-length'], totalSize);

        response.on('data', (chunk) => {
          if (settled) return;
          idle.arm(); // 每收到数据重置停滞计时
          downloadedBytes += chunk.length;
          hash.update(chunk);
          cb.onProgress(downloadedBytes, totalSize);
          // ③ 背压：写盘返回 false（缓冲已满）时暂停接收，drain 后恢复，防大文件下内存堆积。
          // Electron 的 IncomingMessage TS 类型未暴露 pause/resume（运行时是可读流，确有这两方法）→ 窄化断言。
          if (!file.write(chunk)) {
            const pausable = response as unknown as {
              pause: () => void;
              resume: () => void;
            };
            pausable.pause();
            file.once('drain', () => pausable.resume());
          }
        });

        response.on('end', () => {
          if (settled) return;
          idle.clear();
          file.end(() => {
            if (settled) return;
            // ② 截断校验：实收字节与期望不符 → reject（github 链接经 handleError 依次尝试候选镜像）。
            if (!isNaN(expectedBytes) && downloadedBytes !== expectedBytes) {
              handleError(
                new Error(
                  `下载不完整：收到 ${downloadedBytes} 字节，期望 ${expectedBytes}（可能被截断）`
                )
              );
              return;
            }
            if (hash.digest('hex') !== digest) {
              handleError(new Error('应用安装包 SHA-256 校验失败，拒绝安装'));
              return;
            }
            this.verifiedDownloads.set(destPath, digest);
            settled = true;
            resolve();
          });
        });

        response.on('error', handleError);
      });

      request.on('error', handleError);

      idle.arm(); // 连接阶段也启动停滞计时（连接挂起 30s 超时）
      request.end();
    });
  }

  private updateProgress(progress: UpdateProgress): void {
    this.downloadProgress = progress;
    if (this.mainWindow && !this.mainWindow.isDestroyed()) {
      this.mainWindow.webContents.send(IPC_CHANNELS.EVENT_UPDATE_PROGRESS, progress);
    }
  }
}
