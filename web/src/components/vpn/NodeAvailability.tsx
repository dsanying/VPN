import { useSpeedTestStore } from '@/store/useSpeedTestStore';
import { nodeAvailabilityLabel } from './nodeAvailabilityLabel';
import { useMeasurementClock } from './useMeasurementClock';
import { useTranslation } from 'react-i18next';
import { cachedNodeAvailability } from './cachedNodeAvailability';
import { useAppStore } from '@/store/app-store';
import { StatusTag, HelpTip } from '@/components/client';
import { formatDateTime, now } from '@/utils/dateTime';

export function NodeAvailability({ nodeId }: { nodeId: string }) {
  const { t } = useTranslation();
  const time = useMeasurementClock();
  const testing = useSpeedTestStore((s) => s.proxyPending.includes(nodeId));
  const measured = useAppStore((s) => s.latencyTestedAt[nodeId]);
  const state = useAppStore((s) =>
    cachedNodeAvailability(s, nodeId, Math.max(time, now().valueOf()))
  );
  // 与节点卡片(deriveLatencyBadge)同一口径:TS 未登录是「需登录」而非「未测」——
  // 此前 cachedNodeAvailability 把它折叠进 invalidated→untested,下拉里显示「未测」、卡片却写「需登录」。
  const tsNeedsLogin = useAppStore((s) => {
    const node = s.config?.servers?.find((server) => server.id === nodeId);
    return (
      node?.protocol === 'tailscale' &&
      !node.tailscaleSettings?.authKey?.trim() &&
      s.tailscaleLoginStates[nodeId] !== true
    );
  });

  const tag = (
    <StatusTag
      tone={
        testing
          ? 'info'
          : state === 'available'
            ? 'success'
            : state === 'failed'
              ? 'error'
              : state === 'unknown'
                ? 'warning'
                : tsNeedsLogin
                  ? 'warning'
                  : 'neutral'
      }
    >
      {testing
        ? t('vpn.availability.checking')
        : tsNeedsLogin
          ? t('vpn.needsLogin')
          : nodeAvailabilityLabel(state, t)}
    </StatusTag>
  );
  return measured && !testing ? <HelpTip title={formatDateTime(measured)}>{tag}</HelpTip> : tag;
}
