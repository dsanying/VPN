import { IPC_CHANNELS as C } from '../../../shared/ipc-channels';
import { registerIpcHandler } from '../ipc-handler';
import { ipcEventEmitter } from '../ipc-events';
import { mainEventEmitter, MAIN_EVENTS } from '../main-events';
import type { EnterpriseProfileInput } from '../../../shared/enterprise-vpn';
import type { EnterpriseVpnService } from '../../services/enterprise/EnterpriseVpnService';
import type { ConfigManager } from '../../services/ConfigManager';
export function registerEnterpriseHandlers(
  service: EnterpriseVpnService,
  configManager: ConfigManager
): void {
  registerIpcHandler(C.ENTERPRISE_GET, () => service.snapshot());
  registerIpcHandler<{ gateway: string }, unknown>(C.ENTERPRISE_DETECT, (_e, args) =>
    service.discovery.detect(args.gateway)
  );
  // F-1 恒双播：service.save 内部 mutateConfig 不广播（ConfigManager 契约）——缺一令编辑企业节点后
  // 渲染端列表陈旧、代理对账不触发（凭据变更不生效），曾由「使用中拒绝编辑」硬块意外掩盖。
  registerIpcHandler<EnterpriseProfileInput, unknown>(C.ENTERPRISE_SAVE, async (_e, args) => {
    const result = await service.save(args);
    const config = await configManager.loadConfig();
    ipcEventEmitter.sendToAll(C.EVENT_CONFIG_CHANGED, { newValue: config });
    mainEventEmitter.emit(MAIN_EVENTS.CONFIG_CHANGED, config);
    return result;
  });
  registerIpcHandler<{ id: string; value: Parameters<EnterpriseVpnService['respond']>[1] }, void>(
    C.ENTERPRISE_RESPOND,
    (_e, args) => service.respond(args.id, args.value)
  );
}
