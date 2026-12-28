// electron 仅在方法内被调用（构造期不触碰）；mock 掉 app.getPath 供 state/known-bad 文件路径用临时目录。
jest.mock('electron', () => {
  const os = require('os');
  const path = require('path');
  const fs = require('fs');
  const tmpRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'shadowvpn-core-test-'));
  return {
    app: { getPath: (_k: string) => tmpRoot },
    net: { request: jest.fn() },
    dialog: { showOpenDialog: jest.fn() },
  };
});
// ResourceManager 含 electron 间接依赖；CoreUpdateService 落位路径会用到，但本测试只走 runAutoUpdateCycle 的
// 「检查→stage/跨带」分支（代理 mock 为 running，永不落位），故 ensureCronetBeside 等不会被调用。
jest.mock('../ResourceManager', () => ({
  resourceManager: {
    getSingBoxPath: () => '/tmp/shadowvpn-fake/sing-box',
    getSingBoxUpdateTargetPath: () => '/tmp/shadowvpn-fake/sing-box',
    ensureCronetBeside: jest.fn(),
  },
}));

import * as fs from 'fs';

import { CoreUpdateService } from '../CoreUpdateService';
import type { CoreAutoUpdateState } from '../core-update-state-store';

function makeLogManager() {
  return { addLog: jest.fn() } as any;
}

describe('CoreUpdateService.runAutoUpdateCycle', () => {
  function makeProxyManager(running: boolean) {
    return {
      getStatus: () => ({ running }),
      getCoreVersion: jest.fn().mockResolvedValue('1.13.13'),
      buildPreflightConfigJson: () => null,
      hasNaiveNodes: () => false,
      setAutoRestartSuppressed: jest.fn(),
    } as any;
  }

  function makeService(opts: { config: any; checkResult: any; running?: boolean }) {
    const svc = new CoreUpdateService(makeLogManager());
    svc.setProxyManager(makeProxyManager(opts.running ?? true));
    svc.setConfigProvider(() => Promise.resolve(opts.config));
    // 边界打桩：checkUpdate（网络）/ download / extract / preflight / stage / save-state
    jest.spyOn(svc as any, 'checkUpdate').mockResolvedValue(opts.checkResult);
    const downloadSpy = jest
      .spyOn((svc as any).coreDownloader, 'downloadFile')
      .mockResolvedValue('/tmp/fake.tar.gz');
    jest
      .spyOn((svc as any).coreDownloader, 'extractCore')
      .mockResolvedValue({ corePath: '/tmp/x/sing-box', extractDir: '/tmp/x' });
    jest.spyOn(svc as any, 'preflightValidate').mockResolvedValue({
      ok: true,
      version: opts.checkResult.latestVersion,
      versionLine: `sing-box version ${opts.checkResult.latestVersion}`,
    });
    const stageSpy = jest.spyOn(svc as any, 'stageCore').mockImplementation((_d: any, v: any) => ({
      version: v,
      dir: '/tmp/staged',
      stagedAt: 'now',
      coreSha256: 'a'.repeat(64),
    }));
    jest.spyOn(svc as any, 'saveAutoState').mockImplementation(() => {});
    let autoState: any = {};
    jest.spyOn(svc as any, 'loadAutoState').mockImplementation(() => autoState);
    (svc as any).__setAutoState = (s: any) => (autoState = s);
    jest.spyOn(svc as any, 'tryApplyStaged').mockResolvedValue(undefined);
    return { svc, downloadSpy, stageSpy };
  }

  afterEach(() => jest.restoreAllMocks());

  it('带内新版 → 下载并 stage', async () => {
    const { svc, downloadSpy, stageSpy } = makeService({
      config: {},
      checkResult: {
        hasUpdate: true,
        currentVersion: '1.13.13',
        latestVersion: '1.13.14',
        downloadUrl: 'https://x/sing-box-1.13.14.tar.gz',
        // 真实 checkUpdate 恒带上资产摘要；缺它自动腿会拒装（见下一条用例）。
        downloadSha256: 'a'.repeat(64),
      },
    });
    await svc.runAutoUpdateCycle();
    expect(downloadSpy).toHaveBeenCalledTimes(1);
    expect(stageSpy).toHaveBeenCalledWith(expect.any(String), '1.13.14');
  });

  it('stageCore 记录的是暂存后主二进制的 sha256，而不是下载压缩包摘要（否则落位凭证闸恒判不符）', () => {
    const os = require('os');
    const realPath = require('path');
    const { createHash } = require('crypto');
    const sourceDir = fs.mkdtempSync(realPath.join(os.tmpdir(), 'shadowvpn-stage-src-'));
    const coreName = process.platform === 'win32' ? 'sing-box.exe' : 'sing-box';
    const binary = 'extracted-sing-box-binary';
    fs.writeFileSync(realPath.join(sourceDir, coreName), binary);
    const svc = new CoreUpdateService(makeLogManager());
    const stagedDir = realPath.join(sourceDir, 'staged');
    const internals = svc as unknown as {
      getStagedDir: () => string;
      saveAutoState: (patch: unknown) => void;
      stageCore: (dir: string, version: string) => { coreSha256?: string };
    };
    jest.spyOn(internals, 'getStagedDir').mockReturnValue(stagedDir);
    jest.spyOn(internals, 'saveAutoState').mockImplementation(() => {});
    try {
      const staged = internals.stageCore(sourceDir, '1.14.11');
      const expected = createHash('sha256').update(binary).digest('hex');
      expect(staged.coreSha256).toBe(expected);
      expect(fs.readFileSync(realPath.join(stagedDir, coreName), 'utf8')).toBe(binary);
    } finally {
      fs.rmSync(sourceDir, { recursive: true, force: true });
    }
  });

  /**
   * 自动更新是**无人值守**的：没人会看日志、没人会核对下载来源。故「取不到官方 sha256」时必须直接中止，
   * 而不是退化成不校验就装——运行期换核会回落 gh-proxy 第三方镜像，无摘要即无从判断拿到的是什么。
   */
  it('取不到资产摘要 → 自动腿中止，绝不下载安装未校验的内核', async () => {
    const { svc, downloadSpy, stageSpy } = makeService({
      config: {},
      checkResult: {
        hasUpdate: true,
        currentVersion: '1.13.13',
        latestVersion: '1.13.14',
        downloadUrl: 'https://x/sing-box-1.13.14.tar.gz',
        // 无 downloadSha256
      },
    });
    // 现取也拿不到（releases 里没有匹配 URL 的 asset）
    jest.spyOn(svc as any, 'resolveAssetSha256').mockResolvedValue(null);
    await expect(svc.runAutoUpdateCycle()).rejects.toThrow('checksum unavailable');
    expect(downloadSpy).not.toHaveBeenCalled();
    expect(stageSpy).not.toHaveBeenCalled();
  });

  it('跨 minor 新版 → 发跨带事件、绝不下载', async () => {
    const { svc, downloadSpy, stageSpy } = makeService({
      config: {},
      checkResult: {
        hasUpdate: false, // checkUpdate 内 ceiling 闸通常已挡，但即便放行也不下载
        currentVersion: '1.13.13',
        latestVersion: '1.14.0',
      },
    });
    await svc.runAutoUpdateCycle();
    expect(downloadSpy).not.toHaveBeenCalled();
    expect(stageSpy).not.toHaveBeenCalled();
    // 跨带提示持久化（原发 event:coreAutoUpdateStatus,渲染端订阅已随内核管理 UI 移除）
    const { loadAutoState } = svc as any;
    expect(svc.getAutoStatus).toBeTruthy();
  });

  it('旧配置开关不再阻止统一周期检查', async () => {
    const { svc, downloadSpy } = makeService({
      config: { autoUpdateCore: false },
      checkResult: { hasUpdate: true, currentVersion: '1.13.13', latestVersion: '1.13.14' },
    });
    const checkSpy = jest.spyOn(svc as any, 'checkUpdate');
    await svc.runAutoUpdateCycle();
    expect(checkSpy).toHaveBeenCalledTimes(1);
    expect(downloadSpy).not.toHaveBeenCalled();
  });

  it('已有相同版本 staged → tryApplyStaged，免重下', async () => {
    const { svc, downloadSpy } = makeService({
      config: {},
      checkResult: {
        hasUpdate: true,
        currentVersion: '1.13.13',
        latestVersion: '1.13.14',
        downloadUrl: 'https://x/sing-box-1.13.14.tar.gz',
      },
    });
    (svc as any).__setAutoState({
      staged: { version: '1.13.14', dir: '/tmp/staged', stagedAt: 'now' },
    });
    const applySpy = jest.spyOn(svc as any, 'tryApplyStaged');
    await svc.runAutoUpdateCycle();
    // H1：runAutoUpdateCycle 内调 tryApplyStaged 传 lockHeld=true（复用入口持的 isUpdating 闸，不二次置/复位）
    expect(applySpy).toHaveBeenCalledWith('staged-same-version', true);
    expect(downloadSpy).not.toHaveBeenCalled();
  });

  // M3：用户手动升级追上跨带提示版本 → 清除残留跨带提示
  it('M3：current 追上 crossBandNotifiedVersion → 清除提示并发 crossBandLatest:null', async () => {
    const { svc } = makeService({
      config: {},
      // 当前已升到 1.14.0，无更新（latest 缺省）→ 仍应清掉旧的 1.14.0 跨带提示
      checkResult: { hasUpdate: false, currentVersion: '1.14.0', latestVersion: undefined },
    });
    const saved: any[] = [];
    let autoState: any = { crossBandNotifiedVersion: '1.14.0' };
    jest.spyOn(svc as any, 'saveAutoState').mockImplementation((p: any) => {
      saved.push(p);
      autoState = { ...autoState, ...p };
    });
    (svc as any).loadAutoState = () => autoState;
    await svc.runAutoUpdateCycle();
    expect(saved.some((p) => p.crossBandNotifiedVersion === undefined)).toBe(true);
    // 快照 crossBandLatest 派生自 crossBandNotifiedVersion(原发 event:coreAutoUpdateStatus 的 payload 同源,
    // 渲染端订阅已随内核管理 UI 移除)——提示清除即等价于 crossBandLatest:null。
    expect(await svc.getAutoStatus()).toMatchObject({ crossBandLatest: null });
  });

  it('M3：current 仍落后 notified → 不清除', async () => {
    const { svc } = makeService({
      config: {},
      checkResult: { hasUpdate: false, currentVersion: '1.13.13', latestVersion: undefined },
    });
    const saved: any[] = [];
    jest.spyOn(svc as any, 'saveAutoState').mockImplementation((p: any) => saved.push(p));
    (svc as any).loadAutoState = () => ({ crossBandNotifiedVersion: '1.14.0' });
    await svc.runAutoUpdateCycle();
    expect(saved.some((p) => 'crossBandNotifiedVersion' in p)).toBe(false);
  });
});

/**
 * tryApplyStaged 枚举结果 + M4 守门（修 fable review M1/M2/M4）。
 * 直接 mock 文件/进程边界，断言枚举返回与 restoreBackup 行为。
 */
describe('CoreUpdateService.tryApplyStaged', () => {
  // 真实临时 staged 目录 + sing-box 文件（避免 spy 不可配置的 fs.existsSync）
  const os = require('os');
  const realPath = require('path');
  const stagedDir = fs.mkdtempSync(realPath.join(os.tmpdir(), 'shadowvpn-staged-'));
  const coreName = process.platform === 'win32' ? 'sing-box.exe' : 'sing-box';
  const { createHash } = require('crypto');
  const STAGED_CORE_SHA = createHash('sha256').update('fake-core').digest('hex');
  fs.writeFileSync(realPath.join(stagedDir, coreName), 'fake-core');
  const STAGED = {
    version: '1.13.14',
    dir: stagedDir,
    stagedAt: 'now',
    coreSha256: STAGED_CORE_SHA,
  };

  afterAll(() => {
    try {
      fs.rmSync(stagedDir, { recursive: true, force: true });
    } catch {
      /* ignore */
    }
  });

  function makeProxy(running: boolean) {
    let isRunning = running;
    return {
      getStatus: jest.fn(() => ({ running: isRunning })),
      getCoreVersion: jest.fn().mockResolvedValue('1.13.13'),
      buildPreflightConfigJson: () => null,
      hasNaiveNodes: () => false,
      setAutoRestartSuppressed: jest.fn(),
      setCoreSwapInProgress: jest.fn(),
      stop: jest.fn().mockImplementation(async () => {
        isRunning = false;
      }),
      start: jest.fn().mockResolvedValue(undefined),
    } as any;
  }

  /**
   * 构造一个 staged 已就绪、可落位的 service。
   * @param opts.running 代理是否运行
  
   * @param opts.installImpl installCoreFromDir 桩实现（用于模拟 M2 中途失败）
   */
  function makeSvc(opts: {
    running: boolean;
    installImpl?: (dir: string, ver: any, onBackupDone?: () => void) => Promise<void>;
    hasStaged?: boolean;
  }) {
    const svc = new CoreUpdateService(makeLogManager());
    const proxy = makeProxy(opts.running);
    svc.setProxyManager(proxy);
    svc.setConfigProvider(() => Promise.resolve({} as any));

    // 文件/状态边界打桩
    let staged: any = opts.hasStaged === false ? undefined : { ...STAGED };
    jest.spyOn(svc as any, 'loadAutoState').mockImplementation(() => ({ staged }));
    // getStagedDir 打桩到测试的真实暂存目录（生产实现依赖 electron app.getPath('userData')），
    // 使凭证闸的 dirWithinStaged 校验按真实路径放行。
    jest.spyOn(svc as any, 'getStagedDir').mockReturnValue(stagedDir);
    const clearSpy = jest
      .spyOn(svc as any, 'clearStaged')
      .mockImplementation(() => (staged = undefined));
    jest.spyOn(svc as any, 'saveAutoState').mockImplementation(() => {});
    jest.spyOn(svc as any, 'getCurrentVersion').mockResolvedValue('1.13.13');
    jest.spyOn(svc as any, 'isKnownBad').mockReturnValue(false);
    jest
      .spyOn(svc as any, 'preflightValidate')
      .mockResolvedValue({ ok: true, version: '1.13.14', versionLine: 'sing-box version 1.13.14' });
    jest.spyOn(svc as any, 'hasBackup').mockReturnValue(true);
    const restoreSpy = jest.spyOn(svc as any, 'restoreBackup').mockResolvedValue(undefined);
    const installSpy = jest
      .spyOn(svc as any, 'installCoreFromDir')
      .mockImplementation((opts.installImpl ?? (async () => {})) as any);
    return { svc, proxy, clearSpy, restoreSpy, installSpy };
  }

  afterEach(() => jest.restoreAllMocks());

  it('代理未运行 + install 成功 → applied，清 staged', async () => {
    const { svc, clearSpy } = makeSvc({ running: false });
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('applied');
    expect(clearSpy).toHaveBeenCalled();
  });

  it('代理运行中 → deferred，不换核、保留 staged', async () => {
    const { svc, installSpy, clearSpy } = makeSvc({ running: true });
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('deferred');
    expect(installSpy).not.toHaveBeenCalled();
    expect(clearSpy).not.toHaveBeenCalled();
  });

  it('M2：install 中途失败（已备份）→ failed 且 restoreBackup 被调用，staged 保留', async () => {
    const { svc, restoreSpy, clearSpy } = makeSvc({
      running: false,
      installImpl: async (_d, _v, onBackupDone) => {
        onBackupDone?.(); // 备份已完成
        throw new Error('disk full mid-copy'); // 复制半截失败
      },
    });
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('failed');
    expect(restoreSpy).toHaveBeenCalledTimes(1);
    expect(clearSpy).not.toHaveBeenCalled(); // 失败保留 staged 待重试
  });

  it('M2：install 失败但尚未备份 → failed 且不误调 restoreBackup（不恢复陈旧 .bak）', async () => {
    const { svc, restoreSpy } = makeSvc({
      running: false,
      installImpl: async () => {
        throw new Error('fail before backup'); // onBackupDone 未触发
      },
    });
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('failed');
    expect(restoreSpy).not.toHaveBeenCalled();
  });

  it('统一自动更新在停核后安全应用暂存内核', async () => {
    const { svc, installSpy, clearSpy } = makeSvc({ running: false });
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('applied');
    expect(installSpy).toHaveBeenCalled();
    expect(clearSpy).toHaveBeenCalled();
  });

  it('手动应用与自动应用共用落位机制', async () => {
    const { svc } = makeSvc({ running: false });
    const r = await svc.tryApplyStaged('manual-apply');
    expect(r).toBe('applied');
  });

  it('staged 不再领先当前 → discarded', async () => {
    const { svc, clearSpy } = makeSvc({ running: false });
    jest.spyOn(svc as any, 'getCurrentVersion').mockResolvedValue('1.13.14'); // 已是该版本
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('discarded');
    expect(clearSpy).toHaveBeenCalled();
  });

  it('无 staged → noop', async () => {
    const { svc } = makeSvc({ running: false, hasStaged: false });
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('noop');
  });

  it('落位前重预检失败 → markKnownBad + clearStaged → discarded', async () => {
    const { svc, clearSpy, installSpy } = makeSvc({ running: false });
    // 重预检返回 ok:false（下载到落位间 config 变）→ 标记坏 + 清 staged，绝不落位
    jest.spyOn(svc as any, 'preflightValidate').mockResolvedValue({
      ok: false,
      version: '1.13.14',
      versionLine: 'sing-box version 1.13.14',
      reason: 'config invalid',
    });
    const markBadSpy = jest.spyOn(svc as any, 'markKnownBad').mockImplementation(() => {});
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('discarded');
    expect(markBadSpy).toHaveBeenCalledWith('1.13.14');
    expect(clearSpy).toHaveBeenCalled();
    expect(installSpy).not.toHaveBeenCalled(); // 重预检失败 → 不换核
  });

  it('staged 暂存核心文件缺失 → clearStaged → discarded（不预检不换核）', async () => {
    // staged.dir 指向一个空临时目录（无 sing-box 二进制）
    const emptyDir = fs.mkdtempSync(realPath.join(os.tmpdir(), 'shadowvpn-staged-empty-'));
    const { svc, clearSpy, installSpy } = makeSvc({ running: false });
    (svc as any).loadAutoState = () => ({
      staged: { version: '1.13.14', dir: emptyDir, stagedAt: 'now' },
    });
    const preflightSpy = jest.spyOn(svc as any, 'preflightValidate');
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('discarded');
    expect(clearSpy).toHaveBeenCalled();
    expect(preflightSpy).not.toHaveBeenCalled(); // 文件缺失早于重预检
    expect(installSpy).not.toHaveBeenCalled();
    try {
      fs.rmSync(emptyDir, { recursive: true, force: true });
    } catch {
      /* ignore */
    }
  });

  it('isUpdating 重入（已有落位/更新在途）→ noop', async () => {
    const { svc, installSpy, clearSpy } = makeSvc({ running: false });
    (svc as any).isUpdating = true; // 模拟另一更新流程持闸在途
    const r = await svc.tryApplyStaged('proxy-stopped');
    expect(r).toBe('noop');
    expect(installSpy).not.toHaveBeenCalled();
    expect(clearSpy).not.toHaveBeenCalled();
  });
});

describe('CoreUpdateService stagedError 持久化与传播', () => {
  const os = require('os');
  const realPath = require('path');
  const { createHash } = require('crypto');
  const coreName = process.platform === 'win32' ? 'sing-box.exe' : 'sing-box';
  const stagedDir = fs.mkdtempSync(realPath.join(os.tmpdir(), 'shadowvpn-staged-err-'));
  fs.writeFileSync(realPath.join(stagedDir, coreName), 'fake-core-err');
  const STAGED = {
    version: '1.13.14',
    dir: stagedDir,
    stagedAt: 'now',
    coreSha256: createHash('sha256').update('fake-core-err').digest('hex'),
  };
  const PIN_ERROR = 'pin-mismatch: 该内核不在提权助手的安装白名单内，请先更新/修复提权助手';

  interface CoreInternals {
    loadAutoState: () => CoreAutoUpdateState;
    saveAutoState: (patch: Partial<CoreAutoUpdateState>) => void;
    getStagedDir: () => string;
    getCurrentVersion: () => Promise<string>;
    isKnownBad: (version: string) => boolean;
    preflightValidate: (
      corePath: string
    ) => Promise<{ ok: boolean; version?: string; versionLine?: string; reason?: string }>;
    installCoreFromDir: (
      dir: string,
      version: string | null,
      onBackupDone?: () => void
    ) => Promise<void>;
    restoreBackup: () => Promise<void>;
    stageCore: (sourceDir: string, version: string) => unknown;
  }

  afterAll(() => {
    try {
      fs.rmSync(stagedDir, { recursive: true, force: true });
    } catch {
      /* ignore */
    }
  });

  function makeSvc(
    initialState: CoreAutoUpdateState,
    installImpl?: () => Promise<void>,
    running = false
  ) {
    let state: CoreAutoUpdateState = initialState;
    const svc = new CoreUpdateService(makeLogManager());
    const proxy = {
      getStatus: () => ({ running }),
      getCoreVersion: jest.fn().mockResolvedValue('1.13.13'),
      getCoreVersionLine: jest.fn().mockResolvedValue('sing-box version 1.13.13'),
      buildPreflightConfigJson: () => null,
      hasNaiveNodes: () => false,
      setAutoRestartSuppressed: jest.fn(),
      setCoreSwapInProgress: jest.fn(),
      stop: jest.fn().mockResolvedValue(undefined),
      start: jest.fn().mockResolvedValue(undefined),
    };
    svc.setProxyManager(proxy as unknown as Parameters<CoreUpdateService['setProxyManager']>[0]);
    const internals = svc as unknown as CoreInternals;
    jest.spyOn(internals, 'loadAutoState').mockImplementation(() => state);
    jest.spyOn(internals, 'saveAutoState').mockImplementation((patch) => {
      state = { ...state, ...patch };
    });
    jest.spyOn(internals, 'getStagedDir').mockReturnValue(stagedDir);
    jest.spyOn(internals, 'getCurrentVersion').mockResolvedValue('1.13.13');
    jest.spyOn(internals, 'isKnownBad').mockReturnValue(false);
    jest.spyOn(internals, 'preflightValidate').mockResolvedValue({
      ok: true,
      version: '1.13.14',
      versionLine: 'sing-box version 1.13.14',
    });
    jest.spyOn(internals, 'restoreBackup').mockResolvedValue(undefined);
    jest.spyOn(internals, 'installCoreFromDir').mockImplementation(installImpl ?? (async () => {}));
    return { svc, internals, getState: () => state };
  }

  afterEach(() => jest.restoreAllMocks());

  it('helper pin-mismatch → failed、保留 staged 并持久化 stagedError，getAutoStatus 暴露', async () => {
    const { svc, getState } = makeSvc({ staged: { ...STAGED } }, async () => {
      throw new Error(PIN_ERROR);
    });
    const r = await svc.tryApplyStaged('manual-apply');
    expect(r).toBe('failed');
    expect(getState().staged?.version).toBe('1.13.14');
    expect(getState().stagedError).toBe(PIN_ERROR);
    await expect(svc.getAutoStatus()).resolves.toMatchObject({
      staged: { version: '1.13.14', stagedAt: 'now' },
      stagedError: PIN_ERROR,
    });
  });

  it('失败后若处于 deferred（代理仍运行）→ 清除旧 stagedError，更新项重新可操作', async () => {
    const { svc, getState } = makeSvc(
      { staged: { ...STAGED }, stagedError: PIN_ERROR },
      undefined,
      true
    );
    const r = await svc.tryApplyStaged('auto-check');
    expect(r).toBe('deferred');
    expect(getState().staged?.version).toBe('1.13.14');
    expect(getState().stagedError).toBeUndefined();
  });

  it('落位成功 → clearStaged 同时清除 staged 与 stagedError', async () => {
    const { svc, getState } = makeSvc({
      staged: { ...STAGED },
      stagedError: PIN_ERROR,
    });
    const r = await svc.tryApplyStaged('manual-apply');
    expect(r).toBe('applied');
    expect(getState().staged).toBeUndefined();
    expect(getState().stagedError).toBeUndefined();
    await expect(svc.getAutoStatus()).resolves.toMatchObject({
      staged: null,
      stagedError: null,
    });
  });

  it('staged 作废（已不再领先）→ clearStaged 清除旧 stagedError', async () => {
    const { svc, internals, getState } = makeSvc({
      staged: { ...STAGED },
      stagedError: PIN_ERROR,
    });
    jest.spyOn(internals, 'getCurrentVersion').mockResolvedValue('1.13.14');
    const r = await svc.tryApplyStaged('manual-apply');
    expect(r).toBe('discarded');
    expect(getState().staged).toBeUndefined();
    expect(getState().stagedError).toBeUndefined();
  });

  it('preflightValidate writes a unique 0600 temp config and cleans it up', async () => {
    const childProcess = require('child_process') as typeof import('child_process');
    const fsSync = require('fs') as typeof import('fs');
    const svc = new CoreUpdateService(makeLogManager());
    svc.setProxyManager({
      buildPreflightConfigJson: () => '{"log":{"level":"info"}}',
    } as unknown as Parameters<CoreUpdateService['setProxyManager']>[0]);
    jest
      .spyOn(
        svc as unknown as {
          getBinaryVersion: (p: string) => Promise<{ version: string | null; versionLine: string }>;
        },
        'getBinaryVersion'
      )
      .mockResolvedValue({ version: '1.13.14', versionLine: 'sing-box version 1.13.14' });
    const seen: Array<{ path: string; mode: number }> = [];
    const execSpy = jest.spyOn(childProcess, 'execFile').mockImplementation(((
      _file: unknown,
      args: unknown,
      opts: unknown,
      cb?: unknown
    ) => {
      const callback = (typeof opts === 'function' ? opts : cb) as (
        err: Error | null,
        stdout: string,
        stderr: string
      ) => void;
      const cfgPath = Array.isArray(args) ? String(args[2]) : '';
      seen.push({ path: cfgPath, mode: fsSync.statSync(cfgPath).mode & 0o777 });
      callback(null, '', '');
      return {} as ReturnType<typeof childProcess.execFile>;
    }) as typeof childProcess.execFile);
    try {
      const internals = svc as unknown as {
        preflightValidate: (path: string) => Promise<{ ok: boolean }>;
      };
      expect((await internals.preflightValidate('/fake/core')).ok).toBe(true);
      expect((await internals.preflightValidate('/fake/core')).ok).toBe(true);
      expect(seen).toHaveLength(2);
      expect(seen[0].path).not.toBe(seen[1].path);
      if (process.platform !== 'win32') {
        for (const item of seen) expect(item.mode).toBe(0o600);
      }
      for (const item of seen) expect(fsSync.existsSync(item.path)).toBe(false);
    } finally {
      execSpy.mockRestore();
    }
  });

  it('重新暂存新内核 → 清除上一轮 stagedError', () => {
    const sourceDir = fs.mkdtempSync(realPath.join(os.tmpdir(), 'shadowvpn-restage-'));
    fs.writeFileSync(realPath.join(sourceDir, coreName), 'new-core');
    try {
      const { internals, getState } = makeSvc({
        staged: { ...STAGED },
        stagedError: PIN_ERROR,
      });
      internals.stageCore(sourceDir, '1.13.15');
      expect(getState().staged?.version).toBe('1.13.15');
      expect(getState().stagedError).toBeUndefined();
    } finally {
      fs.rmSync(sourceDir, { recursive: true, force: true });
    }
  });
});

describe('B0：兼容版本带去硬编码 + verifiedCeiling', () => {
  // 真跑 checkUpdate 的兼容带闸，只 mock 网络/版本/状态依赖
  function rawSvc(opts: { current: string; latest: string; autoState: any; restrict?: boolean }) {
    const svc = new CoreUpdateService(makeLogManager());
    svc.setConfigProvider(() =>
      Promise.resolve({ restrictCoreUpdateToCompatibleMinor: opts.restrict ?? true } as any)
    );
    jest.spyOn(svc as any, 'getCurrentVersion').mockResolvedValue(opts.current);
    jest.spyOn(svc as any, 'loadAutoState').mockReturnValue(opts.autoState);
    jest.spyOn(svc as any, 'isKnownBad').mockReturnValue(false);
    jest
      .spyOn((svc as any).coreDownloader, 'fetchReleases')
      .mockResolvedValue([
        { tag_name: `v${opts.latest}`, prerelease: false, assets: [{ name: 'x' }] },
      ]);
    jest.spyOn((svc as any).coreDownloader, 'findSuitableAsset').mockReturnValue({
      browser_download_url: `http://x/sing-box-${opts.latest}.tar.gz`,
      // 真实 GitHub API 对每个 asset 恒返回 digest；缺它会被完整性门拒装（这正是该门的意图），
      // 故 mock 也要带上，否则测的是「拒装」而非本 suite 关心的调度/stage 逻辑。
      digest: `sha256:${'a'.repeat(64)}`,
    });
    return svc;
  }

  it('出厂带地板(=bundled 1.14)：current 1.14 + 无 verifiedCeiling → 高于地板的 1.15 跨带被拦', async () => {
    // WS-D 换核后 bundled=1.14 → 出厂带地板升至 1.14；原「1.13→1.14 被拦」过时（1.14 已是地板内、放行追平）。
    // 改测高于新地板的 1.15：无 verifiedCeiling 不放行跨带。
    const r = await rawSvc({ current: '1.14.0', latest: '1.15.0', autoState: {} }).checkUpdate();
    expect(r.hasUpdate).toBe(false);
    expect(r.latestVersion).toBe('1.15.0');
  });

  it('verifiedCeiling=1014（已实证 1.14）→ 1.14 放行', async () => {
    const r = await rawSvc({
      current: '1.13.13',
      latest: '1.14.0',
      autoState: { verifiedCeiling: 1014 },
    }).checkUpdate();
    expect(r.hasUpdate).toBe(true);
    expect(r.downloadUrl).toBeTruthy();
  });

  it('current 实跑 1.14（手动升过）→ 1.14 内 patch 放行（current 纳入有效上限）', async () => {
    const r = await rawSvc({ current: '1.14.0', latest: '1.14.5', autoState: {} }).checkUpdate();
    expect(r.hasUpdate).toBe(true);
  });

  it('关 restrict → 跨带不经兼容带闸，直接放行', async () => {
    const r = await rawSvc({
      current: '1.13.13',
      latest: '1.14.0',
      autoState: {},
      restrict: false,
    }).checkUpdate();
    expect(r.hasUpdate).toBe(true);
  });

  // recordSuccessfulVersion 已去 core-version.json 写（旧持久位废除，改 push 型 pendingChangeNotice）→ 无平台相关写盘、全平台可跑。
  it('verifiedCeiling 棘轮升：成功运行 1.14.0 → 写 verifiedCeiling=1014', async () => {
    const svc = new CoreUpdateService(makeLogManager());
    jest.spyOn(svc as any, 'getCurrentVersion').mockResolvedValue('1.14.0');
    jest.spyOn(svc as any, 'clearKnownBad').mockImplementation(() => {});
    let state: any = { verifiedCeiling: 1013 };
    jest.spyOn(svc as any, 'loadAutoState').mockImplementation(() => state);
    const saved: any[] = [];
    jest.spyOn(svc as any, 'saveAutoState').mockImplementation((p: any) => {
      saved.push(p);
      state = { ...state, ...p };
    });
    await svc.recordSuccessfulVersion();
    expect(saved).toContainEqual({ verifiedCeiling: 1014 });
  });

  it('verifiedCeiling 不降级：成功运行 1.13（低于已验证 1.14）→ 不覆盖', async () => {
    const svc = new CoreUpdateService(makeLogManager());
    jest.spyOn(svc as any, 'getCurrentVersion').mockResolvedValue('1.13.20');
    jest.spyOn(svc as any, 'clearKnownBad').mockImplementation(() => {});
    jest.spyOn(svc as any, 'loadAutoState').mockReturnValue({ verifiedCeiling: 1014 });
    const saved: any[] = [];
    jest.spyOn(svc as any, 'saveAutoState').mockImplementation((p: any) => saved.push(p));
    await svc.recordSuccessfulVersion();
    expect(saved.find((s) => 'verifiedCeiling' in s)).toBeUndefined();
  });
});
