// The API facade. The implementation lives in focused modules —
// transport (request core + stream overrides), streaming (the SSE
// engines), workspace (session/workspace REST), chat (run/agent/memory
// REST), settings (the settings page's surface), bridge (the bridge
// product surface) — and everything re-exports here so the rest of the
// app keeps one stable import path (`../api/client`).
//
// --- Naming rule (verbs) ---
// Every REST function is named after the action on the resource, never
// after the HTTP verb: `get` fetches a single resource, `list` fetches a
// collection, `create` performs a side-effecting creation, `update`
// performs an idempotent overwrite or edit, and `delete` removes. The
// HTTP method (GET/POST/PUT/PATCH/DELETE) is an endpoint implementation
// detail and may differ from the name (e.g. an `update` may PUT or
// PATCH; wire shape, URL, and method are fixed by the server contract
// and never inferred from the function name). Renaming a function is a
// code-only change: URL, HTTP method, and request body stay untouched.
//
// --- Type ownership rule (wire types) ---
// Wire types (shapes that cross the server boundary) follow one home:
// cross-module shared shapes live in `src/types/<domain>.ts` and are
// re-exported from the api module that owns the endpoint, so consumers
// can import from either path. Types consumed only inside their own api
// module stay next to their function. Exception: api/events.ts is the
// SSE contract mirror (event names + payloads kept together for the CI
// drift check), and client-engine interfaces (stream handlers, watch
// handles) are not wire shapes — both stay local.
export * from './transport'
export * from './streaming'
export * from './activity'
export * from './workspace'
export * from './chat'
export * from './settings'
export * from './bridge'
export * from './scheduled'
