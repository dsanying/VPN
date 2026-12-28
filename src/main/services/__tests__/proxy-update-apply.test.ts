import { applyProxyUpdates, type ProxyUpdateApplyDeps } from '../proxy-update-apply';

function deps(overrides: Partial<ProxyUpdateApplyDeps> = {}) {
  const calls: string[] = [];
  const value: ProxyUpdateApplyDeps = {
    wasRunning: true,
    stop: jest.fn(async () => {
      calls.push('stop');
    }),
    start: jest.fn(async () => {
      calls.push('start');
    }),
    applyRoutingData: jest.fn(async () => {
      calls.push('data');
    }),
    hasPreparedRoutingData: jest.fn(() => false),
    getCoreStatus: jest.fn(async () => ({ staged: true, stagedError: null })),
    applyStagedCore: jest.fn(async () => {
      calls.push('core');
      return 'applied' as const;
    }),
    ...overrides,
  };
  return { value, calls };
}

it('keeps data applied and records core failure when core staging fails after data applied', async () => {
  const getCoreStatus = jest
    .fn<Promise<{ staged: boolean; stagedError: string | null }>, []>()
    .mockResolvedValueOnce({ staged: true, stagedError: null })
    .mockResolvedValueOnce({ staged: true, stagedError: 'disk full' });
  const { value, calls } = deps({
    getCoreStatus,
    applyStagedCore: jest.fn(async () => 'failed' as const),
  });
  const outcome = await applyProxyUpdates(value);
  expect(outcome.applied).toEqual(['data']);
  expect(outcome.stale).toEqual([]);
  expect(outcome.errors).toEqual({ core: 'disk full' });
  expect(outcome.error).toEqual(new Error('disk full'));
  expect(calls).toEqual(['stop', 'data', 'start']);
});

it('marks discarded core as stale rather than applied', async () => {
  const getCoreStatus = jest
    .fn<Promise<{ staged: boolean; stagedError: string | null }>, []>()
    .mockResolvedValueOnce({ staged: true, stagedError: null })
    .mockResolvedValueOnce({ staged: false, stagedError: null });
  const { value } = deps({
    getCoreStatus,
    applyStagedCore: jest.fn(async () => 'discarded' as const),
  });
  const outcome = await applyProxyUpdates(value);
  expect(outcome.applied).toEqual(['data']);
  expect(outcome.stale).toEqual(['core']);
  expect(outcome.errors).toEqual({});
  expect(outcome.error).toEqual(new Error('Core update: discarded'));
});

it('keeps a deferred core ready while reporting the apply error', async () => {
  const { value } = deps({
    applyStagedCore: jest.fn(async () => 'deferred' as const),
  });
  const outcome = await applyProxyUpdates(value);
  expect(outcome.applied).toEqual(['data']);
  expect(outcome.stale).toEqual([]);
  expect(outcome.errors).toEqual({});
  expect(outcome.error).toEqual(new Error('Core update: deferred'));
});

it('treats stop rejection as apply error but still attempts to restart the proxy', async () => {
  const calls: string[] = [];
  const { value } = deps({
    stop: jest.fn(async () => {
      calls.push('stop');
      throw new Error('stop failed');
    }),
    start: jest.fn(async () => {
      calls.push('start');
    }),
    applyRoutingData: jest.fn(async () => {
      calls.push('data');
    }),
  });
  const outcome = await applyProxyUpdates(value);
  expect(outcome.error).toEqual(new Error('stop failed'));
  expect(outcome.applied).toEqual([]);
  expect(calls).toEqual(['stop', 'start']);
});

it('preserves the original apply error when proxy restart also fails', async () => {
  const { value, calls } = deps({
    applyRoutingData: jest.fn(async () => {
      throw new Error('data write failed');
    }),
    hasPreparedRoutingData: jest.fn(() => true),
    start: jest.fn(async () => {
      calls.push('start');
      throw new Error('restart failed');
    }),
  });
  const outcome = await applyProxyUpdates(value);
  expect(outcome.applied).toEqual([]);
  expect(outcome.stale).toEqual([]);
  expect(outcome.error).toEqual(new Error('data write failed'));
  expect(calls).toEqual(['stop', 'start']);
});

it('reports restart failure as the apply error when all updates applied', async () => {
  const { value } = deps({
    start: jest.fn(async () => {
      throw new Error('restart failed');
    }),
  });
  const outcome = await applyProxyUpdates(value);
  expect(outcome.applied).toEqual(['data', 'core']);
  expect(outcome.error).toEqual(new Error('restart failed'));
});

it('marks data stale when routing apply fails and nothing remains prepared', async () => {
  const { value } = deps({
    applyRoutingData: jest.fn(async () => {
      throw new Error('write failed');
    }),
    hasPreparedRoutingData: jest.fn(() => false),
  });
  const outcome = await applyProxyUpdates(value);
  expect(outcome.stale).toEqual(['data']);
  expect(outcome.error).toEqual(new Error('write failed'));
});

it('does not stop or start the proxy when it was not running', async () => {
  const { value, calls } = deps({ wasRunning: false });
  const outcome = await applyProxyUpdates(value);
  expect(outcome.applied).toEqual(['data', 'core']);
  expect(outcome.error).toBeUndefined();
  expect(calls).toEqual(['data', 'core']);
});
