import { nodeAvailabilityLabel } from '@/components/vpn/nodeAvailabilityLabel';
import { RegionIcon } from '@/components/vpn/NodeRegionIcon';
import { NODE_PROTOCOLS } from '@shared/protocol-catalog';
import { nodeRegionCode } from '@shared/node-identity';
import { countryCodeFromText } from '@shared/country';
import { cachedNodeAvailability } from '@/components/vpn/cachedNodeAvailability';
import { useShallow } from 'zustand/react/shallow';
import { useMeasurementClock } from '@/components/vpn/useMeasurementClock';
import { NodeGroupNameModal, NodeGroupTable } from './NodeGroupTable';
import './NodesPage.css';
import {
  PlusOutlined,
  DownOutlined,
  CloudDownloadOutlined,
  ThunderboltOutlined,
  SettingOutlined,
  FilterOutlined,
} from '@ant-design/icons';
import { Button, Drawer, Dropdown, Form, Grid, Select } from 'antd';
import { useMemo, useState } from 'react';
import { regionDisplayName } from '@/components/vpn/nodeDisplayCache';
import { useLocation, useNavigate, useSearchParams } from 'react-router';
import { useTranslation } from 'react-i18next';
import {
  AppPage,
  PageStack,
  SearchInput,
  ResponsiveActions,
  QueryForm,
  FilterSelect,
} from '@/components/client';
import { ConfigBoundary } from '@/components/vpn/ConfigBoundary';
import { useAppStore } from '@/store/app-store';
import { api } from '@/ipc';
import { notifyActionFailed, notifyActionSuccess } from '@/utils/feedback';
import { groupServersBySubscription } from '@shared/server-grouping';
import { isEndpointProtocol, meshNodeCarriesFullTunnel } from '@shared/endpoint-routes';
import type { NodeGroupConfig, ServerConfig, SubscriptionConfig } from '@shared/types';
import { now } from '@/utils/dateTime';
import { NodeConnectionControls, NodeRoutingControl } from './NodeConnectionControls';
import { useNodes } from './useNodes';
import { NodeList } from './NodeList';
import { compareText } from '@/utils/collation';
import { NodeEditor } from './NodeEditor';
import { SubscriptionEditor } from './SubscriptionEditor';
import { ImportEditor } from './ImportEditor';
const EMPTY_SERVERS: ServerConfig[] = [];
const EMPTY_SUBSCRIPTIONS: SubscriptionConfig[] = [];
const EMPTY_NODE_GROUPS: NodeGroupConfig[] = [];
export default function NodesPage() {
  const availabilityContext = useAppStore(
    useShallow((s) => ({
      config: s.config,
      latencyMap: s.latencyMap,
      latencyTestedAt: s.latencyTestedAt,
      pendingChanges: s.pendingChanges,
      tailscaleLoginStates: s.tailscaleLoginStates,
      running: !!s.connectionStatus?.proxyCore.running,
      blocked: s.ipInfo?.proxyBlocked,
      probeDetails: s.probeDetails,
    }))
  );
  const { config, latencyMap: latencies } = availabilityContext;
  const { t, i18n } = useTranslation();
  const time = useMeasurementClock();
  const details = useAppStore((s) => s.probeDetails);
  const [params, setParams] = useSearchParams();
  const [editor, setEditor] = useState<'node' | 'subscription' | 'import' | undefined>(
    params.get('add') ? 'import' : undefined
  );
  const [node, setNode] = useState<ServerConfig>();
  const [groupCreating, setGroupCreating] = useState(false);
  const [subscription, setSubscription] = useState<SubscriptionConfig>();
  const [group, setGroup] = useState<string[]>(params.get('source') ? [params.get('source')!] : []);
  const [search, setSearch] = useState('');
  const [sort, setSort] = useState('original');
  const [protocol, setProtocol] = useState<string[]>([]);
  const [region, setRegion] = useState<string[]>([]);
  const [availability, setAvailability] = useState<string[]>([]);
  // 手机档(<576px)启用紧凑筛选布局;760px 窄桌面仍走完整查询条。
  const compact = Grid.useBreakpoint().sm === false;
  const [filterOpen, setFilterOpen] = useState(false);
  const actions = useNodes();
  const servers = config?.servers ?? EMPTY_SERVERS;
  const subscriptions = config?.subscriptions ?? EMPTY_SUBSCRIPTIONS;
  const nodeGroups = config?.nodeGroups ?? EMPTY_NODE_GROUPS;
  const groups = useMemo(
    () =>
      groupServersBySubscription(servers, subscriptions, {
        includeEmptySubscriptions: true,
        nodeGroups,
      }),
    [servers, subscriptions, nodeGroups]
  );
  const source = group;
  // 无来源筛选时也按分组顺序排列(自建 → 自定义组 → 组网 → 各订阅),保证卡片网格按组连续、不跨列混杂;
  // 勿回退为 config.servers 存储顺序(2026-12 曾回归:订阅顺序与组顺序相反)。
  const sourceNodes = group.length
    ? groups.filter((item) => group.includes(item.id)).flatMap((item) => item.servers)
    : groups.flatMap((item) => item.servers);
  const sourceOptions = useMemo(
    () => [
      ...groups.map((item) => ({
        value: item.id,
        label: item.isManual
          ? t('common.vocab.manualNodes')
          : item.isMesh
            ? t('common.vocab.meshNetworking')
            : item.name,
      })),
    ],
    [groups, t]
  );
  const ordered = useMemo(() => {
    const query = search.toLowerCase();
    const filtered = sourceNodes.filter(
      (n) =>
        `${n.name} ${n.address} ${n.protocol}`.toLowerCase().includes(query) &&
        (!protocol.length || protocol.includes(n.protocol)) &&
        (!region.length || region.includes(nodeRegionCode(details[n.id]) ?? countryCodeFromText(n.name) ?? 'unknown')) &&
        (!availability.length ||
          availability.includes(cachedNodeAvailability(availabilityContext, n.id, time)))
    );
    if (sort === 'original') return filtered;
    return filtered.sort((a, b) =>
      sort === 'name'
        ? compareText(a.name, b.name)
        : (latencies[a.id] >= 0 ? latencies[a.id] : Infinity) -
            (latencies[b.id] >= 0 ? latencies[b.id] : Infinity) || compareText(a.name, b.name)
    );
  }, [
    sourceNodes,
    search,
    protocol,
    region,
    availability,
    sort,
    details,
    latencies,
    availabilityContext,
    time,
  ]);
  const location = useLocation();
  const navigate = useNavigate();
  const managing = location.pathname === '/nodes/groups';
  const manage = (open: boolean) => navigate(open ? '/nodes/groups' : '/nodes');

  const protocolOptions = useMemo(
    () =>
      NODE_PROTOCOLS.map((value) => ({
        value,
        label:
          value === 'enterprise'
            ? t('vpn.enterprise.title')
            : value === 'custom'
              ? t('common.vocab.customProtocol')
              : value.toUpperCase(),
      })),
    [t]
  );
  const regionOptions = useMemo(
    () =>
      [...new Set(servers.map((n) => nodeRegionCode(details[n.id]) ?? countryCodeFromText(n.name) ?? 'unknown'))].map((value) => {
        const name =
          value === 'unknown'
            ? t('common.vocab.unidentified')
            : (regionDisplayName(i18n.language, value) ?? value);
        return {
          value,
          searchText: name,
          label: (
            <span className="vpn-region-option">
              <RegionIcon code={value === 'unknown' ? undefined : value} name={name} />
              <span>{name}</span>
            </span>
          ),
        };
      }),
    [servers, details, i18n.language, t]
  );
  const close = () => {
    setEditor(undefined);
    params.delete('add');
    setParams(params, { replace: true });
  };
  const select = async (n: ServerConfig) => {
    // 不承载全隧道的组网节点不可选为出口（内网段流量经 force-route 自动进入，无需选择）——
    // 首页下拉本就不列出它，此处拦截保持三处选择面同一口径，防「选中后上网变直连」陷阱态。
    if (isEndpointProtocol(n.protocol) && !meshNodeCarriesFullTunnel(n)) {
      notifyActionFailed('use', new Error(t('vpn.meshNotExitNode')));
      return;
    }
    try {
      await api.server.switch(n.id);
      await actions.reload();
      notifyActionSuccess('use', n.name);
    } catch (e) {
      notifyActionFailed('use', e);
    }
  };
  const clone = async (n: ServerConfig) => {
    try {
      const stamp = now().toISOString();
      const clone = {
        ...structuredClone(n),
        name: t('common.actionObjectTemplates.clone', { object: n.name }),
        id: crypto.randomUUID(),
        subscriptionId: undefined,
        createdAt: stamp,
        updatedAt: stamp,
      };
      await api.server.add(clone);
      await actions.reload();
      notifyActionSuccess('clone');
    } catch (e) {
      notifyActionFailed('clone', e);
    }
  };
  const addMenu = {
    items: [
      // 统一智能入口:粘贴订阅链接或节点分享链接自动识别,用户无需区分概念。
      // 订阅与自建节点的数据模型差异(同步组 vs 静态单节点)由解析与来源组自然表达,不在添加入口暴露。
      { key: 'import', label: t('vpn.addSmart'), icon: <CloudDownloadOutlined aria-hidden /> },
      { key: 'node', label: t('common.vocab.addNode'), icon: <PlusOutlined aria-hidden /> },
      { key: 'group', label: t('vpn.addNodeGroup'), icon: <PlusOutlined aria-hidden /> },
    ],
    onClick: ({ key }: { key: string }) => {
      setNode(undefined);
      setSubscription(undefined);
      if (key === 'group') {
        setGroupCreating(true);
        return;
      }
      setEditor(key as 'subscription' | 'node' | 'import');
    },
  };
  if (managing)
    return (
      <AppPage
        showBreadcrumb={false}
        onBack={() => manage(false)}
        extra={
          <Dropdown trigger={['click']} menu={addMenu}>
            <Button icon={<PlusOutlined aria-hidden />} type="primary">
              {t('common.actions.add')}
              <DownOutlined aria-hidden />
            </Button>
          </Dropdown>
        }
      >
        <ConfigBoundary>
          <PageStack>
            <NodeGroupTable
              servers={servers}
              subscriptions={subscriptions}
              nodeGroups={nodeGroups}
              reload={actions.reload}
              updating={actions.updating}
              refresh={(id) => void actions.refreshSubscription(id)}
              reorder={async (ids) => {
                try {
                  await api.subscription.reorder(ids);
                  await actions.reload();
                  notifyActionSuccess('save');
                } catch (error) {
                  notifyActionFailed('save', error);
                }
              }}
              edit={(sub) => {
                setSubscription(sub);
                setEditor('subscription');
              }}
              remove={actions.removeSubscription}
              viewNodes={(id) => {
                setGroup([id]);
                navigate(`/nodes?source=${encodeURIComponent(id)}`);
              }}
            />
            {editor === 'node' ? <NodeEditor node={node} onClose={close} /> : null}
            {editor === 'subscription' ? (
              <SubscriptionEditor
                subscription={subscription}
                onClose={close}
                save={actions.saveSubscription}
              />
            ) : null}
            {editor === 'import' ? <ImportEditor onClose={close} /> : null}
            <NodeGroupNameModal
              open={groupCreating}
              title={t('vpn.addNodeGroup')}
              onCancel={() => setGroupCreating(false)}
              onSubmit={async (name) => {
                try {
                  await api.nodeGroup.add(name);
                  await actions.reload();
                  notifyActionSuccess('save');
                  setGroupCreating(false);
                } catch (error) {
                  notifyActionFailed('save', error);
                }
              }}
            />
          </PageStack>
        </ConfigBoundary>
      </AppPage>
    );
  return (
    <AppPage
      scrollMode="contained"
      className="vpn-nodes-page"
      showBreadcrumb={false}
      extra={
        <ResponsiveActions>
          <Button
            icon={<SettingOutlined aria-hidden />}
            type="primary"
            onClick={() => manage(true)}
          >
            {t('common.actions.manage')}
          </Button>
          <Button
            icon={<ThunderboltOutlined aria-hidden />}
            title={t('vpn.nodeDetectionHint')}
            loading={actions.testing.length > 0}
            onClick={() => void actions.test(servers, true)}
          >
            {t('vpn.testAll')}
          </Button>
        </ResponsiveActions>
      }
    >
      <ConfigBoundary>
        <PageStack className="vpn-nodes-page__stack" gap="control">
          <NodeConnectionControls
            onAdd={() => {
              setNode(undefined);
              setSubscription(undefined);
              setEditor('import');
            }}
          />
          {(() => {
            const routingItem = (
              <Form.Item
                key="routing"
                label={t('common.vocab.routing')}
                data-query-control="operation"
              >
                <NodeRoutingControl />
              </Form.Item>
            );
            const sourceItem = (
              <Form.Item
                key="source"
                label={t('common.vocab.source')}
                data-filter-field="node.subscriptionId"
              >
                <FilterSelect
                  kind="enum"
                  aria-label={t('common.vocab.source')}
                  value={source}
                  onChange={setGroup}
                  options={sourceOptions}
                />
              </Form.Item>
            );
            const searchItem = (
              <Form.Item
                key="search"
                label={t('common.vocab.search')}
                data-filter-purpose="keyword"
              >
                <SearchInput
                  aria-label={t('common.vocab.search')}
                  allowClear
                  hint={t('vpn.searchHint')}
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                />
              </Form.Item>
            );
            const protocolItem = (
              <Form.Item
                key="protocol"
                label={t('common.vocab.protocol')}
                data-filter-field="node.protocol"
              >
                <FilterSelect
                  kind="enum"
                  aria-label={t('common.vocab.protocol')}
                  value={protocol}
                  onChange={setProtocol}
                  options={protocolOptions}
                />
              </Form.Item>
            );
            const regionItem = (
              <Form.Item
                key="region"
                label={t('common.vocab.region')}
                data-filter-field="node.region"
              >
                <FilterSelect
                  kind="enum"
                  aria-label={t('common.vocab.region')}
                  popupMatchSelectWidth={false}
                  value={region}
                  onChange={setRegion}
                  options={regionOptions}
                />
              </Form.Item>
            );
            const statusItem = (
              <Form.Item
                key="status"
                label={t('common.vocab.status')}
                data-filter-field="node.availability"
              >
                <FilterSelect
                  kind="enum"
                  aria-label={t('common.vocab.status')}
                  value={availability}
                  onChange={setAvailability}
                  options={(['available', 'failed', 'stale', 'untested', 'unknown'] as const).map(
                    (value) => ({ value, label: nodeAvailabilityLabel(value, t) })
                  )}
                />
              </Form.Item>
            );
            const sortItem = (
              <Form.Item key="sort" label={t('common.vocab.sort')} data-query-control="ordering">
                <Select
                  className="vpn-node-filter"
                  aria-label={t('common.vocab.sort')}
                  allowClear={false}
                  value={sort}
                  onChange={setSort}
                  options={[
                    { value: 'original', label: t('vpn.originalOrder') },
                    { value: 'name', label: t('common.vocab.name') },
                    { value: 'latency', label: t('vpn.proxyLatency') },
                  ]}
                />
              </Form.Item>
            );
            if (!compact)
              return (
                <QueryForm mode="local" aria-label={t('common.vocab.search')}>
                  {routingItem}
                  {sourceItem}
                  {searchItem}
                  {protocolItem}
                  {regionItem}
                  {statusItem}
                  {sortItem}
                </QueryForm>
              );
            // 手机档(<576px):7 个竖排筛选会占满首屏、把节点列表挤出视口且 contained 页面不可滚动。
            // 分流与搜索是高频操作保持可见;枚举筛选收进筛选抽屉(操作入口,非内容折叠),激活计数挂在按钮上。
            const activeFilters =
              source.length + protocol.length + region.length + availability.length;
            return (
              <>
                <div className="vpn-nodes-mobilebar">
                  {routingItem}
                  <div className="vpn-nodes-mobilebar__search">
                    <SearchInput
                      aria-label={t('common.vocab.search')}
                      allowClear
                      hint={t('vpn.searchHint')}
                      value={search}
                      onChange={(e) => setSearch(e.target.value)}
                    />
                  </div>
                  <Button icon={<FilterOutlined aria-hidden />} onClick={() => setFilterOpen(true)}>
                    {t('common.vocab.filter')}
                    {activeFilters > 0 ? ` (${activeFilters})` : ''}
                  </Button>
                </div>
                <Drawer
                  open={filterOpen}
                  onClose={() => setFilterOpen(false)}
                  placement="right"
                  size={300}
                  title={t('common.vocab.filter')}
                >
                  <Form layout="vertical">
                    {sourceItem}
                    {protocolItem}
                    {regionItem}
                    {statusItem}
                    {sortItem}
                  </Form>
                </Drawer>
              </>
            );
          })()}

          <div
            className="vpn-nodes-page__list"
            tabIndex={0}
            role="region"
            aria-label={t('vpn.nodeList')}
          >
            <NodeList
              nodes={ordered}
              compact={compact}
              suppressGroup={source.length === 1}
              selected={config?.selectedServerId ?? null}
              testing={actions.testing}
              select={select}
              edit={(n) => {
                setNode(n);
                setEditor('node');
              }}
              remove={actions.removeNode}
              test={actions.test}
              clone={clone}
            />
          </div>
          {editor === 'node' ? <NodeEditor node={node} onClose={close} /> : null}
          {editor === 'subscription' ? (
            <SubscriptionEditor
              subscription={subscription}
              onClose={close}
              save={actions.saveSubscription}
            />
          ) : null}
          {editor === 'import' ? <ImportEditor onClose={close} /> : null}
        </PageStack>
      </ConfigBoundary>
    </AppPage>
  );
}
