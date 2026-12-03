import { expect, type Page } from '@playwright/test';

/** Flows every personal spec that drives a run shares: pointing the instance
 *  at the scripted model, seeding a throwaway workspace, creating a session
 *  from that workspace's sidebar group, sending from the composer, and
 *  waiting for a turn to land in the transcript. */

type RunBody = { session_id?: string; run_id?: string; prompt?: string };

/** Point the instance at the scripted model and set its permission mode
 *  (both are server-global — the reason these specs own their instance).
 *  `model` names the slot's model: a ContextWindowFor-recognized name
 *  (e.g. gpt-4o-e2e) when the spec asserts the context popover's window
 *  bar, else the opaque default. */
export async function configureModel(
  base: string,
  modelURL: string,
  mode = 'bypassPermissions',
  model = 'gpt-e2e',
): Promise<void> {
  const put = await fetch(`${base}/api/settings`, {
    method: 'PUT',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({
      provider: 'openai',
      model,
      openai_base_url: `${modelURL}/v1`,
      openai_api_key: 'e2e-key',
    }),
  });
  expect(put.status, 'configure the scripted model via settings').toBe(200);
  const perms = await fetch(`${base}/api/agent/permissions`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ mode }),
  });
  expect(perms.status, `set ${mode} permission mode`).toBe(200);
}

/** Register a throwaway workspace directory; prints the server-resolved path
 *  the sidebar group shows (the path the group locator must match). */
export async function seedWorkspace(base: string, dir: string): Promise<string> {
  const res = await fetch(`${base}/api/sessions`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ workspace: dir }),
  });
  if (!res.ok) throw new Error(`workspace seed failed: ${res.status}`);
  const seeded = (await res.json()) as { workspace?: string };
  if (!seeded.workspace) throw new Error('workspace seed response incomplete');
  return seeded.workspace;
}

/** The sidebar group of a workspace path. */
export function workspaceGroup(page: Page, wsGroupPath: string) {
  return page.locator('.ws-group').filter({
    has: page.locator(`.ws-group-name[title="${wsGroupPath}"]`),
  });
}

/** Create a session from the workspace group's own + button; prints its id. */
export async function newSessionInGroup(page: Page, wsGroupPath: string): Promise<string> {
  const created = page.waitForResponse(
    (r) => r.request().method() === 'POST' && /\/api\/sessions$/.test(r.url()),
  );
  await workspaceGroup(page, wsGroupPath).getByRole('button', { name: '在此工作区新建会话' }).click();
  const res = await created;
  expect(res.status(), 'create session').toBe(200);
  await expect(page.locator('.chat-input textarea')).toBeVisible();
  const body = (await res.json()) as { session_id?: string };
  expect(body.session_id).toBeTruthy();
  return body.session_id!;
}

/** Send a prompt from the composer; prints the POST /api/runs request and
 *  reply (session id, run id, prompt). */
export async function send(page: Page, text: string): Promise<RunBody & { run_id: string }> {
  const posted = page.waitForRequest((r) => r.method() === 'POST' && /\/api\/runs$/.test(r.url()));
  await page.locator('.chat-input textarea').fill(text);
  await page.keyboard.press('Enter');
  const req = await posted;
  const body = (req.postDataJSON() ?? {}) as RunBody;
  const res = await req.response();
  const run = res ? ((await res.json()) as { run_id?: string }) : {};
  return { ...body, run_id: run?.run_id ?? '' };
}

/** The session's transcript as the API returns it. */
export async function transcript(base: string, sid: string): Promise<Array<{ role?: string; content?: string }>> {
  const res = await fetch(`${base}/api/sessions/${sid}`);
  return ((await res.json()) as { messages: Array<{ role?: string; content?: string }> }).messages;
}

/** Poll the transcript until a message carries the marker. */
export async function sessionDone(base: string, sid: string, marker: string, timeout = 45_000): Promise<void> {
  await expect
    .poll(async () => (await transcript(base, sid)).some((m) => (m.content ?? '').includes(marker)), { timeout })
    .toBe(true);
}

/** Poll until the transcript holds at least `messages` entries and the run
 *  that produced them is over (the composer's stop button is gone). */
export async function turnLanded(page: Page, base: string, sid: string, messages: number, timeout = 45_000): Promise<void> {
  await expect
    .poll(async () => (await transcript(base, sid)).length >= messages, { timeout })
    .toBe(true);
  await expect(page.locator('.chat-input .send-btn.stop')).toBeHidden({ timeout });
}
