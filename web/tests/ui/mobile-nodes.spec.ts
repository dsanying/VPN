import { expect, test } from './console-guard';
import { installDesktopMock } from './desktop-mock';

// 真实手机视口（Pixel 级 390×844）：移动端布局/选择器必须在此尺寸下可用，而不是只在桌面窄窗验证。
test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

const servers = [
  {
    id: 'n1',
    name: '英国-优化2',
    protocol: 'vless',
    address: '47.112.97.173',
    port: 5000,
    uuid: '00000000-0000-4000-8000-000000000001',
    network: 'ws',
    security: 'tls',
    tlsSettings: { serverName: 'example.com' },
    wsSettings: { path: '/proxy' },
    createdAt: '2026-10-01T00:00:00Z',
    updatedAt: '2026-10-01T00:00:00Z',
  },
  {
    id: 'n2',
    name: '美国LA-优化2-GPT',
    protocol: 'vless',
    address: '47.112.97.173',
    port: 5000,
    uuid: '00000000-0000-4000-8000-000000000002',
    network: 'ws',
    security: 'tls',
    tlsSettings: { serverName: 'example.com' },
    wsSettings: { path: '/proxy' },
    createdAt: '2026-10-01T00:00:00Z',
    updatedAt: '2026-10-01T00:00:00Z',
  },
  {
    id: 'n3',
    name: '日本-优化',
    protocol: 'vless',
    address: '47.112.97.173',
    port: 5000,
    uuid: '00000000-0000-4000-8000-000000000003',
    network: 'ws',
    security: 'tls',
    tlsSettings: { serverName: 'example.com' },
    wsSettings: { path: '/proxy' },
    createdAt: '2026-10-01T00:00:00Z',
    updatedAt: '2026-10-01T00:00:00Z',
  },
];

async function openNodes(page: Parameters<typeof installDesktopMock>[0]) {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  await installDesktopMock(page, { fixtures: { servers } });
  await page.goto('/#/nodes');
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
}

test('手机档节点列表单列单行、操作常显、无横向溢出', async ({ page }) => {
  await openNodes(page);
  const list = page.locator('.vpn-node-list');
  await expect(list).toHaveClass(/vpn-node-list--compact/);
  const items = page.locator('.vpn-node-list > li');
  await expect(items).toHaveCount(3);

  const boxes = await items.evaluateAll((elements) =>
    elements.map((element) => {
      const rect = element.getBoundingClientRect();
      return { left: rect.left, right: rect.right, width: rect.width, height: rect.height };
    })
  );
  // 单列：三张卡左边界一致，且宽度接近视口（不再两列各 ~180px 挤断名字）。
  expect(new Set(boxes.map((box) => Math.round(box.left))).size).toBe(1);
  for (const box of boxes) expect(box.width).toBeGreaterThan(300);
  // 单行：一张卡只占一行（含内边距不超过 72px），不是「名字 + 地址」两行。
  for (const box of boxes) expect(box.height).toBeLessThanOrEqual(72);

  // 无横向溢出（此前的级联/网格问题会撑破视口）。
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1)).toBe(
    true
  );

  // 触屏没有 hover：操作区必须常显，否则用户永远点不到测速/删除。
  const ops = items.first().locator('.vpn-node-list__ops');
  await expect(ops).toBeVisible();
  // 过渡期间 opacity 可能仍在 0.9996 → 用可重试的 toHaveCSS 等到稳态 1。
  await expect(ops).toHaveCSS('opacity', '1');
  await expect(items.first().getByRole('button', { name: '测速' })).toBeVisible();
});

test('未实测地区按节点名显示旗帜而非地球', async ({ page }) => {
  await openNodes(page);
  const first = page.locator('.vpn-node-list > li').first();
  // 英国-优化2 → GB 旗帜（display-only 推断，不参与路由）
  await expect(first.locator('.ds-application-icon img')).toHaveCount(1);
  await expect(first.locator('.ds-application-icon img')).toHaveAttribute('src', /svg/);
});

test('手机档节点选择器用底部抽屉，不再级联溢出视口', async ({ page }) => {
  await openNodes(page);
  const trigger = page.locator('.vpn-server-select__trigger').first();
  await expect(trigger).toBeVisible();
  await trigger.click();

  // className 落在 Drawer 根节点（.ant-drawer），不是 .ant-drawer-content。
  const drawer = page.locator('.vpn-server-select__drawer');
  await expect(drawer).toBeVisible();
  await expect(page.getByRole('dialog')).toBeVisible();
  const box = await drawer.boundingBox();
  expect(box).not.toBeNull();
  expect(box!.x).toBeGreaterThanOrEqual(-1);
  expect(box!.x + box!.width).toBeLessThanOrEqual(391);

  const options = page.locator('.vpn-server-select__option');
  await expect(options).toHaveCount(3);
  for (const option of await options.all()) {
    const optionBox = await option.boundingBox();
    expect(optionBox).not.toBeNull();
    expect(optionBox!.x).toBeGreaterThanOrEqual(-1);
    expect(optionBox!.x + optionBox!.width).toBeLessThanOrEqual(391);
  }

  // 搜索可用，选中后抽屉关闭且默认节点更新。
  await page.getByRole('textbox').first().fill('日本');
  await expect(options).toHaveCount(1);
  await options.first().click();
  await expect(page.locator('.vpn-server-select__drawer')).toBeHidden();
  await expect(trigger).toContainText('日本-优化');
});
