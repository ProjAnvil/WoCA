# Woca native client (woca-client)

The Wails desktop shell for both editions, built as an independent Go module
that embeds the shared `../web` chat application. One client, two postures:

- **Embedded personal (the default).** The client bundles a `woca-bridge`
  binary, installs it on first run, spawns it on a loopback port, and — per
  `adoption.go`'s rule — silently adopts it zero-login: a fresh install
  lands directly in the chat. Nothing to configure; local SQLite storage.
- **Enterprise connect.** The connect page's guided flow (or the settings
  panel's connection section) adds a remote profile: an edge URL with
  activation, a direct bridge with its API key, or a relay key. The same
  client, pointed at a server.

## Prerequisites and commands

Install the Wails CLI at the version pinned by this module:

```bash
go install github.com/wailsapp/wails/v2/cmd/wails@v2.14.0
wails version
```

From the repository root, use:

```bash
make native-test
make native-build
make native-dev
```

`native-build` first builds the shared Vue application in `web/dist`, then
creates a clean Wails artifact. The generated binary is written below
`native-client/build/bin/`, which is intentionally ignored while Wails source
icons and platform metadata below `native-client/build/` stay tracked.

## First-run behavior

With the `embeddedbridge` tag (the `native-build`/`native-dev` default), a
fresh install adopts the embedded bridge and opens straight into the chat.
The connect page appears only when there is something to decide: the user
logged out, the enrollment drifted, or the embedded bridge failed to start
(the fatal-local-data screen covers the storage failure case).

## Production boundary

Activation keys are kept only long enough to submit and are never stored in
SQLite, browser storage, logs, or generated files. SQLite stores only local,
non-sensitive configuration such as connection profiles and preferences.

The production client is fail-closed in this milestone. Remote BFF activation,
system-browser Authorization Code with PKCE, one-time handoff, DPoP-bound native
sessions, secure device-key storage, and logout/device management belong to a
later server-side milestone. OAuth access and refresh tokens must never enter
the Vue application or be persisted by this native client. See the approved
[native-client design](../docs/superpowers/specs/2026-08-20-woca-native-client-design.md).

Wails routes bound-call arguments, callback results, frontend `runtime.Log*`
text, and internal diagnostics through the same public logger interface. Since
their origins cannot be distinguished at that boundary, the application never
delegates any Wails message body: every method emits one fixed constant at the
original level. This also preserves the delegate's fatal termination semantics.
The deliberate diagnostics tradeoff prevents API keys, URLs, database paths,
arguments, callbacks, frontend text, or error details from reaching logs.
Top-level startup failures still use Go's standard logger; bound bridge calls
cannot reach that path, and startup errors contain no bridge/API-key input.

Wails 2.14's single-instance lock is a best-effort desktop UX guard, not a data
integrity mutex. SQLite is the preference-ordering authority. Schema version 2
maintains a persistent epoch counter and records the applied `(epoch, revision)`
for each key. Opening, migrating, and reading a Store do not claim ownership;
the Store atomically claims an epoch only on its first versioned preference
write. Every write then checks both values in one immediate transaction, so an
actual later writer fences older writers while a rejected/read-only launch does
not. Controlled shutdown still stops new preference calls and drains accepted
calls before closing SQLite, but data safety does not depend on the Wails lock
or graceful shutdown.

## Native request cancellation and SSE scope

Wails v2.14 creates AssetServer HTTP requests with a background context. On
macOS, WebKit's `stopURLSchemeTask` callback closes only the request body stream,
so aborting a Vue fetch does not by itself cancel the remote-BFF request. The
native SSE client therefore adds a fresh 32-byte random, process-local request
ID and calls the typed `App.CancelRequest` binding when its `AbortSignal` fires.
The Go handler derives a cancellable upstream context from that ID, removes the
ID header before credential generation and network transport, and unregisters
it when the request ends. Invalid IDs and duplicate active registrations fail
closed. Cancel-before-register entries are capped and expire after 30 seconds;
capacity exhaustion starts a bounded 30-second fail-closed window for every
request carrying a native ID, then automatically recovers. Shutdown cancels
all registered requests before draining local preference writes and closing
SQLite.
Browser/personal requests retain their existing endpoints and do not add the
native header or call the Wails bridge.

Wails v2.14 treats GET URL paths ending in `/` or `/index.html` as application
documents before the custom transport runs: a handler 404 is replaced with
default HTML and a 200 HTML response receives runtime injection, and traversal
aliases such as `/api/../index.html` resolve to the embedded application
without reaching the transport at all. The rejection therefore runs as an
asset-server middleware (`transport.AssetDocumentGuard`) installed ahead of
Wails' document handling, with the same check repeated inside the transport
handler: those shapes under the decoded `/api` namespace receive a fixed JSON
400 before any asset, profile, credential, or network work. Queries do not
participate in this match, non-GET methods bypass it, and backslashes remain
ordinary URL-path characters on macOS and Windows.

This scaffold claims incremental native SSE on macOS. Wails v2.14's WebView2
AssetServer response path buffers responses on Windows, so Windows incremental
SSE is not claimed here even though explicit abort propagation remains wired.

## Local database recovery

If the native client cannot resolve, open, or migrate `client.db`, it opens a
fatal local-data screen instead of silently replacing or repairing the
database. When available, the screen shows the exact database path but never
renders raw SQLite errors. Quit Woca, restore compatible file permissions or a
supported schema (or recover the database from a known-good backup), and then
relaunch the application. If the path itself is unavailable, repair the user
home or platform application-data environment before relaunching. The failed
process does not offer an in-place retry because its Store was never opened.

## Loopback UI and transport development

For local visual development, first build and run the personal Woca service:

```bash
make build
./build/woca serve --addr 127.0.0.1:8899 --no-browser
```

In another terminal, start Wails with the development-only override:

```bash
WOCA_NATIVE_DEV_BFF_URL=http://127.0.0.1:8899 make native-dev
```

The loopback Woca service is only a UI/HTTP/SSE transport development fixture.
It is not the enterprise production authentication path and the override is
excluded from production builds. Enterprise Web and native production clients
must both communicate only with the remote BFF.
