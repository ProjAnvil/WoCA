import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { openSettings, gotoSettingsSection } from '../../fixtures/helpers';

// Form 1 — the embedded settings panel: every personal nav section opens,
// the appearance section's language and theme choices apply instantly, and
// the command palette drives both the permission mode (with the API copy
// following) and the settings panel itself. Dedicated instance: language and
// theme persist through PUT /api/settings — the shared webServer's database
// must not carry the cross-locale leftovers. Assertions use class selectors
// and zh-CN strings (the suite pins locale... except where the test's whole
// point is switching it).

const SECTIONS = [
  '外观',
  '偏好',
  '模型服务商',
  '技能与 MCP',
  '插件',
  '网络搜索',
  '存储',
  '记忆',
  '模型',
  '运行状态',
];

let serve: DedicatedServe | undefined;
let base = '';

test.beforeAll(async () => {
  serve = await startDedicatedServe('settings');
  base = serve.base;
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
});

async function openChat(page: Page) {
  await pinLocale(page);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
}

test('every personal nav section opens', async ({ page }) => {
  await openChat(page);
  await openSettings(page);
  for (const label of SECTIONS) {
    await gotoSettingsSection(page, label);
    // The pane swap is the observable: the section header re-renders.
    await expect(page.locator('.settings-content')).toBeVisible();
  }
});

test('language switches instantly and back', async ({ page }) => {
  await openChat(page);
  await openSettings(page);
  await gotoSettingsSection(page, '外观');

  await page.locator('.lang-choice button.theme-option').filter({ hasText: 'English' }).click();
  // The footer button flips without a reload (applied-instantly contract).
  await expect(page.locator('.footer-settings-btn', { hasText: 'Settings' })).toContainText('Settings');

  await page.locator('.lang-choice button.theme-option').filter({ hasText: '简体中文' }).click();
  await expect(page.locator('.footer-settings-btn', { hasText: '设置' })).toContainText('设置');
});

test('the dark theme choice toggles the html class', async ({ page }) => {
  await openChat(page);
  await openSettings(page);
  await gotoSettingsSection(page, '外观');

  await page.locator('.theme-choice button.theme-option').filter({ hasText: '深色' }).click();
  await expect(page.locator('html')).toHaveClass(/dark/);

  await page.locator('.theme-choice button.theme-option').filter({ hasText: '浅色' }).click();
  await expect(page.locator('html')).not.toHaveClass(/dark/);
});

test('the palette switches the permission mode through the API', async ({ page }) => {
  await openChat(page);

  await page.keyboard.press('Control+k');
  const input = page.locator('input.w-palette-input');
  await expect(input).toBeVisible();
  await input.fill('切换到 计划');
  await page.locator('.w-palette-item').filter({ hasText: '切换到 计划' }).first().click();

  await expect(page.locator('[data-testid="mode-chip"]')).toContainText('计划');
  await expect
    .poll(
      async () => {
        const res = await fetch(`${base}/api/agent`);
        return ((await res.json()) as { permission_mode?: string }).permission_mode;
      },
      { timeout: 15_000 },
    )
    .toBe('plan');

  // Back to the default, and the palette's settings entry opens the panel.
  await page.keyboard.press('Control+k');
  await expect(input).toBeVisible();
  await input.fill('切换到 默认');
  await page.locator('.w-palette-item').filter({ hasText: '切换到 默认' }).first().click();
  await expect(page.locator('[data-testid="mode-chip"]')).toContainText('默认');

  await page.keyboard.press('Control+k');
  await expect(input).toBeVisible();
  await input.fill('打开设置');
  await page.locator('.w-palette-item').filter({ hasText: '打开设置' }).first().click();
  await expect(page.locator('.settings-card')).toBeVisible();
});
