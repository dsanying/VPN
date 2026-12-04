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
                : 'neutral'
      }
    >
      {testing ? t('vpn.availability.checking') : nodeAvailabilityLabel(state, t)}
    </StatusTag>
  );
  return measured && !testing ? <HelpTip title={formatDateTime(measured)}>{tag}</HelpTip> : tag;
}

/**
 * 紧凑卡片专用：信息无冗余版本。LatencyCell 在未测/待测时已显示「未测/待测」，
 * 这里在同样状态下不再重复显示状态标签，只展示有信息量的状态（可用/失败/过期/无法确认/检测中）。
 */
export function CardAvailability({ nodeId }: { nodeId: string }) {
  const { t } = useTranslation();
  const time = useMeasurementClock();
  const testing = useSpeedTestStore((s) => s.proxyPending.includes(nodeId));
  const measured = useAppStore((s) => s.latencyTestedAt[nodeId]);
  const state = useAppStore((s) =>
    cachedNodeAvailability(s, nodeId, Math.max(time, now().valueOf()))
  );
  if (!testing && (state === 'untested' || state === 'stale' || state === 'unknown')) return null;
  const tag = (
    <StatusTag
      tone={
        testing
          ? 'info'
          : state === 'available'
            ? 'success'
            : state === 'failed'
              ? 'error'
              : 'warning'
      }
    >
      {testing ? t('vpn.availability.checking') : nodeAvailabilityLabel(state, t)}
    </StatusTag>
  );
  return measured && !testing ? <HelpTip title={formatDateTime(measured)}>{tag}</HelpTip> : tag;
}
