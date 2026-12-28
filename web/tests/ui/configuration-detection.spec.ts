import { expect, test, registerExpectedConsoleReport } from './console-guard';
import { installDesktopMock } from './desktop-mock';

type DesktopTestWindow = Window & {
  desktopTest: { emit: (channel: string, data: unknown) => void };
};

test('订阅探测进度只在真实开始后显示检测中，并在测量结果到达后结束', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  const mock = await installDesktopMock(page, {
    fixtures: {
      subscriptions: [{ id: 'probe', name: 'Probe', url: 'https://example.com/probe' }],
    },
  });
  await page.goto('/#/nodes/groups');
  const row = page.locator('tbody tr[data-row-key]').filter({ hasText: 'Probe' });
  await expect(row).toBeVisible();
  const emit = (channel: string, data: unknown) =>
    page.evaluate(
      ({ channel, data }) => {
        (window as unknown as DesktopTestWindow).desktopTest.emit(channel, data);
      },
      { channel, data }
    );
  await emit('event:subscriptionProbeProgress', {
    subscriptionId: 'probe',
    url: 'https://example.com/probe',
    probe: { status: 'failed' },
  });
  await expect(row).not.toContainText('检测中');
  await expect(row).toContainText('连接失败');
  const startedAt = Date.now();
  await emit('event:subscriptionProbeProgress', {
    subscriptionId: 'probe',
    url: 'https://example.com/probe',
    startedAt,
  });
  await expect(row).toContainText('检测中');
  await emit('event:subscriptionMeasurements', {
    probe: {
      direct: { status: 'reachable', httpStatus: 200 },
      current: { status: 'reachable', httpStatus: 200 },
      checkedAt: new Date(startedAt).toISOString(),
    },
  });
  await expect(row).not.toContainText('检测中');
  await expect(row).toContainText('可访问 · HTTP 200');
  await mock.expectNoUnexpectedRequests();
});

test('订阅链接经智能导入自动识别，无手动协议下拉', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  const mock = await installDesktopMock(page);
  await page.goto('/#/nodes/groups');
  await page.getByRole('button', { name: '添加', exact: true }).click();
  // 统一入口后不再有「订阅」单独菜单：订阅链接与分享链接都走「添加订阅或节点」智能识别。
  await page.getByRole('menuitem', { name: '添加订阅或节点', exact: true }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText('通过代理更新', { exact: true })).toHaveCount(0);
  await expect(dialog.getByText('请求标识', { exact: true })).toHaveCount(0);
  await expect(dialog.getByRole('combobox')).toHaveCount(0);
  await dialog.getByLabel('链接或配置内容', { exact: true }).fill('https://example.com/subscription');
  const parsed = () => page.evaluate(() => (window as any).desktopTest.calls.filter((call: any) => call.channel === 'localImport:parse').length);
  const added = () => page.evaluate(() => (window as any).desktopTest.calls.filter((call: any) => call.channel === 'subscription:add').length);
  await dialog.getByRole('button', { name: /保存$/ }).click();
  await expect(dialog).not.toBeVisible();
  expect(await parsed()).toBe(1);
  expect(await added()).toBe(1);
  await expect(page.locator('[placeholder]')).toHaveCount(0);
  await mock.expectNoUnexpectedRequests();
});

test('单节点自动识别填充完整字段，说明位于标题问号', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  const mock = await installDesktopMock(page);
  await page.goto('/#/nodes/groups');
  await page.getByRole('button', { name: '添加', exact: true }).click();
  // 「添加节点组」也包含「添加节点」子串：必须精确匹配，避免 strict mode 双命中。
  await page.getByRole('menuitem', { name: '添加节点', exact: true }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByRole('combobox', { name: /协议/ })).toHaveCount(0);
  await dialog.getByLabel('节点链接或配置', { exact: true }).fill('vless://00000000-0000-4000-8000-000000000001@example.com:443?type=ws&security=tls#node');
  await expect(dialog.getByText('VLESS', {exact:true})).toBeVisible();
  await expect(dialog.getByText('WebSocket', {exact:true})).toBeVisible();
  await expect(dialog.getByRole('combobox', { name: /协议/ })).toHaveCount(0);
  await expect(dialog.getByRole('textbox', { name: '* 地址', exact: true })).toHaveValue('example.com');
  await expect(dialog.locator('[placeholder]')).toHaveCount(0);
  await expect(dialog.getByText('只在需要修改未列出的协议字段时使用。密钥不会被省略。', { exact: true })).toHaveCount(0);
  await dialog.getByRole('button', {name:/保存$/}).click();
  await expect(dialog).not.toBeVisible();
  const saved = await page.evaluate(() => (window as any).desktopTest.calls.find((call: any) => call.channel === 'server:add').args);
  expect(saved.protocol).toBe('vless');
  expect(saved.network).toBe('ws');
  expect(saved.tlsSettings.alpn).toEqual(['h2']);
  expect(saved.wsSettings.headers.Host).toBe('example.com');
  await mock.expectNoUnexpectedRequests();
});

test('编辑已有节点仅修改来源即出现保存按钮，重新识别后可保存', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  const mock = await installDesktopMock(page);
  await page.goto('/#/nodes');
  await page.getByRole('button', { name: '更多', exact: true }).first().click();
  await page.getByRole('menuitem', { name: '编辑', exact: true }).click();
  const dialog = page.getByRole('dialog');
  // 未修改时只有关闭按钮。
  await expect(dialog.getByRole('button', { name: /保存$/ })).toHaveCount(0);
  // 来源不在表单字段内，改动同样必须把抽屉置为已修改并出现保存按钮。
  await dialog.getByLabel('节点链接或配置', { exact: true }).fill('vless://00000000-0000-4000-8000-000000000001@example.com:443?type=ws&security=tls#node');
  // 编辑已有节点时协议栏本就显示 VLESS，须等 400ms 防抖识别完成（「识别中」消失）再保存。
  await expect(dialog.getByText('识别中', { exact: true })).toBeVisible();
  await expect(dialog.getByText('识别中', { exact: true })).toBeHidden();
  await expect(dialog.getByRole('button', { name: /保存$/ })).toBeVisible();
  await dialog.getByRole('button', { name: /保存$/ }).click();
  await expect(dialog).not.toBeVisible();
  const payload = await page.evaluate(() => (window as any).desktopTest.calls.find((c: any) => c.channel === 'server:update').args);
  expect(payload.protocol).toBe('vless');
  expect(payload.network).toBe('ws');
  await mock.expectNoUnexpectedRequests();
});

test('单节点识别失败保留输入且禁止保存，不猜测协议', async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  registerExpectedConsoleReport(page, { level: 'error', message: '[IPC Client] Error invoking localImport:parse: Error: Action rejected' });
  const mock = await installDesktopMock(page, { failActionChannel: 'localImport:parse' });
  await page.goto('/#/nodes/groups');
  await page.getByRole('button', { name: '添加', exact: true }).click();
  await page.getByRole('menuitem', { name: '添加节点', exact: true }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('名称', { exact: true }).fill('待识别节点');
  await dialog.getByLabel('节点链接或配置', { exact: true }).fill('invalid configuration');
  await expect(dialog.getByText(/^无法识别单个节点，请检查配置内容$/)).toBeVisible();
  await expect(dialog.getByRole('combobox')).toHaveCount(0);
  await dialog.getByRole('button', { name: /保存$/ }).click();
  await expect(dialog).toBeVisible();
  await expect(dialog.getByLabel('节点链接或配置', { exact: true })).toHaveValue('invalid configuration');
  expect(await page.evaluate(() => (window as any).desktopTest.calls.filter((call: any) => call.channel === 'server:add').length)).toBe(0);
  await mock.expectNoUnexpectedRequests();
});
