import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';
import { runtimeDir } from '../../fixtures/paths';

// The inline interactive app card (the AppWrite tool's deliverable) against
// a REAL `woca serve` binary. Pins the acceptance spine of the feature
// (pm-spec §8.1):
//
//   P1 — a run calling AppWrite renders the app card (not the generic tool
//        card) at the tool call's position, metadata from structured args;
//   P2 — isolation holds in a real browser: the frame mounts with
//        sandbox="allow-scripts" (never allow-same-origin) and the injected
//        offline policy precedes the app's own markup in srcdoc;
//        the height handshake proves the app's scripts actually execute;
//   P3 — reload parity: the card re-derives from the persisted transcript
//        and renders identically;
//   P6 — a deleted app file is a terminal card error with the coded
//        identity's copy (no retry, no degraded render).
//
// Dedicated instance + scripted model: same isolation rationale as
// chatcolumn.spec.ts (provider PUT is server-global). The scripted model's
// first streaming turn emits the AppWrite tool call; the second answers in
// prose. The demo app's body is min-height 420px so the height report (420,
// inside the clamp bounds) is observable from the host page — the frame is
// cross-origin by design, so the handshake is asserted from outside.

// Serial: the third test deletes the app file the first two render — the
// suite is one conversation whose state the tests advance in order.
test.describe.configure({ mode: 'serial' });

const PROMPT = 'APP-CARD build the consulting calculator';
const REPLY_MARKER = 'drag the hours slider';

// The demo app: scripts run (values computed on load), fixed 420px body so
// the height report is deterministic, fully self-contained.
const APP_HTML = `<!DOCTYPE html><html><head><style>body{min-height:420px;box-sizing:border-box;padding:16px;font:14px system-ui;margin:0}</style></head><body><div id="v">HOURS-OK</div><script>document.getElementById('v').textContent='HOURS-OK-4H-248';</script></body></html>`;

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
      id: 'chatcmpl-appcard',
      object: 'chat.completion.chunk',
      choices: [{ index: 0, delta, finish_reason: finish }],
    }) +
    '\n\n'
  );
}

test.beforeAll(async () => {
  // The scripted model: first streaming turn = AppWrite tool call, second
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
            id: 'chatcmpl-appcard',
            object: 'chat.completion',
            choices: [{ index: 0, message: { role: 'assistant', content: 'Cost calculator' }, finish_reason: 'stop' }],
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
                  id: 'call-app-e2e',
                  type: 'function',
                  function: {
                    name: 'AppWrite',
                    arguments: JSON.stringify({
                      title: 'Consulting cost calculator',
                      slug: 'cost-calculator',
                      html: APP_HTML,
                    }),
                  },
                },
              ],
            },
            'tool_calls',
          ),
        );
      } else {
        res.write(chunk({ role: 'assistant', content: `Here it is — ${REPLY_MARKER} to see the total update.` }, null));
        res.write(chunk({}, 'stop'));
      }
      res.end('data: [DONE]\n\n');
    });
  });
  await new Promise<void>((resolve) => modelServer!.listen(0, '127.0.0.1', resolve));
  const addr = modelServer!.address();
  if (!addr || typeof addr !== 'object') throw new Error('fake model has no address');
  modelURL = `http://127.0.0.1:${addr.port}`;

  serve = await startDedicatedServe('appcard');
  base = serve.base;

  const put = await fetch(`${base}/api/settings`, {
    method: 'PUT',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({
      provider: 'openai',
      model: 'gpt-e2e',
      openai_base_url: `${modelURL}/v1`,
      openai_api_key: 'e2e-key',
    }),
  });
  if (!put.ok) throw new Error(`settings PUT failed: ${put.status}`);
  const perms = await fetch(`${base}/api/agent/permissions`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ mode: 'bypassPermissions' }),
  });
  if (!perms.ok) throw new Error(`permissions POST failed: ${perms.status}`);

  ws = path.join(runtimeDir, 'appcard', `ws-${process.pid}-${Date.now()}`);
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
  // The tool must have actually written the app file (P1's disk half).
  if (!fs.existsSync(path.join(ws, '.woca', 'apps', 'cost-calculator.html'))) {
    throw new Error('AppWrite never wrote .woca/apps/cost-calculator.html');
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
  await expect(page.locator('.message.user').first()).toContainText('APP-CARD');
  await expect(page.locator('.message.assistant .markdown-body')).toContainText(REPLY_MARKER);
}

/** Expands the (collapsed) app card and returns the frame locator. */
async function expandCard(page: Page) {
  const card = page.locator('.app-card');
  await expect(card).toBeVisible();
  // Metadata rides the structured args: the model's title, not the tool
  // name — the generic tool card must never appear for this name.
  await expect(card.locator('.w-collapse-title')).toHaveText('Consulting cost calculator');
  await expect(page.locator('.tool-args')).toHaveCount(0);
  // A done card mounts collapsed (the reloaded posture); expand runs it.
  await card.locator('.w-collapse-head').click();
  const frame = card.locator('iframe.app-frame');
  await expect(frame).toBeVisible();
  return frame;
}

/** The frame's host-side height (the outside-visible half of the handshake;
 *  the frame itself is opaque-origin by design). */
async function frameHeight(page: Page): Promise<string> {
  return page.evaluate(() => document.querySelector('.app-card iframe.app-frame')?.style.height ?? '');
}

test('the app card renders, isolates, and executes its scripts', async ({ page }) => {
  await openChat(page);

  // The document request is the isolation transport: the frame loads from
  // the app endpoint, whose RESPONSE HEADER carries the policy (unspoofable
  // by markup) — capture it as it happens.
  const appResponse = page.waitForResponse((r) => r.url().includes('/api/workspace/app'));
  const frame = await expandCard(page);
  const resp = await appResponse;
  const csp = resp.headers()['content-security-policy'] ?? '';
  expect(csp).toContain('sandbox allow-scripts');
  expect(csp).toContain("default-src 'none'");
  expect(csp).toContain("script-src 'unsafe-inline'");

  // P2 isolation: scripts enabled, same-origin access structurally absent
  // (the frame is opaque-origin by construction — no allow-same-origin),
  // and the app's bytes ride the endpoint URL, never a host attribute.
  await expect(frame).toHaveAttribute('sandbox', 'allow-scripts');
  await expect(frame).toHaveAttribute('referrerpolicy', 'no-referrer');
  expect(await frame.getAttribute('srcdoc')).toBeNull();
  expect((await frame.getAttribute('src')) ?? '').toContain('/api/workspace/app?path=');

  // The app's scripts executed inside the frame: the height report (420px
  // from the demo body) reaches the host and sizes the frame. Waiting on
  // the height is the outside-visible proof of execution — the bootstrap
  // that reports it was appended server-side, so it surviving the transport
  // is part of what this pins.
  await expect.poll(() => frameHeight(page), { timeout: 10_000 }).toBe('420px');
});

test('reload parity: the card re-derives from the transcript and renders again', async ({ page }) => {
  await openChat(page);
  await page.reload();
  await expect(page.locator('.app-card')).toBeVisible();
  const frame = await expandCard(page);
  await expect(frame).toHaveAttribute('sandbox', 'allow-scripts');
  await expect.poll(() => frameHeight(page), { timeout: 10_000 }).toBe('420px');
});

test('live refresh: a changed app file re-renders the open card in place', async ({ page }) => {
  await openChat(page);
  const frame = await expandCard(page);
  // The demo body is 420px; the height handshake settles there first.
  await expect.poll(() => frameHeight(page), { timeout: 10_000 }).toBe('420px');

  // Rewrite the app on disk (the agent iterating the same slug): the
  // directory watch fires, the card re-reads, and the remounted frame
  // reports the new height — no reload, no re-run, the card itself
  // refreshes.
  const file = path.join(ws, '.woca', 'apps', 'cost-calculator.html');
  fs.writeFileSync(file, fs.readFileSync(file, 'utf8').replace('min-height:420px', 'min-height:500px'));
  await expect.poll(() => frameHeight(page), { timeout: 10_000 }).toBe('500px');
  // The remounted frame keeps the full isolation attribute set.
  await expect(frame).toHaveAttribute('sandbox', 'allow-scripts');
  await expect(frame).toHaveAttribute('referrerpolicy', 'no-referrer');
});

test('a deleted app file is a terminal card error with the coded identity copy', async ({ page }) => {
  fs.rmSync(path.join(ws, '.woca', 'apps', 'cost-calculator.html'));
  await openChat(page);
  await page.reload();
  const card = page.locator('.app-card');
  await expect(card).toBeVisible();
  await card.locator('.w-collapse-head').click();
  // zh-CN copy for S-B-0301 (app_not_found): terminal, no frame, no retry.
  await expect(card.locator('.app-error')).toHaveText('该应用已不在工作区中。');
  await expect(card.locator('iframe')).toHaveCount(0);
});
