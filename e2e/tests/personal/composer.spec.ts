import fs from 'node:fs';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { repoRoot } from '../../fixtures/paths';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { startScriptedModel, plainReply, reasoningReply, type ScriptedModel } from '../../fixtures/scriptedModel';
import { configureModel, seedWorkspace, newSessionInGroup } from '../../fixtures/personal';

// Form 1 — the composer's own surfaces: the "/" skill autocomplete, the
// permission-mode chip popover, the context-usage popover (needs one landed
// turn), the reasoning collapse card (delta.reasoning_content folding), and
// the image attachment tray (image accepted, non-image rejected, the upload
// riding POST /api/runs and rendering in the sent bubble). Dedicated
// instance (provider slot); scripted model routes on the newest user marker.

/** 1×1 transparent PNG. */
const DOT_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==',
  'base64',
);

let serve: DedicatedServe | undefined;
let model: ScriptedModel | undefined;
let base = '';
let wsDir = '';

test.beforeAll(async () => {
  model = await startScriptedModel((messages) => {
    const last = [...messages].reverse().find((m) => m.role === 'user');
    const text = last?.content ?? '';
    if (text.includes('REASONING-ASK')) {
      return reasoningReply('e2e reasoning trace E2E-REASONING', 'e2e final answer E2E-DONE');
    }
    return plainReply('composer spec reply');
  });
  serve = await startDedicatedServe('composer');
  base = serve.base;
  // A window-recognized model name: the context popover asserts the window
  // bar, which only renders when ContextWindowFor knows the model.
  await configureModel(base, model.url, 'bypassPermissions', 'gpt-4o-e2e');
  wsDir = fs.mkdtempSync(path.join(repoRoot, 'e2e', '.runtime', 'composer', 'ws-'));
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
  await model?.close();
});

test.beforeEach(async ({ page }) => {
  await pinLocale(page);
  const ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  await newSessionInGroup(page, ws);
});

test('"/" lists skills including /compact', async ({ page }) => {
  await page.locator('.chat-input textarea').click();
  await page.locator('.chat-input textarea').fill('/');
  const popup = page.locator('.ac-popup');
  await expect(popup).toBeVisible();
  const compact = popup.locator('.ac-item').filter({ hasText: '/compact' }).first();
  await expect(compact.locator('.ac-name')).toBeVisible();
  // The description carries the [instructions] hint (the server's slash
  // command table; descriptions stay English regardless of the locale).
  await expect(compact.locator('.ac-desc')).toContainText('(/compact [instructions])');
});

test('the mode chip opens the permission popover and switches to plan', async ({ page }) => {
  const chip = page.locator('[data-testid="mode-chip"]');
  await chip.click();
  const pop = page.locator('.ctl-pop');
  await expect(pop).toBeVisible();
  await pop.locator('button.ctl-opt').filter({ hasText: '计划' }).click();
  await expect(chip).toContainText('计划');
  // Back to the default so later tests of this instance start clean.
  await chip.click();
  await page.locator('.ctl-pop button.ctl-opt').filter({ hasText: '默认' }).click();
  await expect(chip).toContainText('默认');
});

test('the context chip opens the usage breakdown after a turn', async ({ page }) => {
  await page.locator('.chat-input textarea').fill('plain turn for context');
  await page.keyboard.press('Enter');
  await expect(page.locator('.chat-input .send-btn.stop')).toBeHidden({ timeout: 30_000 });

  // The chip stays disabled until the transcript holds items; then the
  // popover carries the window bar and the per-category rows.
  const ctxChip = page.locator('.ctl-chip').filter({ hasText: '上下文' });
  await expect(ctxChip).toBeEnabled();
  await ctxChip.click();
  const pop = page.locator('.ctx-pop');
  await expect(pop).toBeVisible();
  await expect(pop.locator('.ctx-bar')).toBeVisible();
  await expect(pop.locator('.ctx-cat').first()).toBeVisible();
});

test('a reasoning stream folds into the thinking card', async ({ page }) => {
  await page.locator('.chat-input textarea').fill('think hard REASONING-ASK');
  await page.keyboard.press('Enter');

  const done = page.locator('.message.assistant .message-bubble').filter({ hasText: 'E2E-DONE' });
  await expect(done).toBeVisible({ timeout: 30_000 });

  const card = page.locator('.stream-card').filter({ hasText: '思考过程' });
  await expect(card).toBeVisible();
  await card.locator('.w-collapse-head').click();
  await expect(card.locator('.reasoning-body')).toContainText('E2E-REASONING');
});

test('image attachments ride the run and render; non-images are rejected', async ({ page }) => {
  // A valid image parks in the tray.
  await page.locator('.chat-input input[type=file]').setInputFiles([
    { name: 'dot.png', mimeType: 'image/png', buffer: DOT_PNG },
  ]);
  await expect(page.locator('.attach-tray .attach-chip')).toContainText('dot.png');

  // A non-image never makes it in; the tray reports why.
  await page.locator('.chat-input input[type=file]').setInputFiles([
    { name: 'notes.txt', mimeType: 'text/plain', buffer: Buffer.from('not an image') },
  ]);
  await expect(page.locator('.attach-error')).toContainText('仅支持图片附件');

  // Sending carries the attachment on POST /api/runs and renders it on the
  // user bubble.
  const posted = page.waitForRequest((r) => r.method() === 'POST' && /\/api\/runs$/.test(r.url()));
  await page.locator('.chat-input textarea').fill('what is in this picture');
  await page.keyboard.press('Enter');
  const body = (await (await posted).postDataJSON()) as {
    attachments?: Array<{ name?: string; mime_type?: string }>;
  };
  expect(body.attachments?.[0]?.name).toBe('dot.png');
  expect(body.attachments?.[0]?.mime_type).toBe('image/png');
  await expect(page.locator('img.msg-attachment-img').first()).toBeVisible({ timeout: 30_000 });
});
