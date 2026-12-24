import fs from 'node:fs';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { repoRoot } from '../../fixtures/paths';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import {
  startScriptedModel,
  plainReply,
  toolCallsReply,
  toolCall,
  turnHasToolResults,
  type ScriptedModel,
} from '../../fixtures/scriptedModel';
import { configureModel, seedWorkspace, newSessionInGroup } from '../../fixtures/personal';

// Form 1 — the changes review surface end to end: a Write tool round lands
// a diff card, the done pill opens the review tab, the per-file rollback
// confirm empties it, and the server-side /undo command (run through the
// composer, never a model turn) clears a second change after a manual
// refresh. Dedicated instance (provider slot + bypassPermissions). Routing
// is per CURRENT turn (turnHasToolResults): each new user turn arms one
// Write; the tool-result follow-up answers with text.

let serve: DedicatedServe | undefined;
let model: ScriptedModel | undefined;
let base = '';
let wsDir = '';
let ws = '';
let arms = 0;

test.beforeAll(async () => {
  model = await startScriptedModel((messages) => {
    if (turnHasToolResults(messages)) return plainReply('file created');
    arms += 1;
    return toolCallsReply([toolCall('call_changes_1', 'Write', { file_path: `e2e-notes/${arms === 1 ? 'a' : 'b'}.txt`, content: 'changes spec seed\n' })]);
  });
  serve = await startDedicatedServe('changes');
  base = serve.base;
  await configureModel(base, model.url);
  wsDir = fs.mkdtempSync(path.join(repoRoot, 'e2e', '.runtime', 'changes', 'ws-'));
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
  await model?.close();
});

test.beforeEach(async ({ page }) => {
  await pinLocale(page);
});

/** Pending changes as the API reports them for this spec's workspace. */
async function apiChanges(): Promise<string[]> {
  const res = await fetch(`${base}/api/workspace/changes?workspace=${encodeURIComponent(ws)}`);
  const body = (await res.json()) as { files?: Array<{ path?: string }> };
  return (body.files ?? []).map((f) => f.path ?? '');
}

test('diff card → rollback confirm → empty state → /undo clears the next change', async ({ page }) => {
  ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  await newSessionInGroup(page, ws);

  // Turn 1: one Write lands one pending change; the done pill is its entry.
  // (Completion is watched on the changes API + the composer's stop button —
  // the transcript-message count of a tool round is not this spec's concern.)
  await page.locator('.chat-input textarea').fill('please create the first file');
  await page.keyboard.press('Enter');
  await expect
    .poll(async () => (await apiChanges()).join(','), { timeout: 60_000 })
    .toContain('e2e-notes/a.txt');
  await expect(page.locator('.chat-input .send-btn.stop')).toBeHidden({ timeout: 30_000 });
  await expect(page.locator('button.task-pill.pill-done')).toBeVisible({ timeout: 30_000 });

  await page.locator('button.task-pill.pill-done').click();
  const card = page.locator('.diff-card');
  await expect(card).toBeVisible();
  await expect(card.locator('.diff-path')).toContainText('e2e-notes/a.txt');

  // Per-file rollback asks, then empties the review.
  await card.locator('button.diff-rollback').click();
  const dialog = page.locator('.w-confirm');
  await expect(dialog).toBeVisible();
  await dialog.locator('.w-confirm-actions button').nth(1).click();
  await expect(page.locator('.changes-empty')).toContainText('本会话还没有变更');

  // Turn 2: another Write arms the next change...
  await page.locator('.chat-input textarea').fill('please create another file');
  await page.keyboard.press('Enter');
  await expect
    .poll(async () => (await apiChanges()).join(','), { timeout: 60_000 })
    .toContain('e2e-notes/b.txt');
  await expect(page.locator('.chat-input .send-btn.stop')).toBeHidden({ timeout: 30_000 });

  // ...and /undo (a server command — no model turn) clears it; the review
  // tab follows on the manual refresh. The send goes through the button:
  // "/undo" matches the builtin autocomplete, where Enter would ACCEPT the
  // popup item instead of submitting.
  await page.locator('.chat-input textarea').fill('/undo');
  await page.locator('.chat-input .send-btn').click();
  await expect
    .poll(async () => (await apiChanges()).length, { timeout: 30_000 })
    .toBe(0);
  await page.locator('.changes-toolbar .w-icon-btn').click();
  await expect(page.locator('.changes-empty')).toContainText('本会话还没有变更');
});
