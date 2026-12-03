import fs from 'node:fs';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { repoRoot } from '../../fixtures/paths';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { startScriptedModel, plainReply, type ScriptedModel } from '../../fixtures/scriptedModel';
import { configureModel, seedWorkspace, newSessionInGroup, turnLanded } from '../../fixtures/personal';

// Form 1 — auto-compaction in the real UI: three ~700-word turns overflow a
// 1500-token --auto-compact threshold, so the third run starts by summarizing
// the conversation ahead of its own model request. The live notice renders as
// the compacted-context collapse card (zh title asserted below); after a
// reload the persisted summary system message renders under the same title
// with the summary text as the body. Dedicated instance: the threshold flag
// and the provider slot are server-global. Assertions use class selectors
// and zh-CN strings.

const SUMMARY = 'e2e summary: the user recited word lists; nothing else happened.';
const WORDS = 'alpha bravo charlie delta echo foxtrot golf hotel india juliet ';
/** ~700 words ≈ 900+ estimated tokens — two landed turns put the history
 *  estimate past the 1500-token threshold, so run 3 must compact first. */
const BIG_TURN = WORDS.repeat(70);

let serve: DedicatedServe | undefined;
let model: ScriptedModel | undefined;
let base = '';
let wsDir = '';

test.beforeAll(async () => {
  model = await startScriptedModel((messages) => {
    // The summarizer's request opens with its own fixed prompt; everything
    // else is conversation. Both stream (the summarizer shares the
    // conversation's transport).
    const first = messages.find((m) => m.role === 'user');
    if ((first?.content ?? '').startsWith('Summarize this conversation')) return plainReply(SUMMARY);
    return plainReply('turn acknowledged');
  });
  serve = await startDedicatedServe('compaction', ['--auto-compact', '1500']);
  base = serve.base;
  await configureModel(base, model.url);
  wsDir = fs.mkdtempSync(path.join(repoRoot, 'e2e', '.runtime', 'compaction', 'ws-'));
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
  await model?.close();
});

test.beforeEach(async ({ page }) => {
  await pinLocale(page);
});

test('auto-compaction swaps the history for a summary card, on screen and after reload', async ({ page }) => {
  const ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  const sid = await newSessionInGroup(page, ws);

  // Two big turns land normally (no compaction yet at their run starts).
  for (let i = 1; i <= 2; i++) {
    await page.locator('.chat-input textarea').fill(`turn ${i} ${BIG_TURN}`);
    await page.keyboard.press('Enter');
    await turnLanded(page, base, sid, i * 2, 60_000);
  }

  // Turn 3: the history estimate is past 1500 tokens, so this run compacts
  // before its own model request. The live notice is the collapse card.
  await page.locator('.chat-input textarea').fill(`turn 3 ${BIG_TURN}`);
  await page.keyboard.press('Enter');
  const card = page.locator('.w-collapse-card').filter({ hasText: '上下文已压缩' });
  await expect(card).toBeVisible({ timeout: 60_000 });
  await card.locator('.w-collapse-head').click();
  await expect(card.locator('.tool-output')).toContainText('本次运行之前的对话已替换为摘要');

  // The run itself still completes on top of the compacted history. (Its
  // transcript-message count cannot be asserted — compaction already
  // replaced the earlier messages — so the composer's stop button going
  // away is the completion signal.)
  await expect(page.locator('.chat-input .send-btn.stop')).toBeHidden({ timeout: 60_000 });

  // Reload: the persisted summary system message renders under the same
  // title, its body is the summarizer's text (marker stripped).
  await page.reload();
  await expect(page.locator('aside.sidebar')).toBeVisible();
  const persisted = page.locator('.w-collapse-card').filter({ hasText: '上下文已压缩' });
  await expect(persisted).toBeVisible({ timeout: 30_000 });
  await persisted.locator('.w-collapse-head').click();
  await expect(persisted.locator('.tool-output')).toHaveText(SUMMARY);
});
