import { execFile } from 'child_process';
import { MeshExitRouteManager } from '../mesh-exit-route-manager';
import type { UserConfig } from '../../../shared/types';
import { setPlatform, restorePlatform } from './platform-test-utils';

jest.mock('child_process', () => ({ execFile: jest.fn() }));
const mockExecFile = execFile as unknown as jest.Mock;

afterEach(() => {
  restorePlatform();
  jest.clearAllMocks();
});

const tsExitConfig = {
  servers: [
    {
      id: 'ts',
      name: 'TS',
      protocol: 'tailscale',
      tailscaleSettings: { reverseMesh: true, exitNode: '100.1.1.1', allowInternet: true },
    },
  ],
  selectedServerId: 'ts',
} as unknown as UserConfig;

function mockHelper() {
  return {
    routeAdd: jest.fn(),
    routeDel: jest.fn(),
  };
}
function newMgr(helper: ReturnType<typeof mockHelper>) {
  return new MeshExitRouteManager(
    () => helper as never,
    () => {}
  );
}

// Windows 禁 System（mesh 节点强制 gVisor，无 shadowvpn-ts 内核接口）→ 出口路由托管在 win32 一律 no-op：不读接口
// metric、不调 helper、不装/删 OS 路由。（macOS/Linux 的「该不该装/装哪条」决策见 shared mesh-exit-route.test.ts。）
describe('MeshExitRouteManager — Windows 禁 System：本管理器 no-op', () => {
  it('win32 + System TS exit → reconcile no-op（不读 metric、不调 helper、不装路由）', async () => {
    setPlatform('win32');
    const helper = mockHelper();
    const mgr = newMgr(helper);
    await mgr.reconcile(tsExitConfig, false);
    expect(mockExecFile).not.toHaveBeenCalled();
    expect(helper.routeAdd).not.toHaveBeenCalled();
  });

  it('win32 + clear → no-op（无路由可清、不抛、不调 helper）', async () => {
    setPlatform('win32');
    const helper = mockHelper();
    const mgr = newMgr(helper);
    await expect(mgr.clear()).resolves.toBeUndefined();
    expect(helper.routeDel).not.toHaveBeenCalled();
  });

  it('linux：装路由期间 clear() → 补删刚装上的路由，不保留 installed', async () => {
    setPlatform('linux');
    const calls: string[][] = [];
    let releaseRuleAdd!: () => void;
    const ruleAddGate = new Promise<void>((resolve) => {
      releaseRuleAdd = resolve;
    });
    mockExecFile.mockImplementation(
      (
        file: string,
        args: string[],
        cb: (e: Error | null, r?: { stdout: string; stderr: string }) => void
      ) => {
        calls.push([file, ...args]);
        if (args[0] === 'rule' && args[1] === 'add') {
          ruleAddGate.then(() => cb(null, { stdout: '', stderr: '' }));
          return;
        }
        cb(null, { stdout: '', stderr: '' });
      }
    );
    const mgr = newMgr(mockHelper());
    const reconcileP = mgr.reconcile(tsExitConfig, false);
    await new Promise((resolve) => setImmediate(resolve));
    const clearP = mgr.clear();
    releaseRuleAdd();
    await Promise.all([reconcileP, clearP]);

    expect(calls.some((c) => c[0] === 'ip' && c.includes('del') && c.includes('0.0.0.0/0'))).toBe(
      true
    );
  });
});
