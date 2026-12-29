import { useMemo } from 'react';
import { ServerSelect } from '@/components/vpn/ServerSelect';
import { actionColor } from '@/config/theme';
import { isSubscriptionNotice } from '@shared/subscription-notice';
import { PoweroffOutlined, PlusOutlined, ThunderboltOutlined } from '@ant-design/icons';
import { Alert, Button, Card, Form } from 'antd';
import { useTranslation } from 'react-i18next';
import { Stack, ViewSwitch, ResponsiveActions, StatusTag } from '@/components/client';
import { SubscriptionQuota } from '@/components/vpn/SubscriptionQuota';
import { useAppStore } from '@/store/app-store';
import { useSpeedTestStore } from '@/store/useSpeedTestStore';
import type { ProxyMode } from '@shared/types';
import { patchConfig } from '@/store/config-mutations';
import { api } from '@/ipc';
import { notifyActionFailed, notifyActionSuccess } from '@/utils/feedback';
import { isServerComplete } from '@shared/server-completeness';
import { DIRECT_SERVER_ID, isDirectSelection } from '@shared/direct-selection';
import { meshNodeCarriesFullTunnel } from '@shared/endpoint-routes';
export function NodeConnectionControls({ onAdd }: { onAdd: () => void }) {
  const config = useAppStore((s) => s.config);
  const running = useAppStore((s) => s.connectionStatus?.proxyCore.running ?? false);
  const busy = useAppStore((s) => s.proxyBusy);
  const phase = useAppStore((s) => s.proxyPhase);
  const disconnectAction = phase === 'stopping' || (phase !== 'starting' && running);
  const start = useAppStore((s) => s.startProxy);
  const stop = useAppStore((s) => s.stopProxy);
  // 后台/上次启动失败原因（服务崩溃、always-on 启动失败、权限被撤销等）：
  // 旧实现只把它塞进状态对象、从不展示，用户只看到「未连接」。
  const coreError = useAppStore((s) =>
    s.connectionStatus?.proxyCore.running ? null : s.connectionStatus?.proxyCore.error
  );
  const { t } = useTranslation();
  const choices = useMemo(
    () =>
      config?.servers.filter(
        (n) => !isSubscriptionNotice(n.name) && isServerComplete(n) && meshNodeCarriesFullTunnel(n)
      ) ?? [],
    [config?.servers]
  );
  const selectedNode = config?.servers.find((n) => n.id === config.selectedServerId);
  // 所选节点所在组的流量配额：订阅节点取其归属订阅；自建/组网组无配额概念，不展示。
  const selectedGroupQuota = useMemo(
    () =>
      selectedNode?.subscriptionId
        ? config?.subscriptions?.find((sub) => sub.id === selectedNode.subscriptionId)
        : undefined,
    [selectedNode, config?.subscriptions]
  );
  const testing = useSpeedTestStore((s) => s.testing.length > 0);
  const selectedTesting = useSpeedTestStore(
    (s) =>
      !!selectedNode &&
      (s.proxyPending.includes(selectedNode.id) || s.entryPending.includes(selectedNode.id))
  );
  const change = async (patch: Partial<NonNullable<typeof config>>) => {
    if (!config) return;
    try {
      await patchConfig((current) => ({ ...current, ...patch }));
      notifyActionSuccess('save');
    } catch (e) {
      notifyActionFailed('save', e);
    }
  };
  return (
    <>
      <Card size="small">
        <Stack direction="row" align="center" wrap gap="control">
          {choices.length ? (
            <Form layout="inline" className="ds-inline-control-form">
              <Form.Item label={t('vpn.defaultNode')}>
                <Stack direction="row" gap="control" align="center">
                  <ServerSelect
                    aria-label={t('common.vocab.nodes')}
                    value={
                      isDirectSelection(config?.selectedServerId) ? null : config?.selectedServerId
                    }
                    servers={choices}
                    subscriptions={config?.subscriptions}
                    nodeGroups={config?.nodeGroups}
                    onChange={(id) => void change({ selectedServerId: id ?? DIRECT_SERVER_ID })}
                  />
                  {/* 直连哨兵不是「未选择」：选择器留空，但用标签如实显示当前出口是直连。 */}
                  {isDirectSelection(config?.selectedServerId) ? (
                    <StatusTag tone="neutral">{t('common.vocab.direct')}</StatusTag>
                  ) : null}
                </Stack>
              </Form.Item>
            </Form>
          ) : (
            <Alert title={t('vpn.noNodes')} type="info" />
          )}
          <ResponsiveActions justify="start">
            <Button
              title={t('vpn.proxySwitchHint')}
              color={disconnectAction ? actionColor('stop') : actionColor('start')}
              variant="outlined"
              icon={<PoweroffOutlined aria-hidden />}
              loading={busy}
              disabled={!disconnectAction && !config?.selectedServerId}
              onClick={() => void (disconnectAction ? stop() : start())}
            >
              {t(
                phase === 'starting'
                  ? 'vpn.enablingProxy'
                  : phase === 'stopping'
                    ? 'vpn.disablingProxy'
                    : disconnectAction
                      ? 'vpn.disableProxy'
                      : 'vpn.enableProxy'
              )}
            </Button>
            {phase === 'starting' ? (
              <Button
                onClick={() => void api.proxy.stop().catch((e) => notifyActionFailed('cancel', e))}
              >
                {t('common.actions.cancel')}
              </Button>
            ) : null}
            {selectedNode ? (
              <Button
                icon={<ThunderboltOutlined aria-hidden />}
                title={t('vpn.nodeDetectionHint')}
                loading={selectedTesting}
                disabled={testing}
                onClick={() => void useSpeedTestStore.getState().run([selectedNode])}
              >
                {t('common.vocab.testLatency')}
              </Button>
            ) : null}
            <Button icon={<PlusOutlined aria-hidden />} onClick={() => onAdd()}>
              {t('vpn.addSmart')}
            </Button>
          </ResponsiveActions>
          {/* 行右侧常驻所选组的剩余/总量（SubscriptionQuota 无数据时自身渲染 null，自建组自然留白）。 */}
          {selectedGroupQuota ? (
            <div className="vpn-nodes-controls__quota">
              <SubscriptionQuota info={selectedGroupQuota.userInfo} />
            </div>
          ) : null}
        </Stack>
        {coreError ? (
          <Alert
            type="error"
            showIcon
            title={t('vpn.connectFailureTitle')}
            description={coreError}
            action={
              <Button size="small" onClick={() => void start()}>
                {t('common.actions.retry')}
              </Button>
            }
          />
        ) : null}
      </Card>
    </>
  );
}

export function NodeRoutingControl() {
  const config = useAppStore((s) => s.config);
  const { t } = useTranslation();
  return (
    <ViewSwitch<ProxyMode>
      value={config?.proxyMode}
      onChange={async (value) => {
        try {
          await patchConfig((current) => ({ ...current, proxyMode: value }));
          notifyActionSuccess('save');
        } catch (e) {
          notifyActionFailed('save', e);
        }
      }}
      options={[
        // 分流三态在 320px 窄屏必须完整可见：英文用短标签，避免 Segmented 裁切（几何门禁）。
        { value: 'smart', label: t('vpn.routingSmart') },
        { value: 'global', label: t('vpn.routingGlobal') },
        { value: 'direct', label: t('vpn.routingDirect') },
      ]}
    />
  );
}
