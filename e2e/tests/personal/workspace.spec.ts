import fs from 'node:fs';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { repoRoot } from '../../fixtures/paths';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { startScriptedModel, plainReply, type ScriptedModel } from '../../fixtures/scriptedModel';
import { configureModel, seedWorkspace, newSessionInGroup } from '../../fixtures/personal';

// Form 1 — the right-hand workspace surface: the panel toggle, the file
// tree of the seeded workspace, the file preview on a tree click, the
// new-workspace dialog with its server-side folder browser, and the memory
// panel. Dedicated instance (provider slot); no run is needed — the model
// stands by only so the instance is fully configured.

let serve: DedicatedServe | undefined;
let model: ScriptedModel | undefined;
let base = '';
let wsDir = '';

test.beforeAll(async () => {
  model = await startScriptedModel(() => plainReply('workspace spec reply'));
  serve = await startDedicatedServe('workspace');
  base = serve.base;
  await configureModel(base, model.url);
  wsDir = fs.mkdtempSync(path.join(repoRoot, 'e2e', '.runtime', 'workspace', 'ws-'));
  // The tree and the preview read the workspace — seed it before any test.
  fs.writeFileSync(path.join(wsDir, 'README.md'), '# Workspace spec\n\nseeded README body E2E-WS\n');
  fs.mkdirSync(path.join(wsDir, 'src'), { recursive: true });
  fs.writeFileSync(path.join(wsDir, 'src', 'main.go'), 'package main\n\nfunc main() {}\n');
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
  await model?.close();
});

test.beforeEach(async ({ page }) => {
  await pinLocale(page);
});

test('panel toggle, tree, preview, folder browser, memory panel', async ({ page }) => {
  const ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  const sid = await newSessionInGroup(page, ws);
  // Select the new session explicitly: the shell's own startup session (the
  // serve startup directory) can hold the active slot, and the tree follows
  // the ACTIVE session's workspace — not the one the + button created in.
  await page.locator(`.session-item[data-sid="${sid}"]`).click();
  await expect(page.locator(`.session-item[data-sid="${sid}"]`)).toHaveClass(/active/);

  // The right sidebar opens with the workspace tree of the active session.
  await page.locator('button.panel-toggle').click();
  const sidebar = page.locator('aside.right-sidebar');
  await expect(sidebar).toBeVisible();
  await expect(sidebar.locator('button.tree-row .tree-label').filter({ hasText: 'README.md' })).toBeVisible();
  await expect(sidebar.locator('button.tree-row .tree-label').filter({ hasText: 'src' })).toBeVisible();

  // The tree is lazy: expanding a directory fetches its listing and renders
  // the children (src/main.go) — the drill-down contract of
  // GET /api/workspace/children. Collapsing unmounts them again.
  await sidebar.locator('button.tree-row .tree-label').filter({ hasText: 'src' }).click();
  await expect(sidebar.locator('button.tree-row .tree-label').filter({ hasText: 'main.go' })).toBeVisible();
  await sidebar.locator('button.tree-row .tree-label').filter({ hasText: 'src' }).click();
  await expect(sidebar.locator('button.tree-row .tree-label').filter({ hasText: 'main.go' })).toHaveCount(0);

  // Clicking a file opens the preview with its name and body.
  await sidebar.locator('button.tree-row .tree-label').filter({ hasText: 'README.md' }).click();
  const preview = page.locator('.file-preview');
  await expect(preview.locator('.fp-title')).toContainText('README.md');
  await expect(preview.locator('.fp-body')).toContainText('seeded README body E2E-WS');

  // The new-workspace dialog's browse button opens the server-side folder
  // browser: breadcrumb + directory rows (directories only). The button is
  // located by its visible label (fs.browse) — the ws-dialog-browse class
  // was a css-less hook retired with the WButton migration.
  await page.locator('button[aria-label="新建工作区"]').first().click();
  await expect(page.locator('#ws-path-input')).toBeVisible();
  await page.getByRole('button', { name: '浏览文件夹…' }).click();
  const picker = page.locator('.folder-picker');
  await expect(picker).toBeVisible();
  await expect(picker.locator('.fp-row').first()).toBeVisible({ timeout: 30_000 });
  await expect(picker.locator('.fp-crumb').first()).toBeVisible();

  // Pick the first directory: the picker fills the path input and both the
  // picker and the dialog close — the dialog's overlay would otherwise
  // intercept the toolbar click. Then toggle the memory panel.
  await picker.locator('.fp-pick').first().click();
  await expect(picker).toHaveCount(0);
  await expect(page.locator('.ws-dialog')).toHaveCount(0);
  await page.locator('button.mem-toggle').click();
  await expect(page.locator('.memory-card')).toBeVisible({ timeout: 30_000 });
});
