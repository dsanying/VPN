import { Form, Switch } from 'antd';
import { useTranslation } from 'react-i18next';
import { FormGrid, FieldLabel } from '@/components/client';
import { useAppStore } from '@/store/app-store';
import { patchConfig } from '@/store/config-mutations';
import { notifyActionFailed, notifyActionSuccess } from '@/utils/feedback';
import { TextSetting } from '@/components/vpn/TextSetting';
import { NumberSetting } from '@/components/vpn/NumberSetting';
import type { UserConfig } from '@shared/types';
import { parseDnsServerSpec } from '@shared/dns';
export function NetworkOptions() {
  const { t } = useTranslation();
  const config = useAppStore((s) => s.config);
  // 空 = 回退默认(合法);非空必须过共享 parseDnsServerSpec——与桌面/Android 核心构建同一真值,
  // 杜绝「UI 存成功但核心静默回退默认」或 Android 编译失败的双端分裂后果。
  const dnsValidator = () => (value: string) => {
    const trimmed = value.trim();
    if (!trimmed) return null;
    return parseDnsServerSpec(trimmed) ? null : t('vpn.dnsInvalid');
  };
  const change = (patch: Partial<UserConfig>) =>
    void patchConfig((current) => ({ ...current, ...patch }))
      .then(() => notifyActionSuccess('save'))
      .catch((e) => notifyActionFailed('save', e));
  return (
    <Form layout="vertical">
      <FormGrid columns={3}>
        <Form.Item label={<FieldLabel label={t('vpn.mixedPort')} help={t('vpn.mixedPortHint')} />}>
          <NumberSetting
            aria-label={t('vpn.mixedPort')}
            min={1}
            max={65535}
            value={config?.mixedPort ?? 7890}
            onCommit={(value) => patchConfig((current) => ({ ...current, mixedPort: value }))}
          />
        </Form.Item>
        <Form.Item label={<FieldLabel label={t('vpn.allowLan')} help={t('vpn.allowLanHint')} />}>
          <Switch
            aria-label={t('vpn.allowLan')}
            checked={config?.allowLan}
            onChange={(value) => void change({ allowLan: value })}
          />
        </Form.Item>
        <Form.Item
          label={<FieldLabel label={t('vpn.domesticDns')} help={t('vpn.domesticDnsHint')} />}
        >
          <TextSetting
            validate={dnsValidator()}
            label={t('vpn.domesticDns')}
            value={config?.dnsConfig?.domesticDns}
            onCommit={(value) =>
              patchConfig((current) => ({
                ...current,
                dnsConfig: {
                  foreignDns: 'https://dns.google/dns-query',
                  ...current.dnsConfig,
                  domesticDns: value,
                },
              }))
            }
          />
        </Form.Item>
        <Form.Item
          label={<FieldLabel label={t('vpn.foreignDns')} help={t('vpn.foreignDnsHint')} />}
        >
          <TextSetting
            validate={dnsValidator()}
            label={t('vpn.foreignDns')}
            value={config?.dnsConfig?.foreignDns}
            onCommit={(value) =>
              patchConfig((current) => ({
                ...current,
                dnsConfig: {
                  domesticDns: 'https://doh.pub/dns-query',
                  ...current.dnsConfig,
                  foreignDns: value,
                },
              }))
            }
          />
        </Form.Item>
        <Form.Item label={<FieldLabel label={t('common.vocab.ipv6')} help={t('vpn.ipv6Hint')} />}>
          <Switch
            aria-label={t('common.vocab.ipv6')}
            checked={config?.enableIPv6}
            onChange={(value) => void change({ enableIPv6: value })}
          />
        </Form.Item>
      </FormGrid>
    </Form>
  );
}
