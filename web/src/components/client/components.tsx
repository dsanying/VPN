import {
  Alert,
  Button,
  Drawer,
  Empty,
  Form,
  Input,
  Menu,
  Popconfirm as AntPopconfirm,
  Segmented,
  Select,
  Spin,
  Table as AntTable,
  Tag,
  Tooltip,
  type ButtonProps,
  type FormInstance,
  type InputProps,
  type MenuProps,
  type PopconfirmProps,
  type SegmentedProps,
  type SelectProps,
  type TableProps,
} from 'antd';
import {
  ArrowLeftOutlined,
  CheckOutlined,
  CloseOutlined,
  HolderOutlined,
  QuestionCircleOutlined,
  ReloadOutlined,
  SaveOutlined,
  SearchOutlined,
} from '@ant-design/icons';
import {
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
  type CSSProperties,
  type HTMLAttributes,
  type Key,
  type ReactNode,
} from 'react';
import { useTranslation } from 'react-i18next';
import { RouteCrumbsContext, buildTablePagination } from './utilities';
import './client.css';
import { orderRows, fittedColumnWidth } from './tableModel';

type ContainerProps = Omit<HTMLAttributes<HTMLDivElement>, 'title'> & { children?: ReactNode };
export function Stack({
  direction = 'row',
  gap = 'control',
  align,
  wrap,
  style,
  ...props
}: ContainerProps & {
  direction?: 'row' | 'column';
  gap?: 'tight' | 'control' | 'block' | 'page' | number;
  align?: CSSProperties['alignItems'];
  wrap?: boolean;
}) {
  const spaces = { tight: 4, control: 8, block: 16, page: 24 };
  return (
    <div
      {...props}
      style={{
        display: 'flex',
        minWidth: 0,
        flexDirection: direction,
        gap: typeof gap === 'number' ? gap : spaces[gap],
        alignItems: align,
        flexWrap: wrap ? 'wrap' : undefined,
        ...style,
      }}
    />
  );
}
export const ContentStack = ({ className = '', ...props }: ContainerProps) => (
  <Stack
    {...props}
    className={`client-content-stack ${className}`}
    direction="column"
    gap="block"
  />
);
export const PageStack = ({ className = '', gap = 'page', ...props }: ContainerProps & {gap?: 'control' | 'block' | 'page'}) => (
  <Stack {...props} className={`client-page-stack ${className}`} direction="column" gap={gap} />
);
export function ResponsiveActions({
  justify = 'end',
  ...props
}: ContainerProps & { justify?: 'start' | 'end' }) {
  return (
    <Stack
      {...props}
      wrap
      align="center"
      style={{ justifyContent: justify === 'start' ? 'flex-start' : 'flex-end', ...props.style }}
    />
  );
}
export function HelpTip({ title, children }: { title: ReactNode; children?: ReactNode }) {
  const { t } = useTranslation();
  if (children !== undefined)
    return (
      <Tooltip
        title={title}
        destroyOnHidden
        trigger={['hover', 'focus', 'click']}
        classNames={{ root: 'client-help-popup' }}
        align={{ overflow: { adjustX: true, adjustY: true, shiftX: true } }}
      >
        <span tabIndex={0}>{children}</span>
      </Tooltip>
    );
  return (
    <Tooltip
      title={title}
      destroyOnHidden
      trigger={['hover', 'focus', 'click']}
      classNames={{ root: 'client-help-popup' }}
      align={{ overflow: { adjustX: true, adjustY: true, shiftX: true } }}
    >
      <button
        type="button"
        className="client-help ds-help-tip"
        aria-label={t('common.vocab.description')}
        onClick={(event) => event.stopPropagation()}
      >
        <QuestionCircleOutlined aria-hidden />
      </button>
    </Tooltip>
  );
}
/** Field help uses the same focusable/touchable trigger as non-form headings. */
export function FieldLabel({ label, help }: { label: ReactNode; help: ReactNode }) {
  return (
    <span className="client-field-label">
      {label}
      <HelpTip title={help} />
    </span>
  );
}
export function SectionHeader({ title, extra }: { title: ReactNode; extra?: ReactNode }) {
  return (
    <header className="client-section-header">
      <h2>{title}</h2>
      {extra}
    </header>
  );
}
export function AppPage({
  children,
  extra,
  onBack,
  className = '',
  scrollMode,
}: ContainerProps & {
  extra?: ReactNode;
  onBack?: () => void;
  scrollMode?: string;
  showBreadcrumb?: boolean;
}) {
  const crumbs = useContext(RouteCrumbsContext);
  const { t } = useTranslation();
  return (
    <section
      data-scroll-mode={scrollMode}
      className={`ds-app-page client-page ${scrollMode === 'contained' ? 'client-page-contained' : ''} ${className}`}
    >
      <header className="client-page-header">
        <div>
          {onBack ? (
            <Button
              type="text"
              icon={<ArrowLeftOutlined aria-hidden />}
              aria-label={t('common.actions.back')}
              onClick={onBack}
            />
          ) : null}
          <h1>{crumbs.at(-1)?.title}</h1>
        </div>
        {extra}
      </header>
      <div className="client-page-content">{children}</div>
    </section>
  );
}
export function FormGrid({
  children,
  columns = 2,
}: {
  children: ReactNode;
  columns?: number;
  field?: string;
}) {
  return (
    <div className="client-form-grid" style={{ '--client-columns': columns } as CSSProperties}>
      {children}
    </div>
  );
}
const NaturalValueContext = createContext(false);
export function AtomicValue({
  text,
  children,
  ...props
}: HTMLAttributes<HTMLSpanElement> & { text?: ReactNode }) {
  return (
    <span {...props} data-client-overflow={useContext(NaturalValueContext) ? undefined : "x"} className={`client-atomic ${props.className ?? ''}`}>
      {children ?? text}
    </span>
  );
}
export function MetadataTag({ children, className }: { children?: ReactNode; className?: string }) {
  return <Tag className={className}>{children}</Tag>;
}
export function StatusTag({
  tone,
  children,
}: {
  tone: 'success' | 'error' | 'warning' | 'neutral' | 'info';
  children?: ReactNode;
}) {
  return (
    <Tag color={tone === 'neutral' ? undefined : tone === 'info' ? 'processing' : tone}>
      {children}
    </Tag>
  );
}
export function IconButton({ label, ...props }: ButtonProps & { label: string }) {
  const [hintOpen, setHintOpen] = useState(false);
  return (
    <Tooltip
      title={label}
      open={hintOpen}
      onOpenChange={setHintOpen}
      classNames={{ root: 'client-action-hint' }}
    >
      <Button
        {...props}
        aria-label={label}
        onClick={(event) => {
          setHintOpen(false);
          props.onClick?.(event);
        }}
      />
    </Tooltip>
  );
}
export function SearchInput({ hint, ...props }: InputProps & { hint?: ReactNode }) {
  return (
    <Input
      type="search"
      {...props}
      prefix={<SearchOutlined aria-hidden />}
      suffix={hint ? <HelpTip title={hint} /> : props.suffix}
    />
  );
}
export function MultiSelect<T extends string = string>({
  freeInput,
  label,
  ...props
}: SelectProps<T[]> & { freeInput?: boolean; label?: string }) {
  return (
    <Select
      showSearch={freeInput === true}
      {...props}
      mode={freeInput ? 'tags' : 'multiple'}
      aria-label={label ?? props['aria-label']}
    />
  );
}
export function ViewSwitch<T extends string | number>(props: SegmentedProps<T>) {
  return <Segmented {...props} />;
}
export function ScrollRegion({
  axis = 'both',
  label,
  style,
  ...props
}: ContainerProps & { axis?: 'x' | 'y' | 'both'; label?: string }) {
  return (
    <div
      {...props}
      data-client-overflow
      role="region"
      aria-label={label}
      tabIndex={0}
      style={{
        overflowX: axis === 'y' ? 'hidden' : 'auto',
        overflowY: axis === 'x' ? 'hidden' : 'auto',
        minWidth: 0,
        ...style,
      }}
    />
  );
}
export function InlineList<T extends { key: Key; text?: ReactNode }>({
  items,
  label,
  renderItem,
}: {
  items: T[];
  label?: string;
  renderItem?: (item: T) => ReactNode;
}) {
  return (
    <span className="client-inline-list" aria-label={label}>
      {items.map((item) => (
        <span key={item.key}>{renderItem ? renderItem(item) : item.text}</span>
      ))}
    </span>
  );
}
export function AppEmpty() {
  return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} />;
}
export function LoadingState({ label }: { label?: string; variant?: string }) {
  return (
    <div role="status" className="client-loading">
      <Spin />
      {label}
    </div>
  );
}
export function QueryErrorAlert({
  error,
  errorTitle,
  onRetry,
  retryLabel,
}: {
  error: unknown;
  errorTitle?: string;
  onRetry?: () => void;
  retryLabel?: string;
  layout?: string;
}) {
  return (
    <Alert
      type="error"
      showIcon
      title={errorTitle}
      description={error instanceof Error ? error.message : String(error ?? '')}
      action={
        onRetry ? (
          <Button icon={<ReloadOutlined aria-hidden />} onClick={onRetry}>
            {retryLabel}
          </Button>
        ) : undefined
      }
    />
  );
}
export function Popconfirm(props: PopconfirmProps) {
  return (
    <AntPopconfirm
      {...props}
      okButtonProps={{ icon: <CheckOutlined aria-hidden />, ...props.okButtonProps }}
      cancelButtonProps={{ icon: <CloseOutlined aria-hidden />, ...props.cancelButtonProps }}
    />
  );
}
export interface InformationField {
  key: Key;
  label: ReactNode;
  value: ReactNode;
  span?: 'full';
}
export function InformationFieldGrid({
  items,
}: {
  items: InformationField[];
}) {
  const owner = useRef<HTMLDListElement>(null);
  const [count, setCount] = useState(1);
  useEffect(() => {
    const element = owner.current;
    if (!element) return;
    const resize = () =>
      setCount(Math.max(1, Math.min(4, Math.floor((element.clientWidth + 16) / 256))));
    const observer = new ResizeObserver(resize);
    observer.observe(element);
    resize();
    return () => observer.disconnect();
  }, []);
  return (
    <dl
      ref={owner}
      className="client-information-grid"
      style={{ gridTemplateColumns: `repeat(${count},minmax(0,1fr))` }}
    >
      {items.map((item) => (
        <div
          key={item.key}
          className={item.span === 'full' ? 'client-information-full' : undefined}
        >
          <dt>{item.label}</dt>
          <dd><NaturalValueContext.Provider value>{item.value}</NaturalValueContext.Provider></dd>
        </div>
      ))}
    </dl>
  );
}
export function SummaryStrip({
  items,
  label,
}: {
  items: InformationField[];
  label?: string;
  compact?: boolean;
}) {
  return (
    <div className="client-summary ds-summary-strip" role="group" aria-label={label}>
      {items.map((item) => (
        <div key={item.key} className="ds-summary-strip__item">
          <span>{item.label}</span>
          <span className="ds-summary-strip__value">{item.value}</span>
        </div>
      ))}
    </div>
  );
}
export function TablePanel({
  children,
  title,
  extra,
  query,
}: ContainerProps & {
  title?: ReactNode;
  extra?: ReactNode;
  embedded?: boolean;
  query?: ReactNode;
}) {
  return (
    <section className="client-table-panel">
      {title || extra ? <SectionHeader title={title} extra={extra} /> : null}
      {query}
      {children}
    </section>
  );
}
/**
 * 测量单元格子内容的最大内容宽度（max-content）。
 * 测量前对子树临时强制单行：若直接量当前布局，已换行的内容只能量出最宽一行的宽度，
 * 于是「换行态量得窄 → 列宽收窄 → 维持换行」，与展开态构成双稳态，ResizeObserver 每次触发
 * 都翻到另一个解，规则页多标签行曾以约 4Hz 永久翻转并带动整页抖动。强制单行使测量值与
 * 布局状态无关，反馈环不再有第二个不动点。仅改 style 属性，不会触发本组件的
 * MutationObserver（其只监听 childList/characterData），测量自身不会产生新事件。
 */
function measureMaxContent(child: Element): number {
  const targets = [child, ...child.querySelectorAll<HTMLElement>('*')];
  const restored: Array<[HTMLElement, string, string]> = [];
  for (const target of targets) {
    if (!(target instanceof HTMLElement)) continue;
    restored.push([target, target.style.flexWrap, target.style.whiteSpace]);
    target.style.flexWrap = 'nowrap';
    target.style.whiteSpace = 'nowrap';
  }
  const range = document.createRange();
  range.selectNodeContents(child);
  const width = range.getBoundingClientRect().width;
  for (const [target, flexWrap, whiteSpace] of restored) {
    target.style.flexWrap = flexWrap;
    target.style.whiteSpace = whiteSpace;
  }
  return width;
}

export function Table<T extends object>({
  sortable,
  order: _order,
  orderBy,
  columns,
  onRow,
  ...props
}: TableProps<T> & {
  order?: 'given';
  orderBy?: (row: T) => unknown;
  sortable?: {
    handleLabel: string;
    onMove: (record: T, from: number, to: number) => Promise<void> | void;
    /** 不可排序行（如固定置前的系统默认桶）：拖拽柄禁用——诚实显示不可拖，替代拖了静默无效的伪操作。 */
    canMove?: (record: T) => boolean;
  };
}) {
  const moving = useRef(false);
  const source = useRef<number | undefined>(undefined);
  const {i18n}=useTranslation();
  const frame = useRef<HTMLDivElement>(null);
  const [widths, setWidths] = useState<Record<string, number>>({});
  const identity = (row: T) =>
    typeof props.rowKey === 'function'
      ? String(props.rowKey(row))
      : String((row as Record<string, unknown>)[String(props.rowKey ?? 'key')] ?? '');
  const rows = orderBy
    ? orderRows(props.dataSource ?? [], orderBy, identity, 'ascend', i18n.language)
    : (props.dataSource ?? []);
  useEffect(() => {
    const owner = frame.current;
    if (!owner) return;
    let scheduled = 0;
    const measure = () => {
      scheduled = 0;
      const next: Record<string, number> = {};
      for (const head of owner.querySelectorAll<HTMLElement>('th[data-client-column]')) {
        const key = head.dataset.clientColumn!;
        if (head.classList.contains('client-table-action')) continue;
        const range = document.createRange();
        range.selectNodeContents(head);
        const title = range.getBoundingClientRect().width;
        let content = 0;
        for (const cell of owner.querySelectorAll<HTMLElement>('td[data-client-column]')) {
          if (cell.dataset.clientColumn !== key) continue;
          for (const child of cell.children) {
            content = Math.max(content, measureMaxContent(child));
          }
        }
        next[key] = fittedColumnWidth(title, content, head.dataset.clientPrimary === 'true');
      }
      setWidths((old) => (JSON.stringify(old) === JSON.stringify(next) ? old : next));
    };
    const schedule = () => {
      if (!scheduled) scheduled = requestAnimationFrame(measure);
    };
    const sizes = new ResizeObserver(schedule);
    sizes.observe(owner);
    const changes = new MutationObserver(schedule);
    changes.observe(owner, { childList: true, subtree: true, characterData: true });
    schedule();
    return () => {
      sizes.disconnect();
      changes.disconnect();
      cancelAnimationFrame(scheduled);
    };
    // DOM 变化由 Resize/MutationObserver 捕获；仅列定义变化需要主动重建观察器，
    // 不应因 dataSource 新数组（实时字节/倒计时刷新）反复全量测宽。
  }, [columns]);
  const move = async (from: number, to: number) => {
    if (!sortable || moving.current || from === to || to < 0 || to >= rows.length) return;
    moving.current = true;
    try {
      await sortable.onMove(rows[from], from, to);
    } finally {
      moving.current = false;
    }
  };
  const handle = sortable
    ? [
        {
          key: 'client-drag',
          width: 40,
          render: (_: unknown, record: T) => {
            const index = rows.indexOf(record);
            const movable = sortable.canMove ? sortable.canMove(record) : true;
            return (
              <Button
                type="text"
                disabled={!movable}
                icon={<HolderOutlined aria-hidden />}
                aria-label={sortable.handleLabel}
                style={{ touchAction: 'none' }}
                onKeyDown={(event) => {
                  if (event.key === 'ArrowUp' || event.key === 'ArrowDown') {
                    event.preventDefault();
                    void move(index, index + (event.key === 'ArrowUp' ? -1 : 1));
                  }
                }}
                onPointerDown={(event) => {
                  source.current = index;
                  event.currentTarget.setPointerCapture(event.pointerId);
                }}
                onPointerCancel={() => {
                  source.current = undefined;
                }}
                onPointerUp={(event) => {
                  const from = source.current;
                  source.current = undefined;
                  const row = document
                    .elementFromPoint(event.clientX, event.clientY)
                    ?.closest('[data-client-row]');
                  const to = Number(row?.getAttribute('data-client-row'));
                  if (from !== undefined && row) void move(from, to);
                }}
              />
            );
          },
        },
      ]
    : [];
  const adapted = (columns ?? []).map((column) => {
    const key = String(column.key ?? ('dataIndex' in column ? column.dataIndex : ''));
    const action = ['action', 'actions'].includes(key);
    return {
      ...column,
      align: 'left' as const,
      ...(action ? { fixed: 'right' as const } : {}),
      width: widths[key] ?? column.width ?? 200,
      onHeaderCell: () => ({
        'data-client-column': key,
        'data-client-primary': column.width === undefined ? 'true' : undefined,
        className: action ? 'client-table-action' : undefined,
      }),
      onCell: () => ({
        'data-client-column': key,
        className: action ? 'client-table-action' : undefined,
      }),
      render: (value: unknown, record: T, index: number) => {
        const rendered = column.render?.(value, record, index) ?? (value as ReactNode);
        return typeof rendered === 'string' || typeof rendered === 'number' ? (
          <AtomicValue text={rendered} />
        ) : (
          rendered
        );
      },
    };
  });
  const minimum = [...handle, ...adapted].reduce(
    (sum, column) => sum + Number(column.width ?? 200),
    0
  );
  return (
    <div ref={frame} className="client-table">
      <AntTable<T>
        {...props}
        dataSource={rows}
        tableLayout="fixed"
        pagination={props.pagination === false ? false : buildTablePagination(props.pagination)}
        columns={[...handle, ...adapted]}
        scroll={{ ...props.scroll, x: minimum }}
        onRow={(record, index) => ({
          ...onRow?.(record, index),
          'data-client-row': rows.indexOf(record),
          ...(sortable
            ? {
                tabIndex: 0,
                onKeyDown: (event: React.KeyboardEvent<HTMLTableRowElement>) => {
                  if (event.target !== event.currentTarget) return;
                  if (event.key === ' ' || event.key === 'ArrowUp' || event.key === 'ArrowDown') {
                    event.preventDefault();
                    if (event.key === ' ')
                      source.current =
                        source.current === undefined ? rows.indexOf(record) : undefined;
                    else if (source.current !== undefined) {
                      const index = rows.indexOf(record);
                      void move(index, index + (event.key === 'ArrowUp' ? -1 : 1));
                    }
                  }
                },
              }
            : {}),
        })}
      />
    </div>
  );
}
export function DrawerForm<T extends object>({
  form: provided,
  children,
  title,
  open,
  onOpenChange,
  initialValues,
  onFinish,
  submitter = true,
  additionalDirty = false,
}: {
  form?: FormInstance<T>;
  children?: ReactNode;
  title?: ReactNode;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  initialValues?: Partial<T>;
  onFinish?: (values: T) => Promise<boolean | void>;
  submitter?: boolean;
  /** Inputs kept outside the Form (import source, raw JSON) report their own changes here. */
  additionalDirty?: boolean;
}) {
  const [local] = Form.useForm<T>();
  const form = provided ?? local;
  const [busy, setBusy] = useState(false);
  const { t } = useTranslation();
  const [formDirty, setFormDirty] = useState(!initialValues || Object.keys(initialValues).length === 0);
  const baseline = useRef(initialValues);
  const changed = () =>
    setFormDirty(JSON.stringify(form.getFieldsValue(true)) !== JSON.stringify(baseline.current ?? {}));
  const dirty = formDirty || additionalDirty;
  const close = () => {
    if (!busy) onOpenChange?.(false);
  };
  return (
    <Drawer
      title={title}
      open={open}
      onClose={close}
      mask={{closable: !busy}}
      keyboard={!busy}
      size={Math.min(560, typeof window === 'undefined' ? 560 : window.innerWidth)}
      destroyOnHidden
      footer={
        submitter ? (
          <ResponsiveActions>
            <Button disabled={busy} icon={<CloseOutlined aria-hidden />} onClick={close}>
              {t(dirty ? 'common.actions.cancel' : 'common.actions.close')}
            </Button>
            {dirty ? (
              <Button
                type="primary"
                loading={busy}
                icon={<SaveOutlined aria-hidden />}
                onClick={() => form.submit()}
              >
                {t('common.actions.save')}
              </Button>
            ) : null}
          </ResponsiveActions>
        ) : undefined
      }
    >
      <Form<T>
        form={form}
        layout="vertical"
        initialValues={initialValues}
        clearOnDestroy
        onValuesChange={changed}
        onFinish={async (values) => {
          setBusy(true);
          try {
            if ((await onFinish?.(values)) !== false) onOpenChange?.(false);
          } finally {
            setBusy(false);
          }
        }}
      >
        <FormMount
          form={form}
          initialValues={initialValues}
          onInitialized={() => {
            baseline.current = form.getFieldsValue(true);
            setFormDirty(!initialValues || Object.keys(initialValues).length === 0);
          }}
        />
        {children}
      </Form>
    </Drawer>
  );
}
export function SidebarMenu({
  compact,
  className = '',
  ...props
}: MenuProps & { compact?: boolean }) {
  return (
    <Menu
      {...props}
      className={`ds-sidebar-menu ${className}`}
      mode="inline"
      inlineCollapsed={compact ?? props.inlineCollapsed}
    />
  );
}

/** Mounted inside Form: StrictMode clearOnDestroy replays cannot empty saved values. */
function FormMount<T extends object>({
  form,
  initialValues,
  onInitialized,
}: {
  form: FormInstance<T>;
  initialValues?: Partial<T>;
  onInitialized: () => void;
}) {
  const seed = useRef(initialValues);
  const ready = useRef(onInitialized);
  useEffect(() => {
    form.resetFields();
    if (seed.current)
      form.setFieldsValue(seed.current as Parameters<FormInstance<T>['setFieldsValue']>[0]);
    ready.current();
  }, [form]);
  return null;
}
