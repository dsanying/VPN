import {
  DeleteOutlined,
  EditOutlined,
  LinkOutlined,
  SyncOutlined,
  EyeOutlined,
  ArrowUpOutlined,
  ArrowDownOutlined,
} from '@ant-design/icons';
import { Button, Form, Grid, Input, Modal, Typography } from 'antd';
import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { NodeGroupConfig, SubscriptionConfig, ServerConfig } from '@shared/types';
import type {
  SubscriptionConnectivity,
  SubscriptionLinkProbe,
} from '@shared/subscription-connectivity';
import { groupServersBySubscription } from '@shared/server-grouping';
import {
  AtomicValue,
  QueryErrorAlert,
  IconButton,
  columnWidth,
  buildTablePagination,
  Popconfirm,
  ResponsiveActions,
  Stack,
  Table,
  TablePanel,
} from '@/components/client';
import { SubscriptionQuota } from '@/components/vpn/SubscriptionQuota';
import { api } from '@/ipc';
import { notifyActionFailed, notifyActionSuccess } from '@/utils/feedback';
import {
  formatDateTimeMinute,
  formatMonthDayTime,
  formatClockMinute,
  formatDate,
  now,
  parseServerTime,
} from '@/utils/dateTime';
import { formatNumber } from '@/utils/number';
import { theme } from 'antd';
import type { SubscriptionSyncError } from '@shared/subscription-sync-error';

type GroupRow = {
  id: string;
  name: string;
  count: number;
  subscription?: SubscriptionConfig;
  customGroup?: NodeGroupConfig;
};

/**
 * 上次同步失败的诊断入口（失败不删节点，节点保留原样）。
 * 行内只放一行红色摘要 + 「详情」入口；完整诊断（服务商提示、响应体）点击弹窗展示，不撑破表格列宽。
 */
function SyncErrorNote({ error, groupName }: { error: SubscriptionSyncError; groupName: string }) {
  const { t } = useTranslation();
  const { token } = theme.useToken();
  const [open, setOpen] = useState(false);
  return (
    <div style={{ minWidth: 0 }} role="status">
      <Stack direction="row" gap="tight" align="center">
        <span
          style={{
            color: token.colorError,
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
            minWidth: 0,
          }}
        >
          {t('vpn.syncFailedAt', { time: formatDateTimeMinute(error.at) })}: {error.message}
        </span>
        <Button
          type="link"
          size="small"
          style={{ padding: 0, flex: 'none' }}
          onClick={() => setOpen(true)}
        >
          {t('vpn.syncDetails')}
        </Button>
      </Stack>
      <Modal
        open={open}
        onCancel={() => setOpen(false)}
        footer={null}
        title={t('vpn.syncFailedTitle', { name: groupName })}
        width={560}
      >
        <Stack direction="column" gap="control">
          <Stack direction="column" gap="tight">
            <Typography.Text type="secondary">
              {t('vpn.syncFailedAt', { time: formatDateTimeMinute(error.at) })}
            </Typography.Text>
            <Typography.Text style={{ color: token.colorError }}>{error.message}</Typography.Text>
            <Typography.Text type="secondary">{t('vpn.syncKeptNodes')}</Typography.Text>
          </Stack>
          {error.upstreamMessage ? (
            <div>
              <Typography.Text type="secondary">{t('vpn.syncUpstreamMessage')}</Typography.Text>
              <div>{error.upstreamMessage}</div>
            </div>
          ) : null}
          {error.bodyPreview ? (
            <div>
              <Typography.Text type="secondary">{t('vpn.syncResponseBody')}</Typography.Text>
              <pre
                style={{
                  margin: '4px 0 0',
                  padding: 8,
                  borderRadius: 6,
                  background: token.colorFillQuaternary,
                  fontSize: 12,
                  whiteSpace: 'pre-wrap',
                  overflowWrap: 'anywhere',
                  maxHeight: 200,
                  overflow: 'auto',
                }}
              >
                {error.bodyPreview}
              </pre>
            </div>
          ) : null}
        </Stack>
      </Modal>
    </div>
  );
}

export function NodeGroupTable({
  servers,
  subscriptions,
  nodeGroups,
  updating,
  refresh,
  edit,
  remove,
  viewNodes,
  reorder,
  reload,
}: {
  servers: ServerConfig[];
  subscriptions: SubscriptionConfig[];
  nodeGroups: NodeGroupConfig[];
  updating: string[];
  refresh: (id: string) => void;
  edit: (subscription: SubscriptionConfig) => void;
  remove: (id: string) => Promise<void>;
  viewNodes: (id: string) => void;
  reorder: (orderedIds: string[]) => Promise<void>;
  reload: () => Promise<void>;
}) {
  const { t } = useTranslation();
  // 手机档(<576px)表格列不可读,切换卡片布局。
  const compact = Grid.useBreakpoint().sm === false;
  const [checking, setChecking] = useState<string[]>([]);
  const [results, setResults] = useState<
    Record<string, { url: string; value: Partial<SubscriptionConnectivity> }>
  >({});
  const [loadError, setLoadError] = useState<unknown>();
  const [pending, setPending] = useState<string[]>([]);
  const [renaming, setRenaming] = useState<NodeGroupConfig>();
  const startedRef = useRef<Record<string, number>>({});
  const busy = useRef(new Set<string>());
  useEffect(() => {
    let disposed = false;
    let eventSeen = false;
    // 只展示「当前网络」一条结果：强制直连探针属于后台同步路径选择，不再对用户展示双结果。
    const apply = (records: Record<string, SubscriptionConnectivity>) => {
      if (disposed) return;
      setLoadError(undefined);
      setPending((old) => {
        const remaining = old.filter((id) => {
          const startedAt = startedRef.current[id];
          const record = records[id];
          return !(
            record &&
            startedAt !== undefined &&
            Date.parse(record.checkedAt) >= startedAt
          );
        });
        return remaining.length === old.length ? old : remaining;
      });
      setResults((old) =>
        Object.fromEntries(
          subscriptions.flatMap((sub) =>
            records[sub.id]
              ? [
                  [
                    sub.id,
                    {
                      url: sub.url,
                      value:
                        startedRef.current[sub.id] &&
                        Date.parse(records[sub.id].checkedAt) < startedRef.current[sub.id] &&
                        old[sub.id]?.url === sub.url
                          ? old[sub.id].value
                          : records[sub.id],
                    },
                  ],
                ]
              : old[sub.id]?.url === sub.url && startedRef.current[sub.id]
                ? [[sub.id, old[sub.id]]]
                : []
          )
        )
      );
    };
    const unsubscribe = api.subscription.onMeasurements((records) => {
      eventSeen = true;
      apply(records);
    });
    const offProgress = api.subscription.onProbeProgress((event) => {
      if (
        disposed ||
        !subscriptions.some((sub) => sub.id === event.subscriptionId && sub.url === event.url)
      )
        return;
      eventSeen = true;
      if (event.startedAt !== undefined) startedRef.current[event.subscriptionId] = event.startedAt;
      // 探针进度只驱动「检测中」态：started（或旧协议的 route 在途帧）才置 pending；
      // 单路径结果/失败帧不代表整轮在途，完成由 measurements 事件确认。
      const active =
        event.startedAt !== undefined || (event.route !== undefined && event.probe === undefined);
      if (active) {
        setPending((old) =>
          old.includes(event.subscriptionId) ? old : [...old, event.subscriptionId]
        );
      }
      if (event.probe)
        setResults((old) => {
          const previous = old[event.subscriptionId];
          const value = previous?.url === event.url ? previous.value : {};
          return {
            ...old,
            [event.subscriptionId]: {
              url: event.url,
              value: event.route
                ? { ...value, [event.route]: event.probe }
                : { ...value, direct: event.probe, current: event.probe },
            },
          };
        });
    });
    void api.subscription
      .measurements()
      .then((records) => {
        if (!eventSeen) apply(records);
      })
      .catch((error) => {
        if (!disposed) setLoadError(error);
      });
    return () => {
      disposed = true;
      unsubscribe();
      offProgress();
    };
  }, [subscriptions]);

  const groups = groupServersBySubscription(servers, subscriptions, {
    includeEmptySubscriptions: true,
    nodeGroups,
  });
  const subscriptionsById = new Map(
    subscriptions.map((subscription) => [subscription.id, subscription])
  );
  const customGroupsById = new Map(nodeGroups.map((group) => [group.id, group]));
  const rows: GroupRow[] = groups.map((group) => ({
    id: group.id,
    name: group.isManual
      ? t('common.vocab.manualNodes')
      : group.isMesh
        ? t('common.vocab.meshNetworking')
        : group.name,
    count: group.servers.length,
    subscription:
      group.isManual || group.isMesh || group.isCustomGroup
        ? undefined
        : subscriptionsById.get(group.id),
    customGroup: group.isCustomGroup ? customGroupsById.get(group.id) : undefined,
  }));
  const check = async (subscription: SubscriptionConfig) => {
    if (busy.current.has(subscription.id)) return;
    busy.current.add(subscription.id);
    setChecking((old) => [...old, subscription.id]);
    setPending((old) => [...old, subscription.id]);
    try {
      const value = await api.subscription.checkConnectivity(subscription.id);
      setResults((old) => ({ ...old, [subscription.id]: { url: subscription.url, value } }));
      notifyActionSuccess('checkConnectivity');
    } catch (error) {
      notifyActionFailed('checkConnectivity', error);
    } finally {
      setPending((old) => old.filter((id) => id !== subscription.id));
      busy.current.delete(subscription.id);
      setChecking((old) => old.filter((id) => id !== subscription.id));
    }
  };
  // 删除自定义组：组内节点不删（主进程清除 groupId 回落自建桶），文案在 Popconfirm 已明确。
  const deleteGroup = async (group: NodeGroupConfig) => {
    try {
      await api.nodeGroup.delete(group.id);
      await reload();
      notifyActionSuccess('delete');
    } catch (error) {
      notifyActionFailed('delete', error);
    }
  };
  // 连通性语义纠偏:链路探测只证明服务器 HTTP 可达——订阅 2 类故障(流量用尽返回 200 空数据)
  // 会显示「可访问 · HTTP 200」误导用户以为一切正常。叠加同步状态:链路通但最近同步失败 → 警告口径。
  const probeText = (probe: SubscriptionLinkProbe | undefined, syncFailed: boolean) => {
    if (!probe) return t('vpn.untested');
    if (probe.status === 'reachable')
      return syncFailed
        ? t('vpn.linkReachableSyncFailed', { status: probe.httpStatus })
        : t('vpn.linkReachable', { status: probe.httpStatus });
    if (probe.status === 'http-error') return t('vpn.linkHttpError', { status: probe.httpStatus });
    if (probe.status === 'timeout') return t('errors.connectionTimeout');
    if (probe.status === 'unavailable') return t('common.vocab.directRouteUnavailable');
    return t('vpn.networkFailure');
  };
  // 行渲染单元提取:桌面表格列与手机卡片共用同一份,避免两套逻辑漂移。
  const renderNameMeta = (row: GroupRow) => (
    <Stack direction="column" gap="control">
      <AtomicValue text={row.name} />
      {row.subscription?.lastSyncError ? (
        <SyncErrorNote error={row.subscription.lastSyncError} groupName={row.name} />
      ) : null}
      {row.subscription?.lastUpdated ? (
        <span>
          {t('common.actions.update')}:{' '}
          {parseServerTime(row.subscription.lastUpdated).isSame(now(), 'day')
            ? formatClockMinute(row.subscription.lastUpdated)
            : formatMonthDayTime(row.subscription.lastUpdated)}
        </span>
      ) : null}
      {row.subscription?.userInfo?.expire ? (
        <span>
          {t('vpn.expiry')}: {formatDate(row.subscription.userInfo.expire * 1000)}
        </span>
      ) : null}
    </Stack>
  );
  const renderQuota = (row: GroupRow) =>
    row.subscription ? (
      <Stack direction="column" gap="control">
        <SubscriptionQuota info={row.subscription.userInfo} />
        {row.subscription.userInfo?.balance !== undefined ? (
          <span>
            {t('common.vocab.balance')}: {formatNumber(row.subscription.userInfo.balance)}{' '}
            {row.subscription.userInfo.currency}
          </span>
        ) : null}
        {!row.subscription.userInfo ? t('vpn.quotaNotProvided') : null}
      </Stack>
    ) : (
      <span className="vpn-group-not-applicable">{t('vpn.notApplicable')}</span>
    );
  const renderConnectivity = (row: GroupRow) => {
    if (!row.subscription)
      return <span className="vpn-group-not-applicable">{t('vpn.notApplicable')}</span>;
    const result = results[row.id];
    const value = result?.url === row.subscription.url ? result.value : undefined;
    // 同步语义是直连先行、代理兜底:任一路径可达即订阅可用。
    // 双路径合并为一项指标取最优结果,分路径明细挂 tooltip,不再并列两套检测。
    const rank: Record<string, number> = {
      reachable: 0,
      'http-error': 1,
      timeout: 2,
      failed: 3,
      unavailable: 4,
    };
    const direct = value?.direct;
    const current = value?.current;
    const merged =
      direct && current
        ? (rank[direct.status] ?? 5) <= (rank[current.status] ?? 5)
          ? direct
          : current
        : (direct ?? current);
    const detail = value
      ? [
          `${t('common.vocab.direct')}: ${probeText(direct, false)}`,
          `${t('common.vocab.current')}: ${probeText(current, false)}`,
        ].join('\n')
      : undefined;
    return (
      <Stack direction="column" gap="tight">
        <AtomicValue
          title={detail}
          text={
            pending.includes(row.id) || checking.includes(row.id)
              ? t('vpn.availability.checking')
              : probeText(merged, !!row.subscription.lastSyncError)
          }
        />
        {value?.checkedAt ? <span>{formatDateTimeMinute(value.checkedAt)}</span> : null}
      </Stack>
    );
  };
  const renderActions = (row: GroupRow) =>
    row.subscription ? (
      <ResponsiveActions>
        <Button size="small" icon={<EyeOutlined aria-hidden />} onClick={() => viewNodes(row.id)}>
          {t('common.actions.view')}
        </Button>
        <IconButton
          size="small"
          icon={<LinkOutlined aria-hidden />}
          label={t('vpn.linkCheck')}
          loading={checking.includes(row.id)}
          onClick={() => void check(row.subscription!)}
        />
        <IconButton
          size="small"
          icon={<SyncOutlined aria-hidden />}
          label={t('common.actions.sync')}
          loading={updating.includes(row.id)}
          onClick={() => refresh(row.id)}
        />
        <IconButton
          size="small"
          icon={<EditOutlined aria-hidden />}
          label={t('common.actions.edit')}
          onClick={() => edit(row.subscription!)}
        />
        <Popconfirm
          title={t('common.confirm.execute')}
          description={t('vpn.deleteGroupImpact', { name: row.name, count: row.count })}
          onConfirm={() => remove(row.id)}
        >
          <IconButton
            size="small"
            icon={<DeleteOutlined aria-hidden />}
            label={t('common.actions.delete')}
            color="danger"
          />
        </Popconfirm>
      </ResponsiveActions>
    ) : row.customGroup ? (
      <ResponsiveActions>
        <Button size="small" icon={<EyeOutlined aria-hidden />} onClick={() => viewNodes(row.id)}>
          {t('common.actions.view')}
        </Button>
        <IconButton
          size="small"
          icon={<EditOutlined aria-hidden />}
          label={t('common.actions.edit')}
          onClick={() => setRenaming(row.customGroup!)}
        />
        <Popconfirm
          title={t('common.confirm.execute')}
          description={t('vpn.deleteCustomGroupImpact', {
            name: row.name,
            count: row.count,
          })}
          onConfirm={() => void deleteGroup(row.customGroup!)}
        >
          <IconButton
            size="small"
            icon={<DeleteOutlined aria-hidden />}
            label={t('common.actions.delete')}
            color="danger"
          />
        </Popconfirm>
      </ResponsiveActions>
    ) : (
      <ResponsiveActions>
        <Button size="small" icon={<EyeOutlined aria-hidden />} onClick={() => viewNodes(row.id)}>
          {t('common.actions.view')}
        </Button>
      </ResponsiveActions>
    );
  // 手机档上下移动重排:与拖动同一语义,在可排序行(订阅/自定义组)子序列内移动一位。
  const movableRow = (row: GroupRow) => row.subscription || row.customGroup;
  const moveRow = async (row: GroupRow, direction: -1 | 1) => {
    const ids = rows.filter(movableRow).map((item) => item.id);
    const index = ids.indexOf(row.id);
    const target = index + direction;
    if (index < 0 || target < 0 || target >= ids.length) return;
    ids.splice(target, 0, ids.splice(index, 1)[0]);
    await reorder(ids);
  };

  return (
    <Stack direction="column" gap="block">
      {loadError ? (
        <QueryErrorAlert
          error={loadError}
          errorTitle={t('errors.configNotLoaded')}
          retryLabel={t('common.actions.retry')}
          onRetry={() =>
            void api.subscription
              .measurements()
              .then((records) => {
                setLoadError(undefined);
                setResults(
                  Object.fromEntries(
                    subscriptions.flatMap((sub) =>
                      records[sub.id] ? [[sub.id, { url: sub.url, value: records[sub.id] }]] : []
                    )
                  )
                );
              })
              .catch(setLoadError)
          }
        />
      ) : null}
      {compact ? (
        // 手机档:860px 表格塞进 ~390px 视口只剩操作列,整体不可读。
        // 卡片化纵向展示同一批渲染单元;拖动排序替换为上下移动按钮(触摸设备无 HTML5 拖拽)。
        <div className="vpn-group-cards">
          {rows.map((row) => {
            const movable = movableRow(row);
            const movableIds = rows.filter(movableRow).map((item) => item.id);
            const position = movable ? movableIds.indexOf(row.id) : -1;
            return (
              <div key={row.id} className="vpn-group-card">
                <div className="vpn-group-card__head">
                  {renderNameMeta(row)}
                  <span className="vpn-group-card__count">
                    {t('common.vocab.nodes')}: {formatNumber(row.count)}
                  </span>
                </div>
                {row.subscription ? (
                  <div className="vpn-group-card__row">
                    <span className="vpn-group-card__label">{t('vpn.groupQuota')}</span>
                    <div className="vpn-group-card__value">{renderQuota(row)}</div>
                  </div>
                ) : null}
                {row.subscription ? (
                  <div className="vpn-group-card__row">
                    <span className="vpn-group-card__label">{t('common.vocab.connectivity')}</span>
                    <div className="vpn-group-card__value">{renderConnectivity(row)}</div>
                  </div>
                ) : null}
                <div className="vpn-group-card__actions">
                  {movable ? (
                    <span className="vpn-group-card__reorder">
                      <IconButton
                        size="small"
                        icon={<ArrowUpOutlined aria-hidden />}
                        label={t('common.actions.moveUp')}
                        disabled={position <= 0}
                        onClick={() => void moveRow(row, -1)}
                      />
                      <IconButton
                        size="small"
                        icon={<ArrowDownOutlined aria-hidden />}
                        label={t('common.actions.moveDown')}
                        disabled={position < 0 || position >= movableIds.length - 1}
                        onClick={() => void moveRow(row, 1)}
                      />
                    </span>
                  ) : null}
                  {renderActions(row)}
                </div>
              </div>
            );
          })}
        </div>
      ) : (
        <TablePanel>
          <Table<GroupRow>
            rowKey="id"
            dataSource={rows}
            order="given"
            pagination={buildTablePagination()}
            sortable={{
              handleLabel: t('vpn.groupReorder'),
              canMove: (row) => !!(row.subscription || row.customGroup),
              onMove: async (_record, from, to) => {
                // 拖动重排分组顺序（自定义组与订阅行可混排）。from/to 是表格全局行索引（含自建/组网行）——
                // 起点或目标不是可排序行（自建/组网桶固定在前）→ 忽略；否则在可排序 id 子序列内移动，
                // 以完整混合 id 序列提交（主进程按类型拆分重排 nodeGroups 与 subscriptions 两个数组）。
                const movable = (row: GroupRow) => row.subscription || row.customGroup;
                const fromRow = rows[from];
                const toRow = rows[to];
                if (!fromRow || !toRow || !movable(fromRow) || !movable(toRow)) return;
                const ids = rows.filter(movable).map((row) => row.id);
                const fromIndex = ids.indexOf(fromRow.id);
                const toIndex = ids.indexOf(toRow.id);
                if (fromIndex < 0 || toIndex < 0 || fromIndex === toIndex) return;
                ids.splice(toIndex, 0, ids.splice(fromIndex, 1)[0]);
                await reorder(ids);
              },
            }}
            columns={[
              {
                title: t('common.vocab.name'),
                key: 'name',
                render: (_, row) => renderNameMeta(row),
              },
              {
                title: t('common.vocab.nodes'),
                key: 'count',
                width: columnWidth.id,
                render: (_, row) => <AtomicValue text={formatNumber(row.count)} />,
              },
              {
                title: t('vpn.groupQuota'),
                key: 'quota',
                width: 220,
                render: (_, row) => renderQuota(row),
              },
              {
                title: t('common.vocab.connectivity'),
                key: 'connectivity',
                width: 180,
                render: (_, row) => renderConnectivity(row),
              },
              {
                title: t('common.vocab.operations'),
                key: 'action',
                width: 240,
                render: (_, row) => renderActions(row),
              },
            ]}
          />
        </TablePanel>
      )}
      <NodeGroupNameModal
        key={renaming?.id ?? 'closed'}
        open={!!renaming}
        title={t('vpn.renameNodeGroup')}
        initialName={renaming?.name ?? ''}
        onCancel={() => setRenaming(undefined)}
        onSubmit={async (name) => {
          if (!renaming) return;
          try {
            await api.nodeGroup.rename(renaming.id, name);
            await reload();
            notifyActionSuccess('save');
            setRenaming(undefined);
          } catch (error) {
            notifyActionFailed('save', error);
          }
        }}
      />
    </Stack>
  );
}

/** 自定义节点组名称弹窗（新建/重命名共用）：单字段就地编辑，重名/空名由主进程拒绝并走通知。 */
export function NodeGroupNameModal({
  open,
  title,
  initialName,
  onCancel,
  onSubmit,
}: {
  open: boolean;
  title: string;
  initialName?: string;
  onCancel: () => void;
  onSubmit: (name: string) => Promise<void>;
}) {
  const { t } = useTranslation();
  const [form] = Form.useForm<{ name: string }>();
  return (
    <Modal
      open={open}
      title={title}
      okText={t('common.actions.save')}
      cancelText={t('common.actions.cancel')}
      onCancel={onCancel}
      onOk={() => form.submit()}
      destroyOnHidden
    >
      <Form
        form={form}
        initialValues={{ name: initialName ?? '' }}
        onFinish={async (values) => {
          await onSubmit(values.name.trim());
        }}
      >
        <Form.Item
          label={t('vpn.nodeGroupName')}
          name="name"
          rules={[{ required: true, whitespace: true }]}
        >
          <Input allowClear autoFocus />
        </Form.Item>
      </Form>
    </Modal>
  );
}
