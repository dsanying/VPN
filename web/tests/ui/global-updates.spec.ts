import { test, expect } from './console-guard';
import { installDesktopMock } from './desktop-mock';

type DesktopTestWindow = Window & {
  desktopTest: {
    calls: Array<{ channel: string; args?: unknown }>;
    emit: (channel: string, data: unknown) => void;
  };
  electron: { ipcRenderer: { invoke: (channel: string, args?: unknown) => Promise<unknown> } };
};

test('running proxy keeps ready proxy updates pending with a sidebar restart prompt', async ({
  page,
}) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  const mock = await installDesktopMock(page, {
    running: true,
    globalUpdates: {
      checking: false,
      lastCheckedAt: Date.now(),
      items: [
        { kind: 'core', status: 'ready', version: '1.13.9', restart: 'proxy' },
        { kind: 'data', status: 'ready', revision: 'one', restart: 'proxy' },
      ],
    },
  });
  await page.goto('/#/settings');
  await expect(page.getByRole('heading', { level: 1, name: '设置' })).toBeVisible();
  // 等运行态确认（proxy:getStatus 返回 running=true）。
  await expect
    .poll(() =>
      page.evaluate(() => {
        const w = window as unknown as DesktopTestWindow;
        return w.desktopTest.calls.some((call) => call.channel === 'proxy:getStatus');
      })
    )
    .toBe(true);
  await expect(page.locator('.ant-notification-notice')).toHaveCount(0);
  // 代理运行中绝不静默 apply/断流。
  expect(
    await page.evaluate(() => {
      const w = window as unknown as DesktopTestWindow;
      return w.desktopTest.calls.filter((call) => call.channel === 'update:install');
    })
  ).toEqual([]);
  // 侧边栏常驻「重启代理应用更新」提示；同类多项只保留一个入口。
  const proxyEntry = page
    .locator('.ds-basic-layout__sider-footer')
    .getByRole('button', { name: '重启代理应用更新', exact: true });
  await expect(proxyEntry).toHaveCount(1);
  await expect(proxyEntry).toBeVisible();
  await expect(proxyEntry).toContainText('1.13.9');
  // 显式点击才应用。
  await proxyEntry.click();
  await expect
    .poll(() =>
      page.evaluate(() => {
        const w = window as unknown as DesktopTestWindow;
        return w.desktopTest.calls
          .filter((call) => call.channel === 'update:install')
          .map((call) => call.args);
      })
    )
    .toEqual([{ kind: 'core' }]);
  await mock.expectNoUnexpectedRequests();
});

test('stopping the proxy applies pending proxy updates automatically; software stays manual', async ({
  page,
}) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  const mock = await installDesktopMock(page, {
    running: true,
    globalUpdates: {
      checking: false,
      lastCheckedAt: Date.now(),
      items: [
        { kind: 'core', status: 'ready', version: '1.13.9', restart: 'proxy' },
        { kind: 'data', status: 'ready', revision: 'one', restart: 'proxy' },
      ],
    },
  });
  await page.goto('/#/settings');
  await expect(page.getByRole('heading', { level: 1, name: '设置' })).toBeVisible();
  await expect
    .poll(() =>
      page.evaluate(() => {
        const w = window as unknown as DesktopTestWindow;
        return w.desktopTest.calls.some((call) => call.channel === 'proxy:getStatus');
      })
    )
    .toBe(true);
  expect(
    await page.evaluate(() => {
      const w = window as unknown as DesktopTestWindow;
      return w.desktopTest.calls.filter((call) => call.channel === 'update:install');
    })
  ).toEqual([]);
  // 代理停止 → 运行态变为 false → 待生效更新自动应用（无需提示/点击）。
  await page.evaluate(() => {
    const w = window as unknown as DesktopTestWindow;
    return w.electron.ipcRenderer.invoke('proxy:stop');
  });
  await expect
    .poll(() =>
      page.evaluate(() => {
        const w = window as unknown as DesktopTestWindow;
        return w.desktopTest.calls
          .filter((call) => call.channel === 'update:install')
          .map((call) => call.args);
      })
    )
    .toEqual([{ kind: 'core' }]);
  // 软件更新仍不自动应用，只走侧边栏常驻按钮。
  await page.evaluate(() => {
    const w = window as unknown as DesktopTestWindow;
    w.desktopTest.emit('update:progress', {
      globalUpdates: {
        checking: false,
        lastCheckedAt: Date.now(),
        items: [
          { kind: 'core', status: 'applied', version: '1.13.9', restart: 'proxy' },
          { kind: 'data', status: 'applied', revision: 'one', restart: 'proxy' },
          { kind: 'software', status: 'ready', version: '0.4.0', restart: 'software' },
        ],
      },
    });
  });
  await expect(page.locator('.ds-basic-layout__sider-update')).toHaveCount(1);
  const softwareEntry = page
    .locator('.ds-basic-layout__sider-footer')
    .getByRole('button', { name: '重启软件应用更新', exact: true });
  await expect(softwareEntry).toContainText('0.4.0');
  expect(
    await page.evaluate(() => {
      const w = window as unknown as DesktopTestWindow;
      return w.desktopTest.calls.filter((call) => call.channel === 'update:install');
    })
  ).toHaveLength(1);
  await softwareEntry.click();
  await expect
    .poll(() =>
      page.evaluate(() => {
        const w = window as unknown as DesktopTestWindow;
        return w.desktopTest.calls
          .filter((call) => call.channel === 'update:install')
          .map((call) => call.args);
      })
    )
    .toEqual([{ kind: 'core' }, { kind: 'software' }]);
  await mock.expectNoUnexpectedRequests();
});

test('settings uses one software/core check and removes competing per-type auto-update controls', async ({
  page,
}) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  const mock = await installDesktopMock(page);
  await page.goto('/#/settings');
  await expect(page.getByText('上次更新检查', { exact: true })).toHaveCount(0);
  await expect(page.getByText('0.1.0', { exact: true })).toBeVisible();
  await expect(page.getByText('1.14.0', { exact: true })).toBeVisible();
  await expect(page.getByRole('switch', { name: /自动更新/ })).toHaveCount(0);
  await page.getByRole('button', { name: '检查更新', exact: true }).click();
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          (window as any).desktopTest.calls.filter(
            (call: any) => call.channel === 'update:check' && !call.args?.statusOnly
          ).length
      )
    )
    .toBe(1);
  expect(
    await page.evaluate(() =>
      (window as any).desktopTest.calls.some((call: any) => call.channel === 'core-update:check')
    )
  ).toBe(false);
  await mock.expectNoUnexpectedRequests();
});

test('manual version checks ignore unrelated maintenance errors and background loading', async ({
  page,
}) => {
  await page.addInitScript(() => localStorage.setItem('shadowvpn-lang', 'zh-CN'));
  const mock = await installDesktopMock(page, {
    globalUpdates: {
      checking: true,
      lastCheckedAt: Date.now(),
      items: [
        { kind: 'software', status: 'latest' },
        { kind: 'core', status: 'latest' },
        { kind: 'subscriptions', status: 'error', error: 'Subscription unavailable' },
        { kind: 'data', status: 'error', error: 'Data unavailable' },
      ],
    },
  });
  await page.goto('/#/settings');
  const check = page.getByRole('button', { name: '检查更新', exact: true });
  await expect(check).not.toHaveClass(/ant-btn-loading/);
  await check.click();
  await expect(page.locator('.ant-notification-notice')).toContainText('检查更新成功');
  expect(
    await page.evaluate(() =>
      (window as any).desktopTest.calls.some((call: any) =>
        ['server:speedTest', 'subscription:update', 'connection:checkWebsites'].includes(
          call.channel
        )
      )
    )
  ).toBe(false);
  await mock.expectNoUnexpectedRequests();
});
