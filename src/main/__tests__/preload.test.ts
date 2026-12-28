/**
 * preload IPC 桥测试：确认监听回调不跨界传递 Electron IpcRendererEvent（sender 特权对象），
 * 且 on() 返回的退订闭包能移除 Node 侧真实注册的 wrapped listener。
 */
const listeners = new Map<string, (...args: any[]) => void>();
const onSpy = jest.fn((channel: string, fn: (...args: any[]) => void) => {
  listeners.set(channel, fn);
});
const onceSpy = jest.fn();
const removeListenerSpy = jest.fn((channel: string, fn: (...args: any[]) => void) => {
  if (listeners.get(channel) === fn) listeners.delete(channel);
});
const exposed: Record<string, any> = {};
const invokeSpy = jest.fn();

jest.mock('electron', () => ({
  contextBridge: {
    exposeInMainWorld: (key: string, api: unknown) => {
      exposed[key] = api;
    },
  },
  ipcRenderer: {
    invoke: (...args: unknown[]) => invokeSpy(...args),
    on: (channel: string, fn: (...args: any[]) => void) => onSpy(channel, fn),
    once: (channel: string, fn: (...args: any[]) => void) => onceSpy(channel, fn),
    removeListener: (channel: string, fn: (...args: any[]) => void) =>
      removeListenerSpy(channel, fn),
    off: jest.fn(),
    removeAllListeners: jest.fn(),
  },
  webFrame: { getResourceUsage: () => ({}) },
}));

type Listener = (event: unknown, ...args: unknown[]) => void;

beforeAll(() => {
  require('../preload');
});

beforeEach(() => {
  listeners.clear();
  onSpy.mockClear();
  onceSpy.mockClear();
  removeListenerSpy.mockClear();
});

describe('preload ipcRenderer bridge', () => {
  it('on 回调收到空事件占位（不含 sender）且 payload 原样透传', () => {
    const api = exposed.electron;
    const received: unknown[] = [];
    api.ipcRenderer.on('event:test', (event: unknown, payload: unknown) => {
      received.push(event, payload);
    });
    const wrapped = listeners.get('event:test')!;
    const sender = { send: jest.fn() };
    wrapped({ sender }, 'payload');
    expect(received).toEqual([{}, 'payload']);
    expect((received[0] as { sender?: unknown }).sender).toBeUndefined();
  });

  it('on 返回的退订闭包移除 Node 侧 wrapped listener', () => {
    const api = exposed.electron;
    const unsubscribe = api.ipcRenderer.on('event:test', () => {});
    expect(listeners.has('event:test')).toBe(true);
    unsubscribe();
    expect(removeListenerSpy).toHaveBeenCalledWith('event:test', expect.any(Function));
    expect(listeners.has('event:test')).toBe(false);
  });

  it('once 回调同样不暴露 sender', () => {
    const api = exposed.electron;
    let received: unknown[] = [];
    api.ipcRenderer.once('event:once', (event: unknown, payload: unknown) => {
      received = [event, payload];
    });
    const wrapped = onceSpy.mock.calls[0][1] as Listener;
    wrapped({ sender: {} }, 42);
    expect(received).toEqual([{}, 42]);
  });
});
