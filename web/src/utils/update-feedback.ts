import i18n from '@/i18n';
import { notifyActionSuccess, notifyWarning } from '@/utils/feedback';

export interface UpdateApplyResult {
  success?: boolean;
  error?: string;
  /** 系统安装器已拉起（Android）：结果由系统界面完成，不再弹成功提示。 */
  installationRequested?: boolean;
  /** 缺少「安装未知应用」权限：已跳系统设置，必须明确告诉用户回来后重试。 */
  permissionRequired?: boolean;
}

/**
 * 更新安装的统一反馈。此前 permissionRequired 分支静默返回——用户被丢到系统设置页，
 * 不知道要开什么、也不知道回来要重试，表现为「点了更新没反应」。
 */
export function reportUpdateApply(result: UpdateApplyResult): void {
  if (!result.success) throw new Error(result.error);
  if (result.permissionRequired) {
    notifyWarning(i18n.t('vpn.installPermissionRequired'));
    return;
  }
  if (result.installationRequested) return;
  notifyActionSuccess('update');
}
