import http from 'node:http';
import { test, expect, type Page } from '@playwright/test';
import { pinLocale } from '../../fixtures/lab';
import { startDedicatedServe, stopDedicatedServe, type DedicatedServe } from '../../fixtures/dedicated';

// Form 1 — the durable scheduled-tasks surface against the REAL `woca serve`
// binary: the sidebar panel's CRUD, the cron/one-shot create dialog, and the
// end-to-end fire (a due task delivers its prompt to the target session as
// a scheduled-task notification; the wake driver starts the run and the
// scripted model answers). Assertions use data-testid selectors and zh-CN
// strings (the suite pins locale to zh-CN). Dedicated instance for the same
// isolation reason as activity.spec: this spec owns the provider slot.

const REPLY = 'Scheduled task handled.';

let modelURL = '';
let modelServer: http.Server | undefined;
let serve: DedicatedServe | undefined;
let base = '';

test.beforeAll(async () => {
  // The scripted model: every streaming call answers one final text chunk;
  // non-streaming callers (the title summarizer) get plain JSON.
  modelServer = http.createServer((req, res) => {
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
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(
          JSON.stringify({
            id: 'chatcmpl-e2e',
            object: 'chat.completion',
            choices: [{ index: 0, message: { role: 'assistant', content: 'ok' }, finish_reason: 'stop' }],
          }),
        );
        return;
      }
      const chunk = (delta: Record<string, unknown>, finish: string | null) =>
        'data: ' +
        JSON.stringify({ id: 'chatcmpl-e2e', object: 'chat.completion.chunk', choices: [{ index: 0, delta, finish_reason: finish }] }) +
        '\n\n';
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      res.end(chunk({ role: 'assistant', content: REPLY }, null) + chunk({}, 'stop') + 'data: [DONE]\n\n');
    });
  });
  await new Promise<void>((resolve) => modelServer!.listen(0, '127.0.0.1', resolve));
  const addr = modelServer!.address();
  if (!addr || typeof addr !== 'object') throw new Error('fake model has no address');
  modelURL = `http://127.0.0.1:${addr.port}`;

  serve = await startDedicatedServe('scheduled');
  base = serve.base;
});

test.afterAll(async () => {
  if (serve) await stopDedicatedServe(serve);
  if (modelServer) await new Promise<void>((r) => modelServer!.close(() => r()));
});

async function configure(page: Page) {
  const put = await page.request.put(`${base}/api/settings`, {
    data: {
      provider: 'openai',
      model: 'gpt-e2e',
      openai_base_url: `${modelURL}/v1`,
      openai_api_key: 'e2e-key',
    },
  });
  expect(put.status(), 'configure scripted model').toBe(200);
}

/** Creates a session through the API and returns its id. */
async function newSession(): Promise<string> {
  const res = await (await globalThis.fetch(`${base}/api/sessions`, { method: 'POST' })).json();
  return (res as { session_id: string }).session_id;
}

/** One task row from GET /api/scheduled. */
async function taskById(id: string): Promise<Record<string, unknown>> {
  const res = await (await globalThis.fetch(`${base}/api/scheduled`)).json();
  const tasks = (res as { tasks: Array<Record<string, unknown>> }).tasks;
  return tasks.find((t) => t.id === id) ?? {};
}

test('scheduled tasks: panel CRUD, one-shot fire, i18n', async ({ page }) => {
  test.setTimeout(150_000);
  await configure(page);
  await pinLocale(page);
  await page.goto(base);
  await expect(page.locator('aside.sidebar')).toBeVisible();

  // Start from the auto-created session of the fresh instance.
  await expect(page.locator('.chat-input textarea')).toBeVisible();

  // (a) Open the panel from the sidebar footer; the empty state shows.
  await page.locator('[data-testid="sidebar-scheduled"]').click();
  const panel = page.locator('.scheduled-panel');
  await expect(panel).toBeVisible();
  await expect(panel).toContainText('还没有定时任务');

  // (b) Create a recurring task through the dialog.
  await panel.locator('[data-testid="scheduled-new"]').click();
  await panel.locator('[data-testid="scheduled-prompt"]').fill('检查构建');
  await panel.locator('[data-testid="scheduled-cron"]').fill('*/10 * * * *');
  await panel.locator('[data-testid="scheduled-save"]').click();
  await expect(panel.locator('tbody tr')).toHaveCount(1);
  const row = panel.locator('tbody tr').first();
  await expect(row).toContainText('*/10 * * * *');

  // Read the id from the API list (the panel does not render it directly).
  const list = await (await globalThis.fetch(`${base}/api/scheduled`)).json();
  const tasks = (list as { tasks: Array<{ id: string; spec: string }> }).tasks;
  expect(tasks).toHaveLength(1);
  expect(tasks[0].spec).toBe('*/10 * * * *');
  const id = tasks[0].id;
  expect(id).toBeTruthy();

  // (c) Pause through the row action; the paused chip appears.
  await row.locator('.icon-btn').first().click();
  await expect
    .poll(async () => (await taskById(id)).enabled, { timeout: 10_000 })
    .toBe(false);
  await expect(row).toContainText('已暂停');

  // Re-enable; the next fire recomputes from now.
  await row.locator('.icon-btn').first().click();
  await expect
    .poll(async () => (await taskById(id)).enabled, { timeout: 10_000 })
    .toBe(true);

  // (d) Create a one-shot due in ~5s against a dedicated session; the fire
  // loop (30s tick) delivers it and the wake run lands in the transcript.
  const sid = await newSession();
  const due = new Date(Date.now() + 5_000).toISOString().replace(/\.\d{3}Z$/, 'Z');
  const created = await globalThis.fetch(`${base}/api/scheduled`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ session_id: sid, name: 'once-check', prompt: '一次性检查', due_at: due }),
  });
  expect(created.status).toBe(201);
  const onceId = ((await created.json()) as { task: { id: string } }).task.id;

  await expect
    .poll(
      async () => {
        const res = await globalThis.fetch(`${base}/api/sessions/${sid}`);
        const { messages } = (await res.json()) as { messages: Array<{ content?: string }> };
        return messages.some((m) => (m.content ?? '').includes(REPLY));
      },
      { timeout: 60_000 },
    )
    .toBe(true);
  // The one-shot is disabled with the fire recorded.
  const fired = (await taskById(onceId)) as { enabled?: boolean; last_fired_at?: string };
  expect(fired.enabled).toBe(false);
  expect(fired.last_fired_at).toBeTruthy();

  // (e) Edit the cron spec through the API; the panel reflects it after a
  // refresh action.
  await globalThis.fetch(`${base}/api/scheduled/${id}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ spec: '0 4 * * *' }),
  });
  await panel.locator('[data-testid="scheduled-refresh"]').click();
  await expect(row).toContainText('0 4 * * *');

  // (f) Delete behind the confirm dialog.
  const del = row.locator('.icon-btn.danger');
  await del.click();
  const confirm = page.locator('.w-confirm');
  await expect(confirm).toBeVisible();
  await confirm.locator('.w-confirm-actions button').nth(1).click(); // 删除
  await expect(panel.locator('tbody tr')).toHaveCount(1); // the fired one-shot remains
  await expect
    .poll(async () => Object.keys(await taskById(id)).length, { timeout: 10_000 })
    .toBe(0);

  // (g) English locale: pinLocale is an init script that re-applies zh-CN on
  // every navigation of THIS page, so the check runs on a fresh page (no init
  // scripts): set the persisted preference, reload, open the panel.
  const p2 = await page.context().newPage();
  await p2.goto(base);
  await p2.evaluate(() => localStorage.setItem('woca.pref.locale', 'en'));
  await p2.reload();
  await expect(p2.locator('aside.sidebar')).toBeVisible();
  await p2.locator('[data-testid="sidebar-scheduled"]').click();
  await expect(p2.locator('.scheduled-panel')).toContainText('Scheduled tasks');
  await p2.close();
});
