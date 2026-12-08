/** 平台权限状态：渲染端据此显示「缺什么、点哪里」，而不是等操作失败才猜原因。 */
export type PlatformPermissionKind = 'vpn' | 'notifications' | 'installPackages' | 'battery';
export interface PlatformPermissionState {
  /** 已获得 VPN 授权（VpnService.prepare 返回 null）。 */
  vpn: boolean;
  /** 通知权限（Android 13+ 运行时权限；低版本恒 true）。 */
  notifications: boolean;
  /** 允许安装未知来源应用（应用内更新所需）。 */
  installPackages: boolean;
  /** 电池优化已豁免（false = 系统可能在后台限制 VPN）。 */
  battery: boolean;
}
export const PLATFORM_PERMISSION_KINDS: readonly PlatformPermissionKind[] = [
  'vpn',
  'notifications',
  'installPackages',
  'battery',
];
/** 缺失项按固定顺序返回，供 UI 展示与诊断。 */
export function missingPermissions(state: PlatformPermissionState): PlatformPermissionKind[] {
  return PLATFORM_PERMISSION_KINDS.filter((kind) => !state[kind]);
}
