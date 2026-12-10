import fs from 'node:fs';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { repoRoot } from '../../fixtures/paths';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { startScriptedModel, plainReply, type ScriptedModel } from '../../fixtures/scriptedModel';
import { configureModel, seedWorkspace, newSessionInGroup, turnLanded } from '../../fixtures/personal';

// Form 1 — the /btw side-question channel: asked from the composer's "/btw "
// prefix, answered by the same agent, NEVER persisted into the transcript,
// and reachable from the command palette too. Dedicated instance (the spec
// reconfigures the provider slot); the model is the scripted SSE stand-in.
// Assertions use class selectors and zh-CN strings (the suite pins locale).

let serve: DedicatedServe | undefined;
let model: ScriptedModel | undefined;
let base = '';
let wsDir = '';

test.beforeAll(async () => {
  model = await startScriptedModel((messages) => {
    // The side question rides as the newest user message; the transcript
    // history (with the main markers) sits ahead of it.
    const last = [...messages].reverse().find((m) => m.role === 'user');
    if ((last?.content ?? '').includes('BTW-SIDE')) return plainReply('BTW-SIDE-ANSWER marker');
    return plainReply('BTW-MAIN-ANSWER marker');
  });
  serve = await startDedicatedServe('btw');
  base = serve.base;
  await configureModel(base, model.url);
  wsDir = fs.mkdtempSync(path.join(repoRoot, 'e2e', '.runtime', 'btw', 'ws-'));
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

/** A session in this spec's throwaway workspace, with one landed main turn.
 *  The page reload after seeding is what surfaces the workspace's sidebar
 *  group (the sidebar read its list before the workspace existed). */
async function sessionWithMainTurn(page: Page): Promise<string> {
  const ws = await seedWorkspace(base, wsDir);
  await page.reload();
  await expect(page.locator('aside.sidebar')).toBeVisible();
  const sid = await newSessionInGroup(page, ws);
  await page.locator('.chat-input textarea').fill('main question BTW-MAIN');
  await page.keyboard.press('Enter');
  await turnLanded(page, base, sid, 2);
  await expect(page.locator('.message.assistant .message-bubble')).toHaveText(/BTW-MAIN-ANSWER/);
  return sid;
}

test('a /btw question is answered in the panel and never persisted', async ({ page }) => {
  const sid = await sessionWithMainTurn(page);

  const btwPosted = page.waitForRequest((r) => /\/api\/sessions\/[^/]+\/btw$/.test(r.url()));
  await page.locator('.chat-input textarea').fill('/btw side question BTW-SIDE');
  await page.keyboard.press('Enter');
  const req = await btwPosted;
  // The client must hit the /btw route (once /side-runs — a path the server
  // never mounted, so every panel ask 404'd).
  expect(req.url()).toBe(`${base}/api/sessions/${sid}/btw`);
  expect(req.method()).toBe('POST');

  const panel = page.locator('aside.btw-panel');
  await expect(panel).toBeVisible();
  await expect(panel.locator('.btw-entry.user')).toHaveText(/BTW-SIDE/);
  await expect(panel.locator('.btw-entry.assistant')).toHaveText(/BTW-SIDE-ANSWER/, { timeout: 30_000 });

  // The side exchange never lands in the transcript: the API copy keeps only
  // the main turn, and no bubble carries the side markers.
  const messages = (await (await fetch(`${base}/api/sessions/${sid}`)).json()) as {
    messages: Array<{ role?: string; content?: string }>;
  };
  const flat = messages.messages.map((m) => m.content ?? '').join('\n');
  expect(flat).toContain('BTW-MAIN');
  expect(flat).not.toContain('BTW-SIDE');
  await expect(page.locator('.message-bubble').filter({ hasText: 'BTW-SIDE' })).toHaveCount(0);
});

test('the command palette opens the panel', async ({ page }) => {
  await sessionWithMainTurn(page);

  await page.keyboard.press('Control+k');
  const input = page.locator('input.w-palette-input');
  await expect(input).toBeVisible();
  await input.fill('btw');
  const item = page.locator('.w-palette-item').filter({ hasText: '打开 /btw 旁路问答' });
  await expect(item).toBeVisible();
  await item.click();

  await expect(page.locator('aside.btw-panel')).toBeVisible();
  await expect(page.locator('aside.btw-panel .btw-hint')).toBeVisible();
});
