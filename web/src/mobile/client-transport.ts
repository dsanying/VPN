import type { PortableClientService } from '@shared/portable-client-service';
import type { ClientTransport } from '@/ipc/ipc-client';

type Listener = (event: unknown, ...args: unknown[]) => void;
/** Mobile event envelope preserves the existing renderer contract without impersonating Electron. */
export class MobileClientTransport implements ClientTransport {
  private listeners = new Map<string, Map<Listener, Set<() => void>>>();
  private onceWrappers = new Map<string, Map<Listener, Set<Listener>>>();
  private closed = false;
  constructor(private service: PortableClientService) {}
  async invoke<T>(channel: string, args?: unknown): Promise<T> {
    if (this.closed) throw new Error('Mobile transport is closed');
    return (await this.service.invoke(channel, args)) as T;
  }
  on(channel: string, listener: Listener): () => void {
    if (this.closed) throw new Error('Mobile transport is closed');
    const callbacks = this.listeners.get(channel) ?? new Map<Listener, Set<() => void>>();
    this.listeners.set(channel, callbacks);
    const removers = callbacks.get(listener) ?? new Set<() => void>();
    callbacks.set(listener, removers);
    let detach: () => void;
    try {
      detach = this.service.on(channel, (data) => listener(undefined, data));
    } catch (error) {
      if (!removers.size) callbacks.delete(listener);
      if (!callbacks.size) this.listeners.delete(channel);
      throw error;
    }
    const remove = () => {
      detach();
      removers.delete(remove);
      if (!removers.size) callbacks.delete(listener);
      if (!callbacks.size) this.listeners.delete(channel);
    };
    removers.add(remove);
    return remove;
  }
  once(channel: string, listener: Listener): void {
    if (this.closed) throw new Error('Mobile transport is closed');
    const wrappers = this.onceWrappers.get(channel) ?? new Map<Listener, Set<Listener>>();
    this.onceWrappers.set(channel, wrappers);
    const registered = wrappers.get(listener) ?? new Set<Listener>();
    wrappers.set(listener, registered);
    let remove!: () => void;
    const wrapper: Listener = (...args) => {
      remove();
      const current = this.onceWrappers.get(channel);
      const pending = current?.get(listener);
      if (pending) {
        pending.delete(wrapper);
        if (!pending.size) current!.delete(listener);
        if (!current!.size) this.onceWrappers.delete(channel);
      }
      listener(...args);
    };
    try {
      remove = this.on(channel, wrapper);
    } catch (error) {
      if (!registered.size) wrappers.delete(listener);
      if (!wrappers.size) this.onceWrappers.delete(channel);
      throw error;
    }
    registered.add(wrapper);
  }
  off(channel: string, listener: Listener): void {
    for (const remove of [...(this.listeners.get(channel)?.get(listener) ?? [])]) remove();
    const wrappers = this.onceWrappers.get(channel);
    const registered = wrappers?.get(listener);
    if (!registered) return;
    for (const wrapper of [...registered]) {
      for (const remove of [...(this.listeners.get(channel)?.get(wrapper) ?? [])]) remove();
    }
    wrappers!.delete(listener);
    if (!wrappers!.size) this.onceWrappers.delete(channel);
  }
  removeAllListeners(channel: string): void {
    for (const removers of [...(this.listeners.get(channel)?.values() ?? [])])
      for (const remove of [...removers]) remove();
    this.onceWrappers.delete(channel);
  }
  close(): void {
    for (const channel of [...this.listeners.keys()]) this.removeAllListeners(channel);
    this.onceWrappers.clear();
    this.closed = true;
  }
}
