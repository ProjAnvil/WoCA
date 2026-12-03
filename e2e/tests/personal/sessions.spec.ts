import fs from 'node:fs';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { repoRoot } from '../../fixtures/paths';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { startScriptedModel, plainReply, type ScriptedModel } from '../../fixtures/scriptedModel';
import { configureModel, seedWorkspace, newSessionInGroup } from '../../fixtures/personal';

// Form 1 — sidebar session deletion: the trash affordance on a row, the
// confirm dialog (cancel keeps the row, confirm deletes), and the API copy
// following (list without the id, the session's messages emptied). Dedicated
// instance (provider slot); scripted model so the sessions have landed turns.
// Assertions use class selectors and zh-CN strings.

let serve: DedicatedServe | undefined;
let model: ScriptedModel | undefined;
let base = '';
let wsDir = '';

test.beforeAll(async () => {
  model = await startScriptedModel(() => plainReply('sessions spec reply'));
  serve = await startDedicatedServe('sessions');
  base = serve.base;
  await configureModel(base, model.url);
  wsDir = fs.mkdtempSync(path.join(repoRoot, 'e2e', '.runtime', 'sessions', 'ws-'));
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
  await model?.close();
});

test.beforeEach(async ({ page }) => {
  await pinLocale(page);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
});

/** Two sessions in the throwaway workspace; prints both ids. The reload
 *  after seeding surfaces the workspace's sidebar group. */
async function twoSessions(page: Page): Promise<[string, string]> {
  const ws = await seedWorkspace(base, wsDir);
  await page.reload();
  await expect(page.locator('aside.sidebar')).toBeVisible();
  const a = await newSessionInGroup(page, ws);
  const b = await newSessionInGroup(page, ws);
  return [a, b];
}

test('cancel keeps the session, confirm deletes it everywhere', async ({ page }) => {
  const [, doomed] = await twoSessions(page);
  const row = page.locator('.session-row').filter({
    has: page.locator(`.session-item[data-sid="${doomed}"]`),
  });
  await expect(row).toBeVisible();

  // Cancel: the dialog closes, the row stays.
  await row.locator('.session-del').click();
  const dialog = page.locator('.w-confirm');
  await expect(dialog).toBeVisible();
  await dialog.locator('.w-confirm-actions button').nth(0).click();
  await expect(dialog).toBeHidden();
  await expect(row).toBeVisible();

  // Confirm: the row disappears from the sidebar...
  await row.locator('.session-del').click();
  await expect(dialog).toBeVisible();
  await dialog.locator('.w-confirm-actions button').nth(1).click();
  await expect(dialog).toBeHidden();
  await expect(row).toHaveCount(0);

  // ...and from the API: the list drops the id, the session's transcript
  // is emptied.
  await expect
    .poll(
      async () => {
        const list = (await (await fetch(`${base}/api/sessions`)).json()) as Array<{ id?: string }>;
        return list.some((s) => s.id === doomed);
      },
      { timeout: 15_000 },
    )
    .toBe(false);
  const after = (await (await fetch(`${base}/api/sessions/${doomed}`)).json()) as {
    messages?: Array<{ role?: string }>;
  };
  expect(after.messages ?? []).toEqual([]);
});
