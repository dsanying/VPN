import { Button, Cascader, Drawer, Grid, Input } from 'antd';
import { DownOutlined, SearchOutlined } from '@ant-design/icons';
import { NodeAvailability } from './NodeAvailability';
import { Stack } from '@/components/client';
import { NodeIdentity } from './NodeIdentity';
import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { groupServersBySubscription } from '@shared/server-grouping';
import type { NodeGroupConfig, ServerConfig, SubscriptionConfig } from '@shared/types';
import './ServerSelect.css';

type ServerSelectProps = {
  servers: ServerConfig[];
  subscriptions?: SubscriptionConfig[];
  nodeGroups?: NodeGroupConfig[];
  value?: string | null;
  onChange?: (id: string | undefined) => void;
  disabled?: boolean;
  'aria-label'?: string;
};

/** 展示分组路径，配置仍保存节点 ID；父组不能作为目标节点提交。 */
export function ServerSelect({
  servers,
  subscriptions,
  nodeGroups,
  value,
  onChange,
  disabled,
  'aria-label': label,
}: ServerSelectProps) {
  const { t } = useTranslation();
  // 手机档(<576px)不用级联弹层：多列弹层在窄屏必然溢出视口（第二列被裁切），
  // 且触屏没有 hover 展开提示。改用底部抽屉 + 搜索 + 分组列表。
  const compact = Grid.useBreakpoint().sm === false;
  const [pickerOpen, setPickerOpen] = useState(false);
  const [query, setQuery] = useState('');
  const options = useMemo(
    () =>
      groupServersBySubscription(servers, subscriptions, { nodeGroups }).map((group) => ({
        value: group.isManual
          ? 'manual'
          : group.isMesh
            ? 'mesh'
            : group.isCustomGroup
              ? `group:${group.id}`
              : `subscription:${group.id}`,
        label: group.isManual
          ? t('common.vocab.manualNodes')
          : group.isMesh
            ? t('common.vocab.meshNetworking')
            : group.name,
        children: group.servers.map((server) => ({ value: server.id, label: server.name })),
      })),
    [servers, subscriptions, nodeGroups, t]
  );
  const group = options.find((option) => option.children.some((server) => server.value === value));
  const groupValue = group?.value;
  // rc-cascader uses the selected path's identity to reset its active column and scroll.
  // Keep it stable during unrelated config/status refreshes, even if callers filter servers again.
  const selectedPath = useMemo(
    () => (groupValue && value ? [groupValue, value] : undefined),
    [groupValue, value]
  );
  if (compact) {
    const selectedNode = value ? options.flatMap((option) => option.children).find((node) => node.value === value) : undefined;
    const selectedGroup = selectedNode
      ? options.find((option) => option.children.some((node) => node.value === value))
      : undefined;
    const needle = query.trim().toLocaleLowerCase();
    const visible = options
      .map((option) => ({
        ...option,
        children: needle
          ? option.children.filter((node) => String(node.label).toLocaleLowerCase().includes(needle))
          : option.children,
      }))
      .filter((option) => option.children.length > 0);
    const close = () => {
      setPickerOpen(false);
      setQuery('');
    };
    return (
      <>
        {/* 表单字段触发器（不是动作按钮）：用原生 button + combobox 语义，
            避免动作按钮必须带图标的设计约束，同时保留键盘可达性。 */}
        <button
          type="button"
          className="vpn-server-select__trigger"
          disabled={disabled}
          aria-label={label}
          aria-haspopup="dialog"
          aria-expanded={pickerOpen}
          onClick={() => setPickerOpen(true)}
        >
          {selectedNode ? (
            <Stack direction="row" gap="control" align="center">
              <NodeIdentity
                nodeId={String(selectedNode.value)}
                name={String(selectedNode.label)}
                groupName={String(selectedGroup?.label ?? '')}
              />
              <NodeAvailability nodeId={String(selectedNode.value)} />
            </Stack>
          ) : (
            <span className="vpn-server-select__placeholder">{t('vpn.selectNode')}</span>
          )}
          <DownOutlined aria-hidden className="vpn-server-select__arrow" />
        </button>
        <Drawer
          open={pickerOpen}
          onClose={close}
          placement="bottom"
          size="78%"
          title={label ?? t('vpn.selectNode')}
          className="vpn-server-select__drawer"
        >
          <Input
            allowClear
            prefix={<SearchOutlined aria-hidden />}
            aria-label={t('vpn.searchHint')}
            value={query}
            onChange={(event) => setQuery(event.target.value)}
          />
          {value ? (
            <Button
              type="text"
              className="vpn-server-select__clear"
              onClick={() => {
                onChange?.(undefined);
                close();
              }}
            >
              {t('common.actions.clear')}
            </Button>
          ) : null}
          <div className="vpn-server-select__groups">
            {visible.length ? (
              visible.map((option) => (
                <section key={option.value} className="vpn-server-select__group">
                  <h4 className="vpn-server-select__group-title">{String(option.label)}</h4>
                  {option.children.map((node) => (
                    <button
                      key={node.value}
                      type="button"
                      className="vpn-server-select__option"
                      data-selected={node.value === value}
                      aria-pressed={node.value === value}
                      onClick={() => {
                        onChange?.(String(node.value));
                        close();
                      }}
                    >
                      <NodeIdentity
                        nodeId={String(node.value)}
                        name={String(node.label)}
                        groupName=""
                      />
                      <NodeAvailability nodeId={String(node.value)} />
                    </button>
                  ))}
                </section>
              ))
            ) : (
              <p className="vpn-server-select__empty">{t('vpn.noMatchingNodes')}</p>
            )}
          </div>
        </Drawer>
      </>
    );
  }
  return (
    <Cascader
      aria-label={label}
      disabled={disabled}
      allowClear
      options={options}
      value={selectedPath}
      expandTrigger="click"
      displayRender={(labels, selected) =>
        selected?.length === 2 ? (
          <Stack direction="row" gap="control" align="center">
            <NodeIdentity
              nodeId={String(selected[1].value)}
              name={String(labels[1])}
              groupName={String(labels[0])}
            />
            <NodeAvailability nodeId={String(selected[1].value)} />
          </Stack>
        ) : (
          labels.join(' / ')
        )
      }
      optionRender={(option) =>
        option.children || typeof option.label !== 'string' ? (
          option.label
        ) : (
          <Stack direction="row" gap="control" align="center">
            <NodeIdentity
              nodeId={String(option.value)}
              name={option.label}
              groupName={
                options.find((group) => group.children.some((node) => node.value === option.value))
                  ?.label
              }
            />
            <NodeAvailability nodeId={String(option.value)} />
          </Stack>
        )
      }
      styles={{ popup: { list: { overscrollBehavior: 'contain' } } }}
      showSearch={{
        limit: Math.max(1, servers.length),
        render: (_input, path) => (
          <Stack direction="row" gap="control" align="center">
            <NodeIdentity
              nodeId={String(path[path.length - 1].value)}
              name={String(path[path.length - 1].label)}
              groupName={String(path[0].label)}
            />
            <NodeAvailability nodeId={String(path[path.length - 1].value)} />
          </Stack>
        ),
        filter: (input, path) =>
          path.some((option) =>
            String(option.label).toLocaleLowerCase().includes(input.toLocaleLowerCase())
          ),
      }}
      onChange={(path) => onChange?.(path?.length === 2 ? String(path[1]) : undefined)}
    />
  );
}
