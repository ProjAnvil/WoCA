import fs from 'node:fs';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { repoRoot } from '../../fixtures/paths';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { startScriptedModel, plainReply, type ScriptedModel } from '../../fixtures/scriptedModel';
import { configureModel, seedWorkspace, newSessionInGroup } from '../../fixtures/personal';

// Form 1 — goal mode in the real UI, both entries: the goal panel (objective
// + max-cycles form, started, status badge) and the composer's /goal command
// (client-intercepted, server-executed without a model turn). The scripted
// model completes the goal on the first evaluation: the goal verdict ask is
// NON-streaming (the one remaining non-streaming caller — StructuredCaller),
// so the fixture's non-streaming hook answers it with the verdict JSON.

const VERDICT = JSON.stringify({
  verdict: 'complete',
  confidence: 0.95,
  evidence: 'e2e: the scripted evidence',
  gaps: '',
  next_step: 'none',
});

let serve: DedicatedServe | undefined;
let model: ScriptedModel | undefined;
let base = '';
let wsDir = '';

test.beforeAll(async () => {
  model = await startScriptedModel(
    () => plainReply('goal cycle reply'),
    (messages) => {
      // The verdict ask — forced tool call or prompt-guided — carries the
      // harness's fixed instruction; everything else non-streaming is a
      // summarizer we do not care about.
      if (messages.some((m) => (m.content ?? '').includes('Respond with ONLY a JSON object'))) return VERDICT;
      return 'unrelated';
    },
  );
  serve = await startDedicatedServe('goal');
  base = serve.base;
  await configureModel(base, model.url);
  wsDir = fs.mkdtempSync(path.join(repoRoot, 'e2e', '.runtime', 'goal', 'ws-'));
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
  await model?.close();
});

test.beforeEach(async ({ page }) => {
  await pinLocale(page);
});

/** The goal panel, opened through the palette (no goal chip exists yet). */
async function openGoalPanel(page: Page) {
  await page.keyboard.press('Control+k');
  const input = page.locator('input.w-palette-input');
  await expect(input).toBeVisible();
  await input.fill('goal');
  await page.locator('.w-palette-item').filter({ hasText: '打开 Goal 面板' }).click();
  await expect(page.locator('.goal-card')).toBeVisible();
}

test('the panel form starts a one-cycle goal that completes', async ({ page }) => {
  const ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  await newSessionInGroup(page, ws);

  await openGoalPanel(page);
  await page.locator('.goal-objective-input').fill('keep the e2e workspace tidy');
  await page.locator('.goal-budget-row label input[type="number"]').first().fill('1');
  await page.locator('button.goal-btn.primary').click();

  // One cycle + the scripted complete verdict → the badge flips to complete.
  await expect(page.locator('.goal-status.s-complete')).toBeVisible({ timeout: 60_000 });
});

test('a /goal command from the composer arms the goal chip', async ({ page }) => {
  const ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  await newSessionInGroup(page, ws);

  // The composer intercepts /goal (matched with whitespace or end — never
  // mid-word) and runs it server-side; the chip that follows is the goal's
  // entry point from the chat surface.
  await page.locator('.chat-input textarea').fill('/goal answer everything in one line');
  await page.keyboard.press('Enter');
  const chip = page.locator('.goal-chip');
  await expect(chip).toBeVisible({ timeout: 30_000 });
  await expect(chip).toContainText('answer everything in one line');

  await chip.click();
  await expect(page.locator('.goal-card')).toBeVisible();
});
