/**
 * IPC sender validation: 未信任来源（远端 http/data:）调用应被拒绝，file: 本地内容放行；
 * 无 senderFrame 的桩事件（单测兼容）维持既有行为。
 */
const handleSpy = jest.fn();
const removeHandlerSpy = jest.fn();
jest.mock('electron', () => ({
  app: { isPackaged: false },
  ipcMain: {
    handle: (...args: unknown[]) => handleSpy(...args),
    removeHandler: (...args: unknown[]) => removeHandlerSpy(...args),
  },
}));

import { IpcHandlerRegistry } from '../ipc-handler';
import { IPC_CHANNELS } from '../../../shared/ipc-channels';

beforeEach(() => {
  handleSpy.mockClear();
  removeHandlerSpy.mockClear();
});

function registeredHandler(handler: () => string) {
  const reg = new IpcHandlerRegistry();
  reg.register(IPC_CHANNELS.CONFIG_GET, handler);
  return handleSpy.mock.calls[0][1] as (
    event: unknown,
    args: unknown
  ) => Promise<{ success: boolean; data?: unknown; error?: string }>;
}

describe('IpcHandlerRegistry sender validation', () => {
  it('file: 发送方放行', async () => {
    const handler = jest.fn(() => 'ok');
    const wrapped = registeredHandler(handler);
    const res = await wrapped(
      { senderFrame: { url: 'file:///opt/app/renderer/index.html' } },
      undefined
    );
    expect(res).toEqual({ success: true, data: 'ok' });
    expect(handler).toHaveBeenCalled();
  });

  it('远端 http(s) / data: 发送方被拒绝，handler 不执行', async () => {
    const handler = jest.fn(() => 'ok');
    const wrapped = registeredHandler(handler);
    for (const url of ['https://evil.example/', 'data:text/html,hi', 'about:blank']) {
      const res = await wrapped({ senderFrame: { url } }, undefined);
      expect(res.success).toBe(false);
      expect(res.error).toContain('Untrusted IPC sender');
    }
    expect(handler).not.toHaveBeenCalled();
  });

  it('缺少 senderFrame 的桩事件保持兼容（单测旧路径）', async () => {
    const handler = jest.fn(() => 'ok');
    const wrapped = registeredHandler(handler);
    const res = await wrapped({}, undefined);
    expect(res).toEqual({ success: true, data: 'ok' });
  });
});
