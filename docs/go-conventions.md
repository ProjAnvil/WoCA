# woca Go Conventions

Status: adopted 2026-12-24 (full-backend review pass) · Applies to: all Go
modules of the woca backend — the main module (personal + ee), engine/, and
partners/* — including every test file.

## 1. File naming and source distribution

- A file is named after its dominant concern. One type per primary file:
  `foo.go` holds `Foo` and its methods. A file's header comment states its
  domain in one or two lines (see internal/server/runapi.go for the shape).
- HTTP handler surfaces live in `*api.go` files named for their domain
  (`scheduledapi.go`, `workspaceapi.go`). Handler logic may share the file
  with its request/response shapes; the engine behind it does not.
- The service body of a package — the long-lived type the package exists to
  provide — lives in the file named for it (`service.go`, `worker.go`,
  `relay.go`), its seams in `edition.go`-style files, its cobra commands in
  `cmd.go`.
- One package doc comment (`// Package …`) only, on the canonical file of
  the package. Other files carry file-local headers, never a second
  `// Package` block — godoc attributes the package comment ambiguously
  otherwise.
- A grab-bag file (three or more unrelated concerns) is a bug. Split by
  concern, keeping the pairing with existing `*_test.go` files in mind —
  `dispatch.go` pairs with `dispatch_test.go`, `runlease.go` with
  `runledger_test.go`.
- No `worker_ack.go`-style prefix/suffix mixing inside one package: pick
  the suffix style (`ack.go`, `sandbox.go`, `sessions.go`, `states.go`).

## 2. Test naming and Given/When/Then comments

Every test function:

- Name: plain camelCase behavior sentence, `TestDispatchRejectsActiveSession`.
  No underscores (`TestX_Y`), no index-numbered names.
- Doc comment directly above the function, in Given/When/Then form:

  ```go
  // Given a worker claimed a run and died mid-flight,
  // When another instance's reconciler passes,
  // Then the run lands back in the shared queue for takeover.
  func TestReconcilerAdoptsDeadInstanceRuns(t *testing.T) {
  ```

  Trivial single-assertion tests may compress to one line:
  `// Given an empty name, When parsed, Then the level is disabled.`
  The three labels describe what the test ACTUALLY arranges, does and
  asserts — read from the body, never boilerplate.
- Context: `t.Context()` for anything tied to the test lifetime;
  `context.Background()` only where no `t` is in scope.
- Table-driven cases run through `t.Run` with descriptive case names
  (`"parent is a file"`, not indices). Helper prefix convention is
  per-package (`newX`/`startX` in server, `mustX` in ee/executor, `testX`
  in relay) — stay consistent within the package.

## 3. Component identity (component / service / controller)

The layer vocabulary is expressed through files and package layout, not a
parallel suffix system:

- **Controller (HTTP face)**: `*api.go` in the serving package; handlers
  stay thin, logic lives behind `Server` methods or the package's engine.
- **Service**: the package's central type, constructed in assembly and
  stamped with its component logger (`logging.Component(log, "<name>")`
  — one logger field per component, base logger passed to children, see
  engine/logging/logging.go).
- **Seam / edition**: optional halves injected at assembly (`Edition`,
  `MsgPlane`, `NacosRuntime`) — nil keeps the personal posture; runtime
  form-sniffing is forbidden (assembly-time forks only).

## 4. Modern Go baseline (go 1.27 target)

The modern-go-guidelines list is authoritative; the drift the review found
and fixed, which reviewers should keep an eye on: `atomic.Pointer[T]` over
`atomic.Value`; `slices.SortFunc`+`cmp.Compare`/`time.Compare` over
`sort.Slice`; `for i := range len(x)` over classic index loops; `t.Context()`
in tests; `sync.OnceFunc`; `any` over `interface{}`.
