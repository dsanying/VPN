import { CheckCircleFilled } from '@ant-design/icons';
import { nodeGroupName } from '@shared/node-identity';
import { NodeRegionIcon } from '@/components/vpn/NodeRegionIcon';
import { indexedServer } from '@/components/vpn/nodeDisplayCache';
import { useTranslation } from 'react-i18next';
import { AppEmpty, MetadataTag } from '@/components/client';
import { entryLatencySummary } from '@/domain/lib/entry-latency';
import { useAppStore } from '@/store/app-store';
import { formatDateTime } from '@/utils/dateTime';
import type { ServerConfig } from '@shared/types';
import { LatencyCell } from './LatencyCell';
import { NodeActions } from './NodeActions';
import './NodeList.css';

type NodeActionProps = Omit<Parameters<typeof NodeActions>[0], 'node' | 'selected' | 'testing'>;

type NodeListProps = NodeActionProps & {
  nodes: ServerConfig[];
  selected: string | null;
  testing: string[];
  /** 筛选单一来源时来源名已由页面上下文可见，卡片不再重复来源标签。 */
  suppressGroup?: boolean;
  /** 手机档(<576px)：单列单行。两列网格在 390px 宽下每卡仅 ~180px，名字被挤断、操作按钮被 hover 隐藏。 */
  compact?: boolean;
};

/** 节点紧凑卡片:用户不关心协议细节——只保留名字、来源标签与一项合并状态指标(延时即连通性)。 */
export function NodeList({
  nodes,
  selected,
  testing,
  suppressGroup,
  compact,
  ...actions
}: NodeListProps) {
  const { t } = useTranslation();
  if (!nodes.length) return <AppEmpty />;
  return (
    <ul
      className={`vpn-node-list${compact ? ' vpn-node-list--compact' : ''}`}
      aria-label={t('common.vocab.nodes')}
    >
      {nodes.map((node) => (
        <NodeCard
          key={node.id}
          node={node}
          isSelected={selected === node.id}
          testing={testing}
          suppressGroup={suppressGroup}
          compact={compact}
          {...actions}
        />
      ))}
    </ul>
  );
}

function NodeCard({
  node,
  isSelected,
  testing,
  suppressGroup,
  compact,
  ...actions
}: NodeActionProps & {
  node: ServerConfig;
  isSelected: boolean;
  testing: string[];
  suppressGroup?: boolean;
  compact?: boolean;
}) {
  const { t } = useTranslation();
  const nodeConfig = useAppStore((state) => indexedServer(state.config?.servers, node.id));
  const subscriptions = useAppStore((state) => state.config?.subscriptions);
  const nodeGroups = useAppStore((state) => state.config?.nodeGroups);
  const entry = useAppStore((state) => state.probeDetails[node.id]?.entry);
  const testedAt = useAppStore((state) => state.latencyTestedAt[node.id]);
  const proxyLatency = useAppStore((state) => state.latencyMap[node.id]);
  // 来源组名降级为小标签；与共享 NodeIdentity 同源计算，不改变路由身份。
  const group =
    suppressGroup || !nodeConfig
      ? undefined
      : nodeGroupName(
          nodeConfig,
          subscriptions,
          {
            manual: t('common.vocab.manualNodes'),
            mesh: t('common.vocab.meshNetworking'),
          },
          nodeGroups
        );
  const latency = (
    <span
      className="vpn-node-list__lat"
      data-slot="proxy"
      title={
        [
          proxyLatency != null && proxyLatency >= 0
            ? `${t('vpn.proxyLatency')} ${proxyLatency}ms`
            : undefined,
          entry ? `${t('vpn.entryLatency')} ${entryLatencySummary(entry, t)}` : undefined,
          testedAt ? formatDateTime(testedAt) : undefined,
        ]
          .filter(Boolean)
          .join('\n') || undefined
      }
    >
      <LatencyCell node={node} variant="card" />
    </span>
  );
  return (
    <li className="vpn-node-list__item" data-selected={isSelected}>
      <button
        type="button"
        className="vpn-node-list__card"
        aria-pressed={isSelected}
        title={node.name}
        onClick={() => {
          if (!isSelected) void actions.select(node);
        }}
      >
        <span className="vpn-node-list__identity">
          {isSelected ? (
            <CheckCircleFilled
              className="vpn-node-list__current"
              aria-label={t('common.vocab.current')}
            />
          ) : null}
          <NodeRegionIcon nodeId={node.id} />
          <span className="vpn-node-list__name">{node.name}</span>
          {/* 手机档单行:状态指标并入首行;来源标签让位(来源可由筛选/管理页查看),避免两行占位。 */}
          {compact ? latency : null}
        </span>
        {compact ? null : (
          <span className="vpn-node-list__footer">
            {group && <MetadataTag className="vpn-node-list__source">{group}</MetadataTag>}
            {/* 连通性与延时合并为一项指标:有值显示毫秒数(颜色分档),失败直接显示原因,不再并列两个状态。 */}
            {latency}
          </span>
        )}
      </button>
      <div className="vpn-node-list__ops">
        <NodeActions
          node={node}
          selected={isSelected}
          testing={testing.includes(node.id)}
          variant="card"
          {...actions}
        />
      </div>
    </li>
  );
}
