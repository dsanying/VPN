/**
 * 生命周期/清理竞态回归测试：
 * - stop 发生在 start 早期 await 期间 → 该次 start 必须让位，绝不再 spawn。
 * - 终态 cleanup 只清理自己世代的状态：新会话接管后不得清空新 refs / 新系统代理。
 * - 系统代理归属精确 host:port：同机不同端口的用户代理（Clash 等）绝不能被误关。
 */
const os = require('os');
const path = require('path');
const fsSync = require('fs');

const TMP = fsSync.mkdtempSync(path.join(os.tmpdir(), 'shadowvpn-lifecycle-races-'));

jest.mock('electron', () => ({
  app: { getPath: () => TMP, getVersion: () => '9.9.9', isPackaged: false, getAppPath: () => TMP },
  BrowserWindow: class {},
  Notification: class {
    static isSupported() {
      return false;
    }
  },
  shell: { openExternal: jest.fn(() => Promise.resolve()) },
  net: {},
  session: {},
}));

jest.mock('child_process', () => ({
  ...jest.requireActual('child_process'),
  execFile: jest.fn(),
}));

jest.mock('../ResourceManager', () => ({
  resourceManager: {
    ensureWritableCore: jest.fn(async () => '/fake/sing-box'),
    getSingBoxPath: jest.fn(() => '/fake/sing-box'),
  },
}));

import { ProxyManager } from '../ProxyManager';
import { isSystemProxyOwnedByMarker } from '../SystemProxyManager';
import type { UserConfig } from '../../../shared/types';

interface ProxyTestHarness {
  lifecycleGeneration: number;
  lastStartSuperseded: boolean;
  singboxPid: number | null;
  singboxProcess: unknown;
  systemProxyManager: {
    getProxyStatus: jest.Mock;
    disableProxy: jest.Mock;
  } | null;
  logToManager: (...args: unknown[]) => void;
  sendEventToRenderer: (...args: unknown[]) => void;
  cleanup: jest.Mock;
  restoreDefaultRouteIfMissing: () => Promise<void>;
  maybePromptHelperGate: (
    config: UserConfig,
    isTunMode: boolean,
    options: { interactive?: boolean }
  ) => Promise<void>;
  killOrphanedSingBoxProcesses: (isTunMode: boolean) => Promise<void>;
  getCoreVersion: (force: boolean) => Promise<string>;
  reconcileCoreWithBundledBaseline: (options: { emitRendererEvents: boolean }) => Promise<void>;
  resolveTailscaleApiPort: (config: UserConfig) => Promise<number>;
  fixFilePermissions: () => Promise<void>;
  startSingBoxProcess: (startGen: number) => Promise<void>;
  ensureSystemProxyCleared: (expectedGeneration?: number) => Promise<void>;
  stop: () => Promise<void>;
  start: (config: UserConfig) => Promise<void>;
  handleProcessExit: (code: number | null, signal: NodeJS.Signals | null) => void;
  on: (event: string, listener: () => void) => void;
}

afterAll(() => {
  try {
    fsSync.rmSync(TMP, { recursive: true, force: true });
  } catch {
    /* ignore */
  }
});

const MARKER_PATH = path.join(TMP, 'system-proxy.marker.json');

function makeSvc(): ProxyTestHarness {
  const svc = new ProxyManager(
    undefined,
    undefined,
    path.join(TMP, `sb-${Math.random().toString(36).slice(2)}.json`),
    '/fake/sing-box'
  ) as unknown as ProxyTestHarness;
  svc.logToManager = jest.fn();
  svc.sendEventToRenderer = jest.fn();
  svc.cleanup = jest.fn();
  svc.restoreDefaultRouteIfMissing = jest.fn(async () => {});
  return svc;
}

function writeProxyMarker(data: Record<string, unknown>): void {
  fsSync.writeFileSync(MARKER_PATH, JSON.stringify({ at: Date.now(), ...data }));
}

const flush = () => new Promise((resolve) => setImmediate(resolve));

describe('ProxyManager 生命周期竞态', () => {
  beforeEach(() => {
    try {
      fsSync.rmSync(MARKER_PATH, { force: true });
    } catch {
      /* ignore */
    }
  });

  it('start 早期 await 期间 stop → 该次 start 让位且绝不 spawn', async () => {
    const svc = makeSvc();
    let releaseGate!: () => void;
    const gate = new Promise<void>((resolve) => {
      releaseGate = resolve;
    });
    let gateEntered!: () => void;
    const entered = new Promise<void>((resolve) => {
      gateEntered = resolve;
    });
    svc.maybePromptHelperGate = jest.fn(async () => {
      gateEntered();
      await gate;
    });
    svc.killOrphanedSingBoxProcesses = jest.fn(async () => {});
    svc.getCoreVersion = jest.fn(async () => '1.14.0');
    svc.reconcileCoreWithBundledBaseline = jest.fn(async () => {});
    svc.resolveTailscaleApiPort = jest.fn(async () => 9099);
    svc.fixFilePermissions = jest.fn(async () => {});
    svc.startSingBoxProcess = jest.fn(async () => {
      throw new Error('should not spawn after stop');
    });
    svc.cleanup = jest.fn();
    svc.ensureSystemProxyCleared = jest.fn(async () => {});

    const startPromise = svc.start({
      proxyModeType: 'systemProxy',
      proxyMode: 'smart',
      servers: [],
      selectedServerId: '__direct__',
    } as unknown as UserConfig);
    await entered;
    await svc.stop();
    releaseGate();
    await expect(startPromise).resolves.toBeUndefined();

    expect(svc.startSingBoxProcess).not.toHaveBeenCalled();
    expect(svc.lastStartSuperseded).toBe(true);
    expect(svc.cleanup).not.toHaveBeenCalled();
  });

  it('终态 emit 期间新会话接管 → cleanup 不清空新会话 refs', () => {
    const svc = makeSvc();
    svc.singboxPid = 111;
    svc.singboxProcess = { old: true };
    const newProcess = { new: true };
    svc.on('stopped', () => {
      svc.lifecycleGeneration++;
      svc.singboxPid = 222;
      svc.singboxProcess = newProcess;
    });

    svc.handleProcessExit(null, 'SIGTERM');

    expect(svc.singboxPid).toBe(222);
    expect(svc.singboxProcess).toBe(newProcess);
    expect(svc.cleanup).not.toHaveBeenCalled();
  });

  it('ensureSystemProxyCleared：读取状态期间新会话接管 → 不关代理、不清新 marker', async () => {
    writeProxyMarker({ ourHostPort: '127.0.0.1:7890' });
    const svc = makeSvc();
    let resolveStatus!: (s: unknown) => void;
    const statusPromise = new Promise<unknown>((resolve) => {
      resolveStatus = resolve;
    });
    const disableProxy = jest.fn(async () => {});
    const getProxyStatus = jest.fn(() => statusPromise);
    svc.systemProxyManager = { getProxyStatus, disableProxy };

    const gen = svc.lifecycleGeneration;
    const p = svc.ensureSystemProxyCleared(gen);
    for (let i = 0; i < 20; i++) {
      if (getProxyStatus.mock.calls.length > 0) break;
      await flush();
    }
    expect(getProxyStatus).toHaveBeenCalled();

    svc.lifecycleGeneration++; // 模拟新会话开始
    resolveStatus({ enabled: true, httpProxy: '127.0.0.1:7890' });
    await p;

    expect(disableProxy).not.toHaveBeenCalled();
    expect(fsSync.existsSync(MARKER_PATH)).toBe(true);
  });

  it('ensureSystemProxyCleared：读取状态失败 → 不 disable、保留 marker 待重试', async () => {
    writeProxyMarker({ ourHostPort: '127.0.0.1:7890' });
    const svc = makeSvc();
    const disableProxy = jest.fn(async () => {});
    svc.systemProxyManager = {
      getProxyStatus: jest.fn(async () => {
        throw new Error('networksetup boom');
      }),
      disableProxy,
    };

    await svc.ensureSystemProxyCleared();

    expect(disableProxy).not.toHaveBeenCalled();
    expect(fsSync.existsSync(MARKER_PATH)).toBe(true);
  });

  it('ensureSystemProxyCleared：同 host 不同端口的用户代理 → 不 disable，只清失效 marker', async () => {
    writeProxyMarker({ ourHostPort: '127.0.0.1:7890' });
    const svc = makeSvc();
    const disableProxy = jest.fn(async () => {});
    svc.systemProxyManager = {
      getProxyStatus: jest.fn(async () => ({
        enabled: true,
        httpProxy: '127.0.0.1:7891',
        httpsProxy: '127.0.0.1:7891',
        socksProxy: '127.0.0.1:7891',
      })),
      disableProxy,
    };

    await svc.ensureSystemProxyCleared();

    expect(disableProxy).not.toHaveBeenCalled();
    expect(fsSync.existsSync(MARKER_PATH)).toBe(false);
  });
});

describe('isSystemProxyOwnedByMarker 精确 host:port 匹配', () => {
  it('http/https 匹配 ourHostPort，socks 匹配 ourSocksHostPort（旧 marker 回退 ourHostPort）', () => {
    const marker = { ourHostPort: '127.0.0.1:7890', ourSocksHostPort: '127.0.0.1:7891' };
    expect(isSystemProxyOwnedByMarker({ enabled: true, httpProxy: '127.0.0.1:7890' }, marker)).toBe(
      true
    );
    expect(
      isSystemProxyOwnedByMarker({ enabled: true, socksProxy: '127.0.0.1:7891' }, marker)
    ).toBe(true);
    expect(
      isSystemProxyOwnedByMarker({ enabled: true, socksProxy: '127.0.0.1:7890' }, marker)
    ).toBe(false);
    expect(
      isSystemProxyOwnedByMarker(
        { enabled: true, socksProxy: '127.0.0.1:7890' },
        { ourHostPort: '127.0.0.1:7890' }
      )
    ).toBe(true);
  });

  it('同 host 不同端口 / 未启用 → 非本应用', () => {
    const marker = { ourHostPort: '127.0.0.1:7890' };
    expect(
      isSystemProxyOwnedByMarker(
        { enabled: true, httpProxy: '127.0.0.1:7891', socksProxy: '127.0.0.1:1080' },
        marker
      )
    ).toBe(false);
    expect(
      isSystemProxyOwnedByMarker({ enabled: false, httpProxy: '127.0.0.1:7890' }, marker)
    ).toBe(false);
  });
});
