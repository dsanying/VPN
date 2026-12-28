import { expect, test } from './console-guard';
import { installDesktopMock } from './desktop-mock';
for (const width of [320, 960, 1440])
  for (const language of ['zh-CN', 'en-US']) {
    test(`元数据提示按内容宽度 ${width}px ${language}`, async ({ page }) => {
      await page.setViewportSize({ width, height: 720 });
      await page.addInitScript((lang) => localStorage.setItem('shadowvpn-lang', lang), language);
      const mock = await installDesktopMock(page, {
        fixtures: {
          measurements: {
            n1: {
              latency: 42,
              testedAt: Date.now(),
              detail: {
                entry: { status: 'ok', latencyMs: 12 },
                exit: {
                  ip: '192.0.2.1',
                  countryCode: 'US',
                  measuredAt: Date.now(),
                  provider: 'Cloudflare',
                },
              },
            },
          },
        },
      });
      await page.goto('/#/nodes');
      await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
      // 等节点测量数据注入完成再聚焦：否则首次聚焦命中的占位图标可能在异步数据/列表重排时被替换或卸载，
      // 导致 Ant Tooltip 随之关闭，后续几何测量偶发读到已关闭状态（lines=0）。
      await expect(page.getByText('42 ms', { exact: true }).first()).toBeVisible();
      const trigger = page.locator('.ds-application-icon[role="img"][tabindex="0"]').first();
      await trigger.focus();
      const popup = page.locator('.client-help-popup:visible');
      await expect(popup).toBeVisible();
      const measure = () =>
        popup.evaluate((root) => {
          const rect = root.getBoundingClientRect();
          const text = root.querySelector('.ant-tooltip-container')!;
          const walker = document.createTreeWalker(text, NodeFilter.SHOW_TEXT);
          const tops = new Set<number>();
          let node;
          while ((node = walker.nextNode()))
            if (node.textContent?.trim()) {
              const range = document.createRange();
              range.selectNodeContents(node);
              for (const r of range.getClientRects()) if (r.width) tops.add(Math.round(r.top));
            }
          const settled =
            getComputedStyle(root).opacity === '1' &&
            !root.className.includes('appear') &&
            !root.className.includes('enter');
          return { x: rect.x, right: rect.right, lines: tops.size, viewport: innerWidth, settled };
        });
      // Ant Design animates the popup after mounting; wait for both the final motion state and the
      // settled geometry (content boxes + viewport fit + expected line count), then assert once.
      // Measuring before the appear-start transition applies can catch a transient full-opacity frame.
      await expect.poll(async () => {
        const value = await measure();
        return value.settled && value.lines > 0 && value.x >= 0 && value.right <= value.viewport + 1
          && (width >= 960 ? value.lines === 1 : value.lines > 1);
      }).toBe(true);
      const geometry = await measure();
      expect(geometry.x).toBeGreaterThanOrEqual(0);
      expect(geometry.right).toBeLessThanOrEqual(geometry.viewport + 1);
      if (width >= 960) expect(geometry.lines).toBe(1);
      else expect(geometry.lines).toBeGreaterThan(1);
      await mock.expectNoUnexpectedRequests();
    });
  }
