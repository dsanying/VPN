# IPC handlers

[简体中文](README.md) · **English**

This directory holds the IPC handlers that service requests from the renderer. Each module exports a `registerXxxHandlers(...)` function; `index.ts` wires them up in the main process. Channel names are centralized as constants in [`src/shared/ipc-channels.ts`](../../../shared/ipc-channels.ts) (`IPC_CHANNELS.*`) — that file is the source of truth for exact channel strings.

## Handler modules

| Module | Responsibility |
|---|---|
| `autostart-handlers.ts` | Launch on boot |
| `backup-handlers.ts` | Config backup / restore |
| `config-handlers.ts` | Read/save user config, proxy mode, get/set individual values |
| `diagnostic-handlers.ts` | Diagnostic report collect / export |
| `enterprise-handlers.ts` | Enterprise VPN profiles and connection |
| `helper-handlers.ts` | Privilege helper install / status |
| `ipinfo-handlers.ts` | Exit-IP / geo lookup |
| `log-handlers.ts` | Get/clear logs, set level, live `event:logReceived` broadcast |
| `proxy-handlers.ts` | Start/stop proxy, mode switch, node hot-switch, traffic stats |
| `rules-handlers.ts` | Custom routing rules CRUD + ordering |
| `server-handlers.ts` | Parse / add / update / delete nodes, add-from-URL |
| `speed-test-handlers.ts` | Node speed test (batch + progress broadcast) |
| `stats-subscription-handlers.ts` | Stats / connections stream subscriptions (stats, aggregate, detail) |
| `subscription-handlers.ts` | Import & update subscriptions, scheduling |
| `system-handlers.ts` | System capabilities (process enumeration, installed applications) |
| `unlock-handlers.ts` | Website connectivity / unlock checks |
| `update-handlers.ts` | App updates and global update checks |
| `version-handlers.ts` | App / core version info |

## Registering (main process)

Each module exposes a `registerXxxHandlers(...)`; they're imported and called from `index.ts`. For example:

```typescript
import { registerConfigHandlers, registerServerHandlers, registerLogHandlers /* … */ } from './ipc/handlers';

registerConfigHandlers(configManager);
registerServerHandlers(protocolParser, configManager);
registerLogHandlers(logManager);
// … the remaining registerXxxHandlers
```

## Calling (renderer)

```typescript
const logs = await window.ipcRenderer.invoke('logs:get', { limit: 100 });

window.ipcRenderer.on('event:logReceived', (_event, log) => {
  console.log('New log:', log);
});
```

## Event broadcast

Events (e.g. live logs) use `IpcEventEmitter` to reach every open window:

1. On window creation, `ipcEventEmitter.registerWindow(mainWindow)` registers it.
2. When a service emits (e.g. LogManager's `log` event), the handler calls `broadcastEvent()` to fan out to all windows.
3. The renderer subscribes via `ipcRenderer.on('event:logReceived', …)`.

This supports multi-window scenarios — all windows receive updates in real time. Log events are filtered by the current log level before broadcast.
