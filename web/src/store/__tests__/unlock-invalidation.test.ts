const mockRemoveCached = jest.fn();
jest.mock('../../ipc', () => ({
  api: {
    config: { get: jest.fn().mockResolvedValue({ servers: [], tunConfig: {}, proxyModeType: 'tun' }) },
    server: { measurements: jest.fn().mockResolvedValue({}) },
  },
}));
jest.mock('../../i18n', () => ({ __esModule: true, default: { t: (key: string) => key } }));
jest.mock('../use-tailscale-login-cache-store', () => ({
  loadTailscaleLoginStatesFromCache: () => ({}),
  useTailscaleLoginCacheStore: {
    getState: () => ({ cache: {}, removeCached: mockRemoveCached, setCached: jest.fn() }),
  },
}));
import { SERVICE_IDS } from '@shared/unlock-detection';
import { useAppStore } from '../app-store';

describe('applyUnlockInvalidated', () => {
  it('only shows checking while the core runs with a usable exit', () => {
    useAppStore.getState().applyUnlockInvalidated({ running: true, exitBlocked: false });
    expect(useAppStore.getState().unlock.running).toBe(true);
    expect(Object.keys(useAppStore.getState().unlock.results)).toEqual([...SERVICE_IDS]);

    useAppStore.getState().applyUnlockInvalidated({ running: false, exitBlocked: false });
    expect(useAppStore.getState().unlock).toMatchObject({ running: false, results: {} });

    useAppStore.getState().beginUnlockCheck();
    useAppStore.getState().applyUnlockInvalidated({ running: true, exitBlocked: true });
    expect(useAppStore.getState().unlock).toMatchObject({ running: false, results: {} });
  });
});
