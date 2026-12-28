/**
 * 停核（含更新/重启 stop 腿）必须先把接管中的系统 DNS 还原：
 * 2026-12-28 真机日志：update:install 停核 3 秒空窗里系统 DNS 仍是 8.8.8.8，omp 重试解析 ai.cuhk.edu.cn
 * 拿到公网边缘 IP 116.31.95.28；恢复后按 IP 直连无法再被 CUHK 域名直连规则纠正，AI API 连续空响应。
 */
const os = require('os');
const path = require('path');
const fsSync = require('fs');

const TMP = fsSync.mkdtempSync(path.join(os.tmpdir(), 'shadowvpn-stop-dns-'));

jest.mock('electron', () => ({
  app: { getPath: () => TMP, getVersion: () => '9.9.9', isPackaged: false, getAppPath: () => TMP },
  BrowserWindow: class {},
  Notification: class {},
  net: {},
  session: {},
}));

jest.mock('child_process', () => ({
  ...jest.requireActual('child_process'),
  execFile: jest.fn(),
  spawn: jest.fn(),
}));

jest.mock('../os-dns-flush', () => ({
  ...jest.requireActual('../os-dns-flush'),
  flushOsDnsCache: jest.fn(async () => ({ ok: true, detail: 'stub' })),
}));

import { ProxyManager } from '../ProxyManager';
import type { ISystemDnsManager } from '../SystemDnsManager';

afterAll(() => {
  try {
    fsSync.rmSync(TMP, { recursive: true, force: true });
  } catch {
    /* ignore */
  }
});

interface ProxyInternals {
  lifecycleGeneration: number;
  singboxPid: number | null;
  singboxProcess: unknown;
  stopSingBoxProcess: () => Promise<void>;
}

function makeSvc(restoreDns: jest.Mock<Promise<void>, []>) {
  const svc = new ProxyManager(
    undefined,
    undefined,
    path.join(TMP, `sb-${Math.random().toString(36).slice(2)}.json`),
    '/fake/sing-box'
  );
  const dns = {
    setDns: jest.fn(async () => {}),
    restoreDns,
    restoreDnsSync: jest.fn(),
    hasMarker: jest.fn(() => true),
    reconcileDns: jest.fn(async () => {}),
    readLanResolversLive: jest.fn(async () => []),
    setLogManager: jest.fn(),
    getLanResolverForDns: jest.fn(async () => null),
    getMarkerPath: jest.fn(() => path.join(TMP, 'marker.json')),
  } satisfies ISystemDnsManager;
  svc.setSystemDnsManager(dns);
  return { svc, internals: svc as unknown as ProxyInternals };
}

describe('ProxyManager stop 还原系统 DNS（防 stop→start 空窗 DNS 泄漏）', () => {
  it('无核早退路径也还原（崩溃/残留 marker 清理）', async () => {
    const restoreDns = jest.fn(async () => {});
    const { svc, internals } = makeSvc(restoreDns);
    internals.singboxPid = null;
    internals.singboxProcess = null;

    await svc.stop();

    expect(restoreDns).toHaveBeenCalledTimes(1);
  });

  it('停核前先还原，再停止 sing-box（更新 apply 的 stop 腿同样覆盖）', async () => {
    const order: string[] = [];
    const restoreDns = jest.fn(async () => {
      order.push('restore-dns');
    });
    const { svc, internals } = makeSvc(restoreDns);
    internals.singboxPid = 1234;
    internals.stopSingBoxProcess = jest.fn(async () => {
      order.push('stop-core');
    });

    await svc.stop();

    expect(order).toEqual(['restore-dns', 'stop-core']);
  });

  it('旧世代还原完成后 marker 仍在时，新世代调用会重新发起还原', async () => {
    const restoreDns = jest.fn(async () => {});
    const { svc, internals } = makeSvc(restoreDns);
    internals.lifecycleGeneration = 1;
    const first = svc.ensureSystemDnsRestored(1);
    internals.lifecycleGeneration = 2;
    const second = svc.ensureSystemDnsRestored(2);
    await Promise.all([first, second]);
    expect(restoreDns).toHaveBeenCalledTimes(2);
  });

  it('并发还原共享同一 promise：等待方都能等到还原完成', async () => {
    let release!: () => void;
    const pending = new Promise<void>((resolve) => {
      release = resolve;
    });
    const restoreDns = jest.fn(() => pending);
    const { svc } = makeSvc(restoreDns);

    const first = svc.ensureSystemDnsRestored();
    const second = svc.ensureSystemDnsRestored();
    release();
    await Promise.all([first, second]);

    expect(restoreDns).toHaveBeenCalledTimes(1);
  });
});
