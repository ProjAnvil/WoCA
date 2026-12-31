import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { runtimeDir } from '../../fixtures/paths';

// The inline task list card (the TodoWrite tool's chat-flow counterpart of
// Codex's update_plan card) against a REAL `woca serve` binary. Pins the
// acceptance spine of the track:
//
//   P1 — a run calling TodoWrite renders the task card (not the generic tool
//        card) at the tool call's position, checklist rows from the
//        structured args (nothing parsed from the result text), and the
//        tool's state is visible in the activity snapshot too;
//   P3 — reload parity: the card re-derives from the persisted transcript
//        and renders identically.
//
// Dedicated instance + scripted model: same isolation rationale as
// appcard.spec.ts (provider PUT is server-global). The scripted model's
// first streaming turn emits the TodoWrite tool call with a 3-item todos
// array; the second answers in prose.

const PROMPT = 'TODO-CARD lay out the fix plan';
const REPLY_MARKER = 'the plan is tracked above';

// The scripted list: one completed, one in progress (active_form leads),
// one pending — every rendered state in one card.
const TODOS = [
  { content: 'Inventory the parser edge cases', status: 'completed' },
  { content: 'Wire the fallback branch', status: 'in_progress', active_form: 'Wiring the fallback branch' },
  { content: 'Cover it in the regression spec', status: 'pending' },
];

let modelServer: http.Server | undefined;
let modelURL = '';
let serve: DedicatedServe | undefined;
let base = '';
let ws = '';
let sessionId = '';

function chunk(delta: Record<string, unknown>, finish: string | null): string {
  return (
    'data: ' +
    JSON.stringify({
      id: 'chatcmpl-todocard',
      object: 'chat.completion.chunk',
      choices: [{ index: 0, delta, finish_reason: finish }],
    }) +
    '\n\n'
  );
}

// The dedicated serve answers /api/health from the moment its port binds,
// but every other route 503s with {"error":"starting"} until the built
// server is swapped in (internal/servefront/bind.go). The fixture's health
// probe can win that race, so the settings PUT retries through the
// starting window instead of failing the suite — a persistent 503 with a
// different body still fails fast.
async function putSettings(body: string): Promise<void> {
  const deadline = Date.now() + 30_000;
  for (;;) {
    const res = await fetch(`${base}/api/settings`, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body,
    });
    if (res.ok) return;
    const text = await res.text();
    if (res.status === 503 && text.includes('"starting"') && Date.now() < deadline) {
      await new Promise((r) => setTimeout(r, 200));
      continue;
    }
    throw new Error(`settings PUT failed: ${res.status} ${text}`);
  }
}

test.beforeAll(async () => {
  // The scripted model: first streaming turn = TodoWrite tool call, second
  // = prose; non-stream calls (title summarizer) answer short.
  let streamed = 0;
  modelServer = http.createServer((req, res) => {
    if (!req.url?.includes('/chat/completions')) {
      res.writeHead(404).end();
      return;
    }
    const parts: Buffer[] = [];
    req.on('data', (b: Buffer) => parts.push(b));
    req.on('end', () => {
      let stream = true;
      try {
        stream = (JSON.parse(Buffer.concat(parts).toString('utf8')) as { stream?: boolean }).stream === true;
      } catch {
        stream = true;
      }
      if (!stream) {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(
          JSON.stringify({
            id: 'chatcmpl-todocard',
            object: 'chat.completion',
            choices: [{ index: 0, message: { role: 'assistant', content: 'Fix plan' }, finish_reason: 'stop' }],
          }),
        );
        return;
      }
      streamed++;
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      if (streamed === 1) {
        res.write(
          chunk(
            {
              role: 'assistant',
              tool_calls: [
                {
                  id: 'call-todo-e2e',
                  type: 'function',
                  function: {
                    name: 'TodoWrite',
                    arguments: JSON.stringify({ todos: TODOS }),
                  },
                },
              ],
            },
            'tool_calls',
          ),
        );
      } else {
        res.write(chunk({ role: 'assistant', content: `Done — ${REPLY_MARKER}.` }, null));
        res.write(chunk({}, 'stop'));
      }
      res.end('data: [DONE]\n\n');
    });
  });
  await new Promise<void>((resolve) => modelServer!.listen(0, '127.0.0.1', resolve));
  const addr = modelServer!.address();
  if (!addr || typeof addr !== 'object') throw new Error('fake model has no address');
  modelURL = `http://127.0.0.1:${addr.port}`;

  serve = await startDedicatedServe('todocard');
  base = serve.base;

  await putSettings(
    JSON.stringify({
      provider: 'openai',
      model: 'gpt-e2e',
      openai_base_url: `${modelURL}/v1`,
      openai_api_key: 'e2e-key',
    }),
  );
  const perms = await fetch(`${base}/api/agent/permissions`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ mode: 'bypassPermissions' }),
  });
  if (!perms.ok) throw new Error(`permissions POST failed: ${perms.status}`);

  ws = path.join(runtimeDir, 'todocard', `ws-${process.pid}-${Date.now()}`);
  fs.mkdirSync(ws, { recursive: true });
  const seed = await fetch(`${base}/api/sessions`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ workspace: ws }),
  });
  if (!seed.ok) throw new Error(`session seed failed: ${seed.status}`);
  const seeded = (await seed.json()) as { session_id: string; workspace: string };
  sessionId = seeded.session_id;

  const run = await fetch(`${base}/api/runs`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ session_id: sessionId, prompt: PROMPT, workspace: ws }),
  });
  if (!run.ok) throw new Error(`seed run failed: ${run.status}`);

  const deadline = Date.now() + 30_000;
  for (;;) {
    const res = await fetch(`${base}/api/sessions/${sessionId}`);
    const { messages } = (await res.json()) as { messages: Array<{ content?: string }> };
    if (messages.some((m) => (m.content ?? '').includes(REPLY_MARKER))) break;
    if (Date.now() > deadline) throw new Error('seeded run never persisted its reply');
    await new Promise((r) => setTimeout(r, 200));
  }
  // The tool must have actually landed its list (P1's state half): the
  // activity snapshot carries the same todos the card renders from.
  const act = await fetch(`${base}/api/sessions/${sessionId}/activity`);
  if (!act.ok) throw new Error(`activity fetch failed: ${act.status}`);
  const snapshot = (await act.json()) as { todos: { items: unknown[] } };
  if (snapshot.todos.items.length !== TODOS.length) {
    throw new Error(`TodoWrite never landed its list (activity shows ${snapshot.todos.items.length})`);
  }
});

test.afterAll(async () => {
  if (serve) {
    await stopDedicatedServe(serve);
  }
  if (modelServer) {
    modelServer.closeAllConnections?.();
    await new Promise<void>((r) => modelServer!.close(() => r()));
  }
});

async function openChat(page: Page): Promise<void> {
  await pinLocale(page);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(base);
  await expect(page.locator('.message.user').first()).toContainText('TODO-CARD');
  await expect(page.locator('.message.assistant .markdown-body')).toContainText(REPLY_MARKER);
}

/** Expands the (collapsed) task card and returns the card locator. */
async function expandCard(page: Page) {
  const card = page.locator('.todo-card');
  await expect(card).toBeVisible();
  // The checklist rides the structured args: the localized type label, not
  // the tool name — the generic tool card must never appear for this name.
  await expect(card.locator('.w-collapse-title')).toHaveText('任务');
  await expect(page.locator('.tool-args')).toHaveCount(0);
  // A done card mounts collapsed (the reloaded posture); expand for the
  // checklist body.
  await card.locator('.w-collapse-head').click();
  return card;
}

test('the task card renders the args as a checklist at the call position', async ({ page }) => {
  await openChat(page);
  const card = await expandCard(page);

  // The checklist is the args' todos — every row, in order, with the
  // in-progress row leading with its active_form.
  const rows = card.locator('.todo-row');
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toContainText('Inventory the parser edge cases');
  await expect(rows.nth(1)).toContainText('Wiring the fallback branch');
  await expect(rows.nth(2)).toContainText('Cover it in the regression spec');

  // Settled header: progress meta over the completed rows, check icon (the
  // failure shape never mounts here — failed calls fall back to the
  // generic tool card).
  await expect(card.locator('.w-collapse-meta')).toHaveText('已完成 1/3');
  await expect(card.locator('.tool-status-ok')).toBeVisible();
  await expect(card.locator('.tool-status-err')).toHaveCount(0);
});

test('reload parity: the card re-derives from the transcript and renders again', async ({ page }) => {
  await openChat(page);
  await page.reload();
  const card = await expandCard(page);
  await expect(card.locator('.todo-row')).toHaveCount(3);
  await expect(card.locator('.todo-row').nth(1)).toContainText('Wiring the fallback branch');
  await expect(page.locator('.tool-args')).toHaveCount(0);
});
