import type { UpdateKind } from '../../shared/global-update';

export type CoreStagedApplyOutcome = 'applied' | 'discarded' | 'deferred' | 'failed' | 'noop';

export interface ProxyUpdateApplyDeps {
  wasRunning: boolean;
  stop(): Promise<void>;
  start(): Promise<void>;
  applyRoutingData(): Promise<void>;
  hasPreparedRoutingData(): boolean;
  getCoreStatus(): Promise<{ staged: boolean; stagedError: string | null }>;
  applyStagedCore(): Promise<CoreStagedApplyOutcome>;
}

export interface ProxyUpdateApplyProgress {
  applied: UpdateKind[];
  stale: UpdateKind[];
  errors: Partial<Record<UpdateKind, string>>;
}

export interface ProxyUpdateApplyOutcome extends ProxyUpdateApplyProgress {
  error: unknown;
}

/**
 * Apply prepared proxy-side updates (routing data, then staged core) under one proxy stop/start.
 * Reports exactly which kinds were applied, became stale, or failed so callers can reconcile the
 * global update snapshot before propagating an error. Proxy restart is always attempted when it
 * was running, and restart failures never mask an earlier apply failure.
 */
export async function applyProxyUpdates(
  deps: ProxyUpdateApplyDeps
): Promise<ProxyUpdateApplyOutcome> {
  const applied: UpdateKind[] = [];
  const stale: UpdateKind[] = [];
  const errors: Partial<Record<UpdateKind, string>> = {};
  let applyError: unknown;

  if (deps.wasRunning) {
    try {
      await deps.stop();
    } catch (error) {
      // 停代理失败也保留原始错误，但仍走下方恢复 start 尝试，避免代理停在半停状态无人拉起。
      applyError = error;
    }
  }

  if (!applyError) {
    try {
      await deps.applyRoutingData();
      applied.push('data');
    } catch (error) {
      applyError = error;
      if (!deps.hasPreparedRoutingData()) stale.push('data');
    }
  }

  if (!applyError) {
    try {
      const status = await deps.getCoreStatus();
      if (status.staged) {
        const result = await deps.applyStagedCore();
        if (result === 'applied') {
          applied.push('core');
        } else {
          const after = await deps.getCoreStatus();
          const message = after.stagedError ?? `Core update: ${result}`;
          if (result === 'failed') errors.core = message;
          else if (result === 'discarded' || (result === 'noop' && !after.staged))
            stale.push('core');
          // deferred / noop-with-staged keep the core item ready for a later attempt.
          applyError = new Error(message);
        }
      }
    } catch (error) {
      applyError = error;
    }
  }

  if (deps.wasRunning) {
    try {
      await deps.start();
    } catch (restartError) {
      if (!applyError) applyError = restartError;
    }
  }

  return { applied, stale, errors, error: applyError };
}
