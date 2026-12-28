import { BACKGROUND_REFRESH_MS } from '../../shared/background-refresh';
import { MaintenanceCycle } from '../../shared/maintenance-cycle';
import type { ConfigDocumentStore } from '../../shared/config-repository';
import type {
  GlobalUpdateItem,
  GlobalUpdateSnapshot,
  UpdateKind,
} from '../../shared/global-update';

/** One maintenance clock with explicit version and maintenance scopes. Never restarts an active proxy. */
export class GlobalUpdateService {
  private snapshot: GlobalUpdateSnapshot = { checking: false, lastCheckedAt: null, items: [] };
  private flight: Promise<GlobalUpdateSnapshot> | null = null;
  private versionFlight: Promise<GlobalUpdateSnapshot> | null = null;
  private artifactFlight: Promise<void> | null = null;
  private applyPromise: Promise<GlobalUpdateSnapshot> | null = null;
  private startup: ReturnType<typeof setTimeout> | null = null;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private generation = 0;
  private started = false;
  private readonly maintenance: MaintenanceCycle;
  private applying = false;
  constructor(
    private readonly deps: {
      store: ConfigDocumentStore;
      maintenanceError(error: unknown): void;
      prepare: Record<UpdateKind, () => Promise<GlobalUpdateItem>>;
      apply: (kind: UpdateKind) => Promise<void | UpdateKind[]>;
      refreshMeasurements?: () => Promise<void>;
      publish: (snapshot: GlobalUpdateSnapshot) => void;
    }
  ) {
    this.maintenance = new MaintenanceCycle(deps.store);
  }
  getSnapshot(): GlobalUpdateSnapshot {
    return { ...this.snapshot, items: this.snapshot.items.map((item) => ({ ...item })) };
  }
  /** 是否有 apply 正在执行：空闲自动安装据此避让，不抢跑并在 busy 失败后不误记「本会话已试过」。 */
  isApplying(): boolean {
    return this.applying;
  }
  start(): void {
    if (this.started) return;
    this.started = true;
    const generation = ++this.generation;
    const tick = async () => {
      let next = Date.now() + BACKGROUND_REFRESH_MS;
      try {
        next = await this.maintenance.runDue(
          () => this.check(),
          () => generation === this.generation
        );
      } catch (error) {
        try {
          this.deps.maintenanceError(error);
        } catch {
          /* A detached reporting subscriber must not disable the maintenance clock. */
        }
      } finally {
        if (generation === this.generation) {
          this.timer = setTimeout(
            () => {
              void tick();
            },
            Math.max(1, next - Date.now())
          );
          this.timer.unref?.();
        }
      }
    };
    this.startup = setTimeout(() => {
      this.startup = null;
      void tick();
    }, 30_000);
    this.startup.unref?.();
  }
  stop(): void {
    this.started = false;
    ++this.generation;
    if (this.startup) clearTimeout(this.startup);
    if (this.timer) clearTimeout(this.timer);
    this.startup = null;
    this.timer = null;
  }
  private publish(): void {
    this.deps.publish(this.getSnapshot());
  }
  private async prepare(kind: UpdateKind): Promise<void> {
    let item: GlobalUpdateItem;
    try {
      item = await this.deps.prepare[kind]();
    } catch (error) {
      const previous = this.snapshot.items.find(
        (entry) => entry.kind === kind && entry.status === 'ready'
      );
      item = {
        ...(previous ?? { kind, status: 'error' as const }),
        error: error instanceof Error ? error.message : String(error),
      };
    }
    this.snapshot.items = [...this.snapshot.items.filter((entry) => entry.kind !== kind), item];
    this.publish();
  }
  private artifacts(task: () => Promise<void>): Promise<void> {
    // A rejected prior artifact task must not skip the next queued task.
    const previous = this.artifactFlight;
    let work: Promise<void>;
    if (previous) {
      work = previous.then(task, task);
    } else {
      try {
        work = task();
      } catch (error) {
        work = Promise.reject(error);
      }
    }
    const flight = work.finally(() => {
      if (this.artifactFlight === flight) this.artifactFlight = null;
    });
    this.artifactFlight = flight;
    return flight;
  }
  /** The settings action checks only software and core versions. */
  checkVersions(): Promise<GlobalUpdateSnapshot> {
    if (this.versionFlight) return this.versionFlight;
    if (this.applying) return Promise.resolve(this.getSnapshot());
    this.snapshot.checking = true;
    this.publish();
    this.versionFlight = this.artifacts(async () => {
      await this.prepare('software');
      await this.prepare('core');
    })
      .finally(() => {
        this.versionFlight = null;
        this.snapshot.lastCheckedAt = Date.now();
        this.snapshot.checking = !!this.flight;
        this.publish();
      })
      .then(() => this.getSnapshot());
    return this.versionFlight;
  }
  /** Startup and six-hour maintenance include data, subscriptions and measurements. */
  async check(): Promise<GlobalUpdateSnapshot> {
    if (this.flight) return this.flight;
    // 维护周期在调用 action 前已落 attemptedAt 收据：apply 在飞时不能直接返回空快照，否则本轮检查被吞掉
    // 却仍被记录为已完成。等 apply 结束再执行本轮实际检查。
    while (this.applyPromise) {
      try {
        await this.applyPromise;
      } catch {
        /* apply 失败同样不阻止随后执行维护检查 */
      }
    }
    if (this.flight) return this.flight;
    if (this.applying) return this.getSnapshot();
    this.snapshot.checking = true;
    this.publish();
    this.flight = (async () => {
      await Promise.all([
        (async () => {
          await this.checkVersions();
          await this.artifacts(() => this.prepare('data'));
        })(),
        this.prepare('subscriptions'),
      ]);
      await this.deps.refreshMeasurements?.();
      this.snapshot.lastCheckedAt = Date.now();
    })()
      .finally(() => {
        this.flight = null;
        this.snapshot.checking = !!this.versionFlight;
        this.publish();
      })
      .then(() => this.getSnapshot());
    return this.flight;
  }
  markApplied(kinds: UpdateKind[]): void {
    this.snapshot.items = this.snapshot.items.map((item) =>
      kinds.includes(item.kind) && item.status === 'ready'
        ? { kind: item.kind, status: 'applied', version: item.version }
        : item
    );
    this.publish();
  }
  /** Reconcile a partially completed apply before its error propagates. */
  markPartialApply(progress: {
    applied?: UpdateKind[];
    stale?: UpdateKind[];
    errors?: Partial<Record<UpdateKind, string>>;
  }): void {
    const applied = new Set(progress.applied ?? []);
    const stale = new Set(progress.stale ?? []);
    const errors = progress.errors ?? {};
    this.snapshot.items = this.snapshot.items.map((item) => {
      if (item.status !== 'ready') return item;
      if (applied.has(item.kind))
        return { kind: item.kind, status: 'applied', version: item.version };
      const error = errors[item.kind];
      if (error) return { kind: item.kind, status: 'error', version: item.version, error };
      if (stale.has(item.kind)) return { kind: item.kind, status: 'latest' };
      return item;
    });
    this.publish();
  }
  async apply(kind: UpdateKind): Promise<GlobalUpdateSnapshot> {
    if (this.applying) throw new Error('Update preparation is busy');
    // 入口同步置闸：下方等待在途检查的 await 期间也必须挡住第二个 apply（否则两个调用都越过 busy 检查、
    // 先后执行 deps.apply，停/启代理与换核窗口互相踩踏）。
    this.applying = true;
    const work = (async () => {
      try {
        // 已预备的更新独立于在途检查：等待检查结束而非拒绝，避免「待重启」按钮在慢速检查期间不可点或点击报错。
        while (this.flight || this.versionFlight) {
          try {
            await (this.flight ?? this.versionFlight);
          } catch {
            /* A failed check must not block applying an already-prepared update. */
          }
        }
        if (!this.snapshot.items.some((item) => item.kind === kind && item.status === 'ready'))
          throw new Error('No prepared update');
        const appliedKinds = (await this.deps.apply(kind)) ?? [kind];
        this.markApplied(appliedKinds);
      } finally {
        this.applying = false;
        this.publish();
      }
      return this.getSnapshot();
    })();
    this.applyPromise = work;
    try {
      return await work;
    } finally {
      if (this.applyPromise === work) this.applyPromise = null;
    }
  }
}
