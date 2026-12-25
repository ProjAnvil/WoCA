import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { test, expect } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { repoRoot } from '../../fixtures/paths';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { configureModel, seedWorkspace, newSessionInGroup, transcript } from '../../fixtures/personal';
import { chunk } from '../../fixtures/scriptedModel';

// Form 1 — the queued-message reorder wave. Steered input is
// server-authoritative and ID-addressed, so the composer's steering badge
// is now an editable list over GET /api/sessions/{id}/queue: drag to
// reorder (optimistic + POST, 409 re-reads), per-row remove (DELETE). The
// local parked queue (rich sends while busy) is an ordered list of its own
// that flushes in list order when the run idles. A slow scripted model
// keeps a run busy long enough to queue, drag-reorder and delete mid-run;
// the flushed order is asserted from the transcript. Dedicated instance
// (provider slot).

type Msg = { role?: string; content?: string };

const CHUNK_MS = 150;
const CHUNKS = 40; // ~6s busy window per slow run

/** 1×1 transparent PNG (the rich-send path's attachment). */
const DOT_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==',
  'base64',
);

function plainReply(text = 'queue spec reply'): string {
  return chunk({ role: 'assistant', content: text }, null) + chunk({}, 'stop') + 'data: [DONE]\n\n';
}

let serve: DedicatedServe | undefined;
let modelServer: http.Server | undefined;
let base = '';
let wsDir = '';
// The session beforeEach creates. Tests in one file run serially per
// worker (fullyParallel spreads FILES), so the handoff is safe.
let sid = '';

/** configureModel with a startup-race guard: a freshly spawned serve can
 *  answer /api/health a beat before its settings store wires (PUT answers
 *  503), so retry the configuration for a few seconds instead of failing. */
async function configureModelWithRetry(modelURL: string): Promise<void> {
  for (let attempt = 0; ; attempt++) {
    try {
      await configureModel(base, modelURL, 'bypassPermissions');
      return;
    } catch (e) {
      if (attempt >= 20) throw e;
      await new Promise((r) => setTimeout(r, 250));
    }
  }
}

test.beforeAll(async () => {
  // Slow streams for the marker turn (last user message carries the
  // marker, so the follow-up flushed/wake runs stay fast), plain replies
  // for everything else.
  modelServer = http.createServer((req, res) => {
    if (!req.url?.includes('/chat/completions')) {
      res.writeHead(404).end();
      return;
    }
    const parts: Buffer[] = [];
    req.on('data', (b: Buffer) => parts.push(b));
    req.on('end', () => {
      let stream = true;
      let slow = false;
      try {
        const body = JSON.parse(Buffer.concat(parts).toString('utf8')) as { messages?: Msg[]; stream?: boolean };
        stream = body.stream === true; // non-streaming callers omit the flag
        const users = (body.messages ?? []).filter((m) => m.role === 'user' || m.role === 'human');
        slow = (users.at(-1)?.content ?? '').includes('QUEUE-BUSY');
      } catch {
        slow = false;
      }
      if (!stream) {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(
          JSON.stringify({
            id: 'chatcmpl-e2e',
            object: 'chat.completion',
            model: 'gpt-e2e',
            choices: [{ index: 0, message: { role: 'assistant', content: 'unrelated' }, finish_reason: 'stop' }],
          }),
        );
        return;
      }
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      if (!slow) {
        res.end(plainReply());
        return;
      }
      let i = 0;
      let alive = true;
      const write = (data: string): void => {
        if (!alive || res.destroyed || res.writableEnded) return;
        try {
          res.write(data);
        } catch {
          alive = false;
        }
      };
      const timer = setInterval(() => {
        write(chunk({ content: `busy-delta-${i} ` }, null));
        i++;
        if (i >= CHUNKS) {
          clearInterval(timer);
          write(chunk({}, 'stop'));
          write('data: [DONE]\n\n');
          res.end();
        }
      }, CHUNK_MS);
      res.on('close', () => {
        if (!res.writableEnded) alive = false;
        clearInterval(timer);
      });
    });
  });
  await new Promise<void>((resolve, reject) => {
    modelServer!.once('error', reject);
    modelServer!.listen(0, '127.0.0.1', () => resolve());
  });
  const modelURL = `http://127.0.0.1:${(modelServer!.address() as { port: number }).port}`;

  serve = await startDedicatedServe('queue');
  base = serve.base;
  await configureModelWithRetry(modelURL);
  wsDir = fs.mkdtempSync(path.join(repoRoot, 'e2e', '.runtime', 'queue', 'ws-'));
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
  await new Promise<void>((r) => modelServer?.close(() => r()));
});

test.beforeEach(async ({ page }) => {
  await pinLocale(page);
  const ws = await seedWorkspace(base, wsDir);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();
  sid = await newSessionInGroup(page, ws);
});

/** Starts a slow run and waits for the composer to go busy. */
async function startBusyRun(page: import('@playwright/test').Page): Promise<void> {
  await page.locator('.chat-input textarea').fill('QUEUE-BUSY slow turn');
  await page.keyboard.press('Enter');
  await expect(page.locator('.chat-input .send-btn.stop')).toBeVisible();
}

test('steered messages list, drag-reorder and delete against the server queue', async ({ page }) => {
  expect(sid).toBeTruthy();
  await startBusyRun(page);

  // Steer two plain messages: both land server-side and the editable list
  // (rendered from the snapshot) shows both, in steer order.
  await page.locator('.chat-input textarea').fill('STEER-ONE alpha');
  await page.keyboard.press('Enter');
  await page.locator('.chat-input textarea').fill('STEER-TWO beta');
  await page.keyboard.press('Enter');

  const list = page.locator('.steering-badge');
  await expect(list).toBeVisible();
  const rows = list.locator('.queue-row');
  await expect(rows).toHaveText(['STEER-ONE alpha', 'STEER-TWO beta']);
  // Accessibility floor: the drag affordance is labelled.
  await expect(rows.nth(0).locator('.queue-drag')).toHaveAttribute('aria-label', '拖拽调整顺序');

  // Drag to swap them; the optimistic order renders immediately and the
  // server snapshot agrees.
  await rows.nth(0).dragTo(rows.nth(1));
  await expect(rows).toHaveText(['STEER-TWO beta', 'STEER-ONE alpha']);
  const snapped = await (
    await fetch(`${base}/api/sessions/${sid}/queue`)
  ).json();
  expect(snapped.map((x: { text: string }) => x.text)).toEqual(['STEER-TWO beta', 'STEER-ONE alpha']);

  // Delete one: the row disappears and the server snapshot drops it.
  await rows.nth(0).locator('.queue-btn').click();
  await expect(rows).toHaveText(['STEER-ONE alpha']);
  const after = await (
    await fetch(`${base}/api/sessions/${sid}/queue`)
  ).json();
  expect(after.map((x: { text: string }) => x.text)).toEqual(['STEER-ONE alpha']);
});

test('parked rich sends queue locally, drag-swap, and flush in list order', async ({ page }) => {
  expect(sid).toBeTruthy();
  await startBusyRun(page);

  // Rich sends (attachment rides) park locally instead of steering: two
  // rows, in send order. The tray wait matters: the composer reads files
  // into the tray via an async FileReader, so pressing Enter before the
  // chip lands would steer the bare text instead of parking it.
  const attachAndSend = async (text: string): Promise<void> => {
    await page.locator('.chat-input input[type=file]').setInputFiles([
      { name: 'dot.png', mimeType: 'image/png', buffer: DOT_PNG },
    ]);
    await expect(page.locator('.attach-tray .attach-chip')).toContainText('dot.png');
    await page.locator('.chat-input textarea').fill(text);
    await page.keyboard.press('Enter');
    // The park consumed the tray; only then is the next attach meaningful.
    await expect(page.locator('.attach-tray .attach-chip')).toBeHidden();
  };
  await attachAndSend('PARK-ONE first');
  await attachAndSend('PARK-TWO second');

  const badge = page.locator('.queue-badge');
  await expect(badge).toBeVisible();
  const rows = badge.locator('.queue-row');
  await expect(rows).toHaveText(['PARK-ONE first', 'PARK-TWO second']);

  // Drag to swap: a pure local reorder.
  await rows.nth(0).dragTo(rows.nth(1));
  await expect(rows).toHaveText(['PARK-TWO second', 'PARK-ONE first']);

  // The run ends and the parked list flushes in order — the transcript's
  // user turns land swapped, each its own run. (The transcript carries
  // langchain's "human" role; machine-tag injections never count as turns.)
  await expect
    .poll(
      async () =>
        (await transcript(base, sid))
          .filter(
            (m) =>
              (m.role === 'user' || m.role === 'human') &&
              !/^(<relevant-memory>|<queued-user-input|<stop-hook>|<run-stopped|<task-fork>)/.test(
                (m.content ?? '').trim(),
              ),
          )
          .map((m) => (m.content ?? '').trim()),
      { timeout: 60_000 },
    )
    .toEqual(['QUEUE-BUSY slow turn', 'PARK-TWO second', 'PARK-ONE first']);
});
