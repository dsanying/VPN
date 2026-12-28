jest.mock('../services/WarpDeregisterQueue', () => ({
  getWarpDeregisterQueue: jest.fn(() => ({ drainInBackground: jest.fn() })),
}));

import { scheduleStartupTasks } from '../startup-tasks';
import type { ConfigManager } from '../services/ConfigManager';
import type { CoreUpdateService } from '../services/CoreUpdateService';
import type { LogManager } from '../services/LogManager';
import type { ProxyManager } from '../services/ProxyManager';

function makeDeps(
  overrides: {
    getProxyManager?: () => ProxyManager | null;
    consumeUpdateRestart?: () => null;
  } = {}
) {
  const logManager = { addLog: jest.fn() } as unknown as LogManager;
  const updateTrayMenuState = jest.fn();
  return {
    logManager,
    updateTrayMenuState,
    deps: {
      configManager: {
        loadConfig: jest.fn().mockResolvedValue({ autoConnect: true, selectedServerId: 's1' }),
      } as unknown as ConfigManager,
      coreUpdateService: {
        tryApplyStaged: jest.fn().mockResolvedValue('noop'),
        tryElevatedReseedProtectedCoreOnStartup: jest.fn(),
      } as unknown as CoreUpdateService,
      logManager,
      getProxyManager:
        overrides.getProxyManager ??
        (() =>
          ({
            reseedBundledCoreOnStartup: jest.fn().mockResolvedValue(null),
            start: jest.fn().mockResolvedValue(undefined),
          }) as unknown as ProxyManager),
      updateTrayMenuState,
      consumeUpdateRestart: overrides.consumeUpdateRestart,
    },
  };
}

describe('scheduleStartupTasks', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => {
    jest.clearAllTimers();
    jest.useRealTimers();
  });

  it('turns a synchronous proxy getter failure into a logged error instead of an unhandled rejection', async () => {
    const { deps, logManager, updateTrayMenuState } = makeDeps({
      getProxyManager: () => {
        throw new Error('proxy unavailable');
      },
    });
    scheduleStartupTasks(deps);
    await jest.advanceTimersByTimeAsync(2000);
    expect(logManager.addLog).toHaveBeenCalledWith(
      'error',
      expect.stringContaining('proxy unavailable'),
      'Main'
    );
    expect(updateTrayMenuState).toHaveBeenCalledWith(false, true);
  });

  it('continues startup autoConnect when consuming the restart marker throws', async () => {
    const start = jest.fn().mockResolvedValue(undefined);
    const { deps, logManager, updateTrayMenuState } = makeDeps({
      getProxyManager: () =>
        ({
          reseedBundledCoreOnStartup: jest.fn().mockResolvedValue(null),
          start,
        }) as unknown as ProxyManager,
      consumeUpdateRestart: () => {
        throw new Error('marker unreadable');
      },
    });
    scheduleStartupTasks(deps);
    await jest.advanceTimersByTimeAsync(2000);
    expect(logManager.addLog).toHaveBeenCalledWith(
      'warn',
      expect.stringContaining('marker unreadable'),
      'Main'
    );
    expect(start).toHaveBeenCalledTimes(1);
    expect(updateTrayMenuState).toHaveBeenCalledWith(true);
  });
});
