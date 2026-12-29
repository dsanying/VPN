import { test } from 'node:test';
import assert from 'node:assert/strict';
import { IpcClient, type ClientTransport } from './ipc-client.ts';

type Listener = (event: unknown, ...args: unknown[]) => void;

function createTransport() {
  const listeners = new Map<string, Set<Listener>>();
  const transport = {
    invoke: async () => ({ success: true, data: undefined }),
    on: (channel: string, listener: Listener) => {
      let group = listeners.get(channel);
      if (!group) {
        group = new Set();
        listeners.set(channel, group);
      }
      group.add(listener);
      return () => {
        group.delete(listener);
      };
    },
    once: (channel: string, listener: Listener) => {
      let group = listeners.get(channel);
      if (!group) {
        group = new Set();
        listeners.set(channel, group);
      }
      const wrapper: Listener = (event, ...args) => {
        group.delete(wrapper);
        listener(event, ...args);
      };
      group.add(wrapper);
    },
    off: (channel: string, listener: Listener) => {
      listeners.get(channel)?.delete(listener);
    },
    removeAllListeners: (channel: string) => {
      listeners.delete(channel);
    },
  } as unknown as ClientTransport;
  return {
    transport,
    emit(channel: string, data: unknown) {
      for (const listener of [...(listeners.get(channel) ?? [])]) listener({}, data);
    },
  };
}

test('on unsubscribe and off remove the matching original listener', () => {
  const { transport, emit } = createTransport();
  const client = new IpcClient(transport);
  const received: string[] = [];
  const listener = (data: unknown) => received.push(String(data));
  const unsubscribe = client.on<string>('channel', listener);
  assert.equal(client.getListenerCount('channel'), 1);
  emit('channel', 'first');
  unsubscribe();
  assert.equal(client.getListenerCount('channel'), 0);
  emit('channel', 'ignored');
  client.on<string>('channel', listener);
  client.off('channel', listener);
  assert.equal(client.getListenerCount('channel'), 0);
  emit('channel', 'ignored-too');
  assert.deepEqual(received, ['first']);
});

test('once clears its local tracking after firing and removeAllListeners clears channels', () => {
  const { transport, emit } = createTransport();
  const client = new IpcClient(transport);
  const received: number[] = [];
  client.once<number>('once', (value) => received.push(value));
  assert.equal(client.getListenerCount('once'), 1);
  emit('once', 1);
  emit('once', 2);
  assert.deepEqual(received, [1]);
  assert.equal(client.getListenerCount('once'), 0);
  let removable = 0;
  const removableListener = () => removable++;
  client.once('removable', removableListener);
  client.off('removable', removableListener);
  emit('removable', 1);
  assert.equal(removable, 0);
  assert.equal(client.getListenerCount('removable'), 0);
  client.on<string>('multi', () => {});
  client.removeAllListeners();
  assert.deepEqual(client.getRegisteredChannels(), []);
});
