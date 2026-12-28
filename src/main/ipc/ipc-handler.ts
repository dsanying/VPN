import { redactLogText } from '../../shared/log-redact';
import { traceOperation } from '../services/OperationContext';
import { app, ipcMain, IpcMainInvokeEvent } from 'electron';
import { ApiResponse } from '../../shared/types';
import { channelErrorCode, IpcChannel } from '../../shared/ipc-channels';
import type { LogManager } from '../services/LogManager';
import { isTrustedIpcSenderUrl } from './sender-validation';

/** 开发环境标识（与 index.ts 一致：仅 NODE_ENV=development 暴露堆栈等调试信息） */
const isDevelopment = process.env.NODE_ENV === 'development';
const devServerUrl = process.env.SHADOWVPN_DEV_URL || 'http://localhost:5173';

/**
 * 可选的 LogManager 实例（由 main/index.ts 在启动期经 setIpcLogger 注入）。
 * 用于生产期把「同名 channel 重复注册」这类异常记入应用日志（开发期直接抛错，无需此实例）。
 */
let ipcLogger: LogManager | null = null;

/**
 * 注入 LogManager 供 IPC 注册器在生产环境记录异常（如同名 channel 重复注册）。
 * 在 main/index.ts 创建 LogManager 之后、注册任何 IPC handler 之前调用一次。
 */
export function setIpcLogger(logManager: LogManager | null): void {
  ipcLogger = logManager;
}

export type IpcHandler<TArgs = any, TResult = any> = (
  event: IpcMainInvokeEvent,
  args: TArgs
) => Promise<TResult> | TResult;

export class IpcHandlerRegistry {
  private handlers: Map<IpcChannel, IpcHandler> = new Map();

  /** @param channel 收紧为 IpcChannel 联合类型，编译期根治孤儿字面量 */
  register<TArgs = any, TResult = any>(
    channel: IpcChannel,
    handler: IpcHandler<TArgs, TResult>
  ): void {
    if (this.handlers.has(channel)) {
      // 同名 channel 二次注册是 bug（后注册者静默覆盖前者，导致前者的 handler 失效且难排查）。
      // 开发期直接抛错及早暴露；生产期不能崩主进程，改为记入 LogManager 供事后排查。
      const msg = `IPC handler for channel "${channel}" is already registered. Overwriting.`;
      if (!app.isPackaged) {
        throw new Error(msg);
      }
      ipcLogger?.addLog('warn', msg, 'IpcHandlerRegistry');
    }

    const wrappedHandler = async (
      event: IpcMainInvokeEvent,
      args: TArgs
    ): Promise<ApiResponse<TResult>> => {
      try {
        // 真实 Electron 事件恒带 senderFrame；单测/桩事件缺省该字段时跳过校验（不弱化生产路径）。
        const senderFrame = (event as Partial<IpcMainInvokeEvent>).senderFrame;
        if (
          senderFrame !== undefined &&
          !isTrustedIpcSenderUrl(senderFrame?.url, isDevelopment ? devServerUrl : undefined)
        ) {
          throw new Error('Untrusted IPC sender');
        }
        const result = await traceOperation(
          channel,
          (context, error) => {
            // No request/response payloads: saved credentials and callbacks are private.
            const readOnly = /:(?:get|read|is|has|stateExists|measurements)/i.test(channel);
            if (readOnly && (context.phase === 'start' || context.phase === 'success')) return;
            const level =
              context.phase === 'failure'
                ? 'error'
                : context.phase === 'progress'
                  ? 'warn'
                  : readOnly
                    ? 'debug'
                    : 'info';
            ipcLogger?.addLog(
              level,
              `operation=${channel}; phase=${context.phase}; traceId=${context.traceId}; durationMs=${context.durationMs ?? 0}${error instanceof Error ? `; ${error.message}` : ''}`,
              'Operation',
              error instanceof Error ? error.stack : undefined,
              context
            );
          },
          async () => handler(event, args),
          (value) =>
            !!value &&
            typeof value === 'object' &&
            (('success' in value && value.success === false) || ('error' in value && !!value.error))
        );

        return {
          success: true,
          data: result,
        };
      } catch (error) {
        const rawMessage = error instanceof Error ? error.message : String(error);
        console.error(`[IPC] Error handling channel "${channel}":`, redactLogText(rawMessage));

        const explicitCode = (error as any)?.code;
        // 未显式声明 code 的失败也必须有稳定错误码：日志/渲染端可据此归类，避免只靠中文自由文本匹配。
        const errorCode =
          typeof explicitCode === 'string' && explicitCode
            ? explicitCode
            : channelErrorCode(channel);
        const errorStack = error instanceof Error ? error.stack : undefined;
        // Arguments are intentionally excluded: they may contain subscription credentials.
        ipcLogger?.addLog(
          'error',
          `IPC request failed: ${channel}; code=${errorCode ?? 'unknown'}; ${rawMessage}`,
          'IpcHandlerRegistry',
          errorStack
        );

        // 记录详细错误堆栈：仅开发环境输出，生产环境不暴露堆栈
        if (isDevelopment && errorStack) {
          console.error(`[IPC] Stack trace:`, redactLogText(errorStack));
        }

        // 渲染端回传脱敏后的错误（SecAudit M4）：服务侧错误文本可能内嵌节点字段/订阅 URL 残段，
        // 与日志 console 走同一 redactLogText 口径，不再「日志脱敏、回传明文」漂移。
        return {
          success: false,
          error: redactLogText(rawMessage),
          code: errorCode,
        };
      }
    };

    this.handlers.set(channel, wrappedHandler);
    // 覆盖注册前必须先摘除旧 handler：Electron 的 ipcMain.handle 对同名 channel 二次调用会直接
    // throw "Attempted to register a second handler"。生产分支已选择「不崩、记 warn 后覆盖」，若不先
    // removeHandler，紧随的 handle 仍会抛崩主进程，与「生产不崩」意图相悖。removeHandler 对未注册
    // channel 是安全 no-op（首次注册无副作用），与 unregister() 的用法一致。
    ipcMain.removeHandler(channel);
    ipcMain.handle(channel, wrappedHandler);
  }

  unregister(channel: IpcChannel): void {
    if (this.handlers.has(channel)) {
      ipcMain.removeHandler(channel);
      this.handlers.delete(channel);
    }
  }

  unregisterAll(): void {
    for (const channel of this.handlers.keys()) {
      ipcMain.removeHandler(channel);
    }
    this.handlers.clear();
  }

  getRegisteredChannels(): IpcChannel[] {
    return Array.from(this.handlers.keys());
  }

  isRegistered(channel: IpcChannel): boolean {
    return this.handlers.has(channel);
  }
}

export const ipcHandlerRegistry = new IpcHandlerRegistry();

export function registerIpcHandler<TArgs = any, TResult = any>(
  channel: IpcChannel,
  handler: IpcHandler<TArgs, TResult>
): void {
  ipcHandlerRegistry.register(channel, handler);
}
