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
// with the summary text as the body. The manual /compact command gets the
// same card live (its report streams as the machine tag) and keeps it across
// a reload (the tag persists as the command turn's AI message), with or
// without free-text instructions. Dedicated instance: the threshold flag and
// the provider slot are server-global. Assertions use class selectors and
// zh-CN strings.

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
    if ((first?.content ?? '').startsWith('You are performing a context compaction')) return plainReply(SUMMARY);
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

/** Cards under the localized compaction title. A collapsed card's body is
 *  not in the DOM (ChatItemView gates it on the open state), so callers
 *  filter by title and expand before matching body text. */
function compactCards(page: Page) {
  return page.locator('.w-collapse-card').filter({ hasText: '上下文已压缩' });
}

/** Lands two short turns (far under the 1500-token auto threshold) so the
 *  session holds a compactable history for the manual command. */
async function seedTwoShortTurns(page: Page, base: string, sid: string) {
  for (let i = 1; i <= 2; i++) {
    await page.locator('.chat-input textarea').fill(`manual turn ${i}: a short landed exchange`);
    await page.keyboard.press('Enter');
    await turnLanded(page, base, sid, i * 2, 60_000);
  }
}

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

test('manual /compact typed into the composer renders the report card live and after reload', async ({ page }) => {
  const ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  const sid = await newSessionInGroup(page, ws);
  await seedTwoShortTurns(page, base, sid);

  await page.locator('.chat-input textarea').fill('/compact');
  // The "/" autocomplete popup opens on the bare command word and Enter
  // would accept it — dismiss the popup so Enter submits instead.
  await page.keyboard.press('Escape');
  await page.keyboard.press('Enter');

  // The command shows as the user bubble; the report (a streamed machine
  // tag diverted to the notice) renders as the compacted-context card — the
  // only card under the title in the live view.
  await expect(page.locator('.message.user .message-bubble').filter({ hasText: '/compact' })).toBeVisible();
  const card = compactCards(page);
  await expect(card).toHaveCount(1, { timeout: 60_000 });
  await card.locator('.w-collapse-head').click();
  await expect(card.locator('.tool-output')).toContainText('本次运行之前的对话已替换为摘要');
  // The command run completes (the stop button goes away), and its save
  // lands (the terminal SSE event fires just before the server persists —
  // reloading earlier would race the save and show the stale transcript).
  await expect(page.locator('.chat-input .send-btn.stop')).toBeHidden({ timeout: 60_000 });
  await expect
    .poll(
      async () =>
        (((await (await page.request.get(`${base}/api/sessions/${sid}`)).json()) as { messages?: unknown[] }).messages ?? [])
          .length,
      { timeout: 30_000 },
    )
    .toBeGreaterThanOrEqual(5);

  // Reload: the transcript holds TWO cards under the title — the persisted
  // summary and the report persisted as the command turn's AI message.
  // Expand both and tell them apart by body.
  await page.reload();
  await expect(page.locator('aside.sidebar')).toBeVisible();
  const restored = compactCards(page);
  await expect(restored).toHaveCount(2, { timeout: 30_000 });
  for (let i = 0; i < 2; i++) await restored.nth(i).locator('.w-collapse-head').click();
  await expect(restored.filter({ hasText: '本次运行之前的对话已替换为摘要' })).toHaveCount(1);
  await expect(restored.filter({ hasText: SUMMARY })).toHaveCount(1);
});

test('/compact with instructions focuses the summarizer and persists the args', async ({ page }) => {
  const ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  const sid = await newSessionInGroup(page, ws);
  await seedTwoShortTurns(page, base, sid);

  const requestsBefore = model!.requests.length;
  await page.locator('.chat-input textarea').fill('/compact e2e focus directive');
  await page.keyboard.press('Enter');
  await expect(page.locator('.chat-input .send-btn.stop')).toBeHidden({ timeout: 60_000 });
  await expect(compactCards(page)).toHaveCount(1, { timeout: 30_000 });

  // The scripted summarizer received the focus directive as a trailing
  // "Focus the summary on:" line of its prompt.
  const directiveSeen = model!.requests.slice(requestsBefore).some((reqs) => {
    const prompt = reqs.find((m) => m.role === 'user')?.content ?? '';
    return prompt.startsWith('You are performing a context compaction') && prompt.includes('Focus the summary on: e2e focus directive');
  });
  expect(directiveSeen).toBe(true);

  // The persisted command turn keeps its arguments.
  const resp = await page.request.get(`${base}/api/sessions/${sid}`);
  const body = (await resp.json()) as { messages?: Array<{ role?: string; content?: string }> };
  const humans = (body.messages ?? []).filter((m) => m.role === 'human');
  expect(humans[humans.length - 1]?.content).toBe('/compact e2e focus directive');
});
