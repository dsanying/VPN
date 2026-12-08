import { useCallback, useEffect, useState } from 'react';
import { Button } from 'antd';
import { ReloadOutlined } from '@ant-design/icons';
import { useTranslation } from 'react-i18next';
import { IconButton, QueryErrorAlert, Stack, StatusTag } from '@/components/client';
import { DesktopSection } from '@/components/vpn/DesktopSection';
import { api } from '@/ipc';
import { notifyActionFailed, notifyWarning } from '@/utils/feedback';
import type { PlatformPermissionKind, PlatformPermissionState } from '@shared/platform-permissions';
import './PermissionsSection.css';

/**
 * Android 权限链路：状态只读展示 + 显式申请/跳设置。
 * 目的不是「多一个设置页」，而是让每条链路的问题可见：
 * VPN 授权缺失 → 隧道无法建立；通知缺失 → 状态通知不可见；安装权限缺失 → 更新装不上；电池优化 → 后台可能被中断。
 * 从系统设置返回（visibilitychange）会重新读取，用户不必猜「到底生效没有」。
 */
export function PermissionsSection() {
  const { t } = useTranslation();
  const [state, setState] = useState<PlatformPermissionState | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState<PlatformPermissionKind | null>(null);
  const load = useCallback(async () => {
    try {
      setState(await api.system.permissions.status());
      setError(null);
    } catch (cause) {
      setError(cause);
    }
  }, []);
  useEffect(() => {
    let cancelled = false;
    // setState 只在异步回调里发生（不在 effect 同步体），避免级联渲染；
    // 同时监听可见性：用户从系统设置返回时重新读取，状态立即反映是否生效。
    const apply = () => {
      void api.system.permissions
        .status()
        .then((value) => {
          if (!cancelled) {
            setState(value);
            setError(null);
          }
        })
        .catch((cause) => {
          if (!cancelled) setError(cause);
        });
    };
    apply();
    const onVisibility = () => {
      if (document.visibilityState === 'visible') apply();
    };
    document.addEventListener('visibilitychange', onVisibility);
    return () => {
      cancelled = true;
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, []);
  const run = async (kind: PlatformPermissionKind, action: () => Promise<unknown>) => {
    setBusy(kind);
    try {
      await action();
      await load();
    } catch (error) {
      notifyActionFailed('save', error);
    } finally {
      setBusy(null);
    }
  };
  const requestVpn = () =>
    run('vpn', async () => {
      const result = await api.system.permissions.requestVpn();
      if (!result.authorized) notifyWarning(t('vpn.permissions.vpnDenied'));
    });
  const openSettings = (kind: PlatformPermissionKind) =>
    run(kind, () => api.system.permissions.openSettings(kind));
  const rows: {
    kind: PlatformPermissionKind;
    label: string;
    granted: boolean;
    hint: string;
    action: 'request' | 'settings';
  }[] = state
    ? [
        {
          kind: 'vpn',
          label: t('vpn.permissions.vpn'),
          granted: state.vpn,
          hint: t('vpn.permissions.vpnHint'),
          action: 'request',
        },
        {
          kind: 'notifications',
          label: t('vpn.permissions.notifications'),
          granted: state.notifications,
          hint: t('vpn.permissions.notificationsHint'),
          action: 'settings',
        },
        {
          kind: 'installPackages',
          label: t('vpn.permissions.installPackages'),
          granted: state.installPackages,
          hint: t('vpn.permissions.installPackagesHint'),
          action: 'settings',
        },
        {
          kind: 'battery',
          label: t('vpn.permissions.battery'),
          granted: state.battery,
          hint: t('vpn.permissions.batteryHint'),
          action: 'settings',
        },
      ]
    : [];
  return (
    <DesktopSection
      title={t('vpn.permissions.title')}
      tooltip={t('vpn.permissions.hint')}
      extra={
        <IconButton
          icon={<ReloadOutlined aria-hidden />}
          label={t('common.actions.refresh')}
          loading={busy !== null}
          onClick={() => void load()}
        />
      }
    >
      <Stack direction="column" gap="control">
        {error ? (
          <QueryErrorAlert
            error={error}
            errorTitle={t('vpn.permissions.loadFailed')}
            retryLabel={t('common.actions.retry')}
            onRetry={() => void load()}
          />
        ) : null}
        {rows.map((row) => (
          <Stack key={row.kind} direction="row" gap="control" align="center" wrap>
            <span>{row.label}</span>
            <StatusTag tone={row.granted ? 'success' : 'warning'}>
              {t(row.granted ? 'vpn.permissions.granted' : 'vpn.permissions.missing')}
            </StatusTag>
            {row.granted ? null : (
              <Button
                size="small"
                loading={busy === row.kind}
                disabled={busy !== null && busy !== row.kind}
                onClick={() =>
                  void (row.action === 'request' ? requestVpn() : openSettings(row.kind))
                }
              >
                {t(
                  row.action === 'request'
                    ? 'vpn.permissions.request'
                    : 'vpn.permissions.openSettings'
                )}
              </Button>
            )}
            <span className="vpn-permission-hint">{row.hint}</span>
          </Stack>
        ))}
      </Stack>
    </DesktopSection>
  );
}
