import http from 'node:http';
import type { AddressInfo } from 'node:net';

/** One message of a chat-completions request body, as the scripted model reads it. */
export type Msg = {
  role?: string;
  content?: string;
  tool_call_id?: string;
  tool_calls?: Array<{ id?: string }>;
};

/** One SSE chunk in the chat-completions streaming shape. */
export function chunk(delta: Record<string, unknown>, finish: string | null): string {
  return (
    'data: ' +
    JSON.stringify({
      id: 'chatcmpl-e2e',
      object: 'chat.completion.chunk',
      choices: [{ index: 0, delta, finish_reason: finish }],
    }) +
    '\n\n'
  );
}

const DONE = 'data: [DONE]\n\n';

/** A finished tool call as a streaming delta carries it. */
export function toolCall(id: string, name: string, args: Record<string, unknown>, index = 0) {
  return { index, id, type: 'function', function: { name, arguments: JSON.stringify(args) } };
}

/** A plain text reply. */
export function plainReply(text = 'unrelated'): string {
  return chunk({ role: 'assistant', content: text }, null) + chunk({}, 'stop') + DONE;
}

/** One round of tool calls. */
export function toolCallsReply(calls: Array<ReturnType<typeof toolCall>>): string {
  const open = calls.length === 1 ? chunk({ role: 'assistant', tool_calls: calls }, null) : chunk({ role: 'assistant' }, null);
  return (
    open +
    (calls.length === 1 ? '' : chunk({ tool_calls: calls }, null)) +
    chunk({}, 'tool_calls') +
    DONE
  );
}

/** A reasoning block followed by the answer. `reasoning_content` is the
 *  delta shape DeepSeek and GLM use; the partner folds it into a reasoning
 *  block the harness streams as `reasoning` events. */
export function reasoningReply(reasoning: string, answer: string): string {
  return (
    chunk({ role: 'assistant', reasoning_content: reasoning }, null) +
    chunk({ role: 'assistant', content: answer }, null) +
    chunk({}, 'stop') +
    DONE
  );
}

/** Tool results of the CURRENT turn: the tool messages after the last real
 *  user message, machine-tag notices excluded (mid-run injections such as
 *  <relevant-memory> ride as user messages after the tool results and would
 *  otherwise read as a new turn — the phantom re-ask behind hitl's former
 *  wedge). */
export function turnHasToolResults(messages: Msg[]): boolean {
  const real = messages.filter((m) => !(m.role === 'user' && /^(<relevant-memory>|<queued-user-input|<stop-hook>|<run-stopped|<task-fork>)/.test(m.content ?? '')));
  const lastHuman = real.map((m) => m.role).lastIndexOf('user');
  return real.slice(lastHuman + 1).some((m) => m.role === 'tool');
}

export type ScriptedModel = {
  /** Base URL; `/v1` is appended for the `openai_base_url` setting. */
  url: string;
  /** Every chat-completions body the model received, newest last. */
  requests: Msg[][];
  close(): Promise<void>;
};

/** The scripted OpenAI-compatible SSE stand-in the personal specs share,
 *  served from the test process. `scriptFor` reads the request's messages and
 *  returns the SSE body; non-streaming callers get plain JSON from
 *  `nonStreamFor` (default: the literal "unrelated" — callers that must
 *  script a non-streaming path, e.g. the goal verdict ask, pass their own). */
export function startScriptedModel(
  scriptFor: (messages: Msg[]) => string,
  nonStreamFor: (messages: Msg[]) => string = () => 'unrelated',
): Promise<ScriptedModel> {
  const requests: Msg[][] = [];
  const server = http.createServer((req, res) => {
    if (!req.url?.includes('/chat/completions')) {
      res.writeHead(404).end();
      return;
    }
    const parts: Buffer[] = [];
    req.on('data', (b: Buffer) => parts.push(b));
    req.on('end', () => {
      let stream = false;
      let messages: Msg[] = [];
      try {
        const body = JSON.parse(Buffer.concat(parts).toString()) as { stream?: boolean; messages?: Msg[] };
        // Omitted flag = non-streaming Invoke (the goal verdict and the
        // title summarizer call this way); only an explicit stream:true is SSE.
        stream = body.stream === true;
        messages = body.messages ?? [];
      } catch {
        // an odd body answers the default script
      }
      requests.push(messages);
      if (!stream) {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(
          JSON.stringify({
            id: 'chatcmpl-e2e',
            object: 'chat.completion',
            model: 'gpt-e2e',
            choices: [{ index: 0, message: { role: 'assistant', content: nonStreamFor(messages) }, finish_reason: 'stop' }],
          }),
        );
        return;
      }
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      res.write(scriptFor(messages));
      res.end();
    });
  });
  return new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address() as AddressInfo;
      resolve({
        url: `http://127.0.0.1:${port}`,
        requests,
        close: () =>
          new Promise<void>((r) => {
            server.closeAllConnections?.();
            server.close(() => r());
          }),
      });
    });
  });
}
