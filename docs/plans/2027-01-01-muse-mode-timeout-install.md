# Muse Mode, Timeout, and Plugin Installation Implementation Plan

> **For agentic workers:** execute this plan via the orchestrator loop: implement → verify → `code-reviewer`. OpenCode commits and pushes workspace-local changes from this checkout; Muse cannot access this workspace. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Validate Muse GitHub task envelopes, bound `muse_run` waiting, and document safe plugin installation and update behavior without changing bridge behavior.

**Architecture:** Keep validation and timeout handling in the existing OpenCode plugin. Start the timeout only after the existing bridge acceptance response; abort and timeout end local waiting without changing queued work. Update operator and agent docs alongside implementation; leave bridge routes, authentication, and queue semantics unchanged.

**Tech Stack:** TypeScript plugin; Node 22 test runner with `--experimental-strip-types`; Go 1.24 existing tests; Markdown; POSIX shell commands documented in README.

**Spec:** `docs/specs/2027-01-01-muse-mode-timeout-install-design.md`

## Global Constraints

- `museRunTimeoutMs` is an integer from `1` through `2147483647` inclusive in milliseconds; default `1800000` (30 minutes). Reject larger values during plugin setup with a clear configuration error; do not chunk or clamp.
- Timeout bounds only waiting for an accepted/queued Muse task and starts only after bridge acceptance/queueing; it does not change the existing HTTP request timeout.
- Timeout and caller abort stop local waiting only; they do not cancel queued work or change queue state.
- Preserve deterministic transport sessions, idempotency keys, structured GitHub results, and raw-response fallback.
- A GitHub-shaped envelope has string-valued `repo`, `branch`, `base_commit`, and `instructions` keys; its shape test ignores `mode`.
- Explicit user authorization for the named repository and branch is required before GitHub mode. Mode and task instructions do not grant authorization; no runtime authorization field is added.
- Do not change bridge/API/queue semantics, authentication, routes, or existing patch-mode behavior.
- Preserve approved public-reuse wording and the existing README repository-relative source-of-truth wording.
- No sleeps, fixed waits, or clock-based race tests. Do not claim atomic plugin replacement.
- Keep docs and `opencode/AGENTS.md.example` synchronized with behavior.

---

## File Map

| File | Responsibility |
|---|---|
| `opencode/plugins/muse/setup.ts` | Validate GitHub envelope, reject GitHub-shaped patch/delegate tasks, validate timeout option, and bound accepted-task waiting. |
| `opencode/plugins/muse/index.test.mjs` | Test mode dispatch, pre-bridge rejection, timeout configuration, cancellation, race cleanup, and idempotency. |
| `opencode/plugins/muse/bridge.ts` | Existing reply watcher and transport behavior; modify only if required to expose clean timeout/abort settlement. |
| `opencode/plugins/muse/bridge.test.mjs` | Focused watcher lifecycle tests if timeout cleanup requires watcher-level coverage. |
| `opencode/plugins/muse/index.ts` | Plugin option schema and setup wiring for `museRunTimeoutMs`. |
| `README.md` | Separate guarded first-install and staged-update instructions, interruption recovery, and Compose volume warning. |
| `docs/architecture.md` | Plugin task shape, authorization boundary, timeout and cancellation behavior, and unchanged bridge boundary. |
| `docs/configuration.md` | `museRunTimeoutMs` default, units, and validation rules. |
| `docs/development.md` | Updated plugin test and timeout behavior documentation. |
| `opencode/AGENTS.md.example` | Explicit repo/branch authorization wording; mode is a selector, not authorization. |
| `docs/plans/2027-01-01-muse-rename-restructure.md` | Correct the canonical legacy project identifier scan’s historical-plan exclusion only. |

### Task 1: Task envelopes, authorization wording, and rejection

**Files:**
- Modify: `opencode/plugins/muse/setup.ts`
- Test: `opencode/plugins/muse/index.test.mjs`
- Modify: `opencode/AGENTS.md.example`, `docs/architecture.md`, `docs/development.md`

**Interfaces:**
- Consumes: `muse_run` `{ task: string, mode?: "patch" | "github" }`, `muse_delegate` `{ task: string }`.
- Produces: GitHub mode serialization with plugin-injected fixed `mode: "github"`; early clear rejection for malformed GitHub tasks and GitHub-shaped patch/default or delegate tasks.

- [ ] **Step 1: Add failing envelope tests.** Cover GitHub-shaped JSON with embedded `mode` omitted, `"patch"`, `"github"`, and another value. Test `muse_run` patch/default rejection and `muse_delegate` rejection for each shape before bridge invocation; GitHub mode accepts valid fields and serializes plugin-fixed `"github"` regardless of caller mode. The runtime `muse_run` GitHub argument remains allowed and injects fixed mode. Also test missing, blank-after-trim, non-string, and invalid JSON GitHub inputs rejected before bridge request, and ordinary patch/delegate tasks retain current behavior. Assert bridge request count stays zero for every rejection.
- [ ] **Step 2: Run the focused suite and verify the new assertions fail.**

  Run: `node --experimental-strip-types --test opencode/plugins/muse/index.test.mjs`

  Expected: existing tests pass; each newly added contract test fails against current behavior, without unrelated test or import failures.

- [ ] **Step 3: Implement envelope validation and injection.** Define shape detection by all four keys present and string-typed, independent of `mode`. Reject the shape in patch/default and delegate before any `delegateToMuse` call. For GitHub mode require all four string values to remain non-blank after trimming, and serialize a new envelope with fixed `mode: "github"` so caller data cannot override it. Preserve all other tool contracts and existing invalid-mode rejection.
- [ ] **Step 4: Add authorization wording tests and update agent-facing text.** Update `RUN_DESCRIPTION`, `MUSE_DEVELOPER_INSTRUCTIONS`, and `opencode/AGENTS.md.example` to require explicit user authorization for the named repo and branch before selecting GitHub mode; state that mode is only a selector and instructions do not grant authorization. Keep explicit authorization for any commit/push/public operation. Assert the key authorization statements in the agent/tool description tests.
- [ ] **Step 5: Update implementation docs and verify.** Make `docs/architecture.md` and `docs/development.md` use the same authorization boundary and validated envelope contract. State that plugin validation cannot establish user authorization. Keep route/auth/queue descriptions unchanged.

  Run: `node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs`

  Expected: all plugin tests pass; rejected calls make no bridge request; valid GitHub task is sent with plugin-fixed mode; structured-result and raw-response fallback tests pass.

- [ ] **Step 6: Review and commit this logical part.** Review the diff for no bridge route/auth/queue changes and no mode-only authorization claim.

  ```sh
  git add opencode/plugins/muse/setup.ts opencode/plugins/muse/index.test.mjs opencode/AGENTS.md.example docs/architecture.md docs/development.md
  git commit -m "fix(plugin): validate Muse task envelopes"
  ```

  Expected: commit contains only Task 1 files; do not merge or deploy.

### Task 2: Configurable wait timeout and cancellation cleanup

**Files:**
- Modify: `opencode/plugins/muse/index.ts`, `opencode/plugins/muse/setup.ts`
- Test: `opencode/plugins/muse/index.test.mjs`
- Modify/test if needed: `opencode/plugins/muse/bridge.ts`, `opencode/plugins/muse/bridge.test.mjs`
- Modify: `docs/configuration.md`, `docs/architecture.md`, `docs/development.md`

**Interfaces:**
- Consumes: plugin option `museRunTimeoutMs`; default `1800000`.
- Produces: a timeout around `watcher.wait()` created only after `delegateToMuse` returns accepted/queued; clear local timeout error naming the possibility that queued work continues and reply may no longer be delivered.

- [ ] **Step 1: Add deterministic failing timeout tests.** Test default `1800000`; integer acceptance from `1` through `2147483647` inclusive; clear setup rejection for `0`, negative, fractional, non-numeric, and `2147483648` values. Explicitly assert `2147483647` is accepted and `2147483648` is rejected. Use controllable promises/fake timers to cover reply-before-deadline, deadline-before-reply, caller abort, and reply/deadline race. Assert exactly one settlement and cleanup of timeout, external abort listener, watcher, and transport session. Verify timeout is not armed before bridge acceptance.
- [ ] **Step 2: Run focused tests and verify the new cases fail.**

  Run: `node --experimental-strip-types --test opencode/plugins/muse/index.test.mjs`

  Expected: prior tests pass; timeout/config cases fail because the option and bounded wait are not implemented. No real-time sleeps or fixed waits are used.

- [ ] **Step 3: Wire and validate the option.** Add optional `museRunTimeoutMs` to plugin options, default it to `1800000`, and reject non-integers or values outside `1` through `2147483647` inclusive during setup with a clear configuration error. Do not chunk or clamp values above Node's single `setTimeout` maximum. Do not change the bridge request timeout.
- [ ] **Step 4: Implement single-settlement local waiting.** Start the deadline only after `delegateToMuse` returns its accepted/queued result. Race reply, deadline, and caller abort with one settlement guard; clean up the deadline and caller abort listener on every outcome and close the watcher/remove the deterministic transport session through existing `finally` cleanup. Timeout error must say the queued task may continue and its reply may no longer be delivered to the completed call. Caller abort must not send a bridge cancellation or alter queue state.
- [ ] **Step 5: Verify race and idempotency behavior.** Keep/retest same-call identity retry deduplication and distinct new-call identity. Verify reply at the deadline settles once according to whichever event wins; all losing handlers are removed.

  Run: `node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs`

  Expected: all tests pass, including deterministic timeout/abort/race cleanup and identity tests; no timer, listener, or transport-session leak is reported.

- [ ] **Step 6: Update timeout docs and commit.** Document option units, default `1800000`, inclusive integer range `1` through `2147483647`, setup rejection above the maximum (without chunking or clamping), distinction from HTTP timeout, post-acceptance start, and local-only abort/timeout behavior in the three docs files.

  ```sh
  git add opencode/plugins/muse/index.ts opencode/plugins/muse/setup.ts opencode/plugins/muse/index.test.mjs opencode/plugins/muse/bridge.ts opencode/plugins/muse/bridge.test.mjs docs/configuration.md docs/architecture.md docs/development.md
  git commit -m "feat(plugin): bound Muse run wait time"
  ```

  Expected: only changed files are committed; omit unchanged bridge files from the staged set if they were not modified. No bridge/API/queue production behavior changes.

### Task 3: Safe first install and staged plugin update instructions

**Files:**
- Modify: `README.md`

**Interfaces:**
- Consumes: repository source directory `opencode/plugins/muse`; workspace root containing `opencode.json`.
- Produces: distinct first-install and update procedures that preserve existing copies on failures and document manual interruption recovery.

- [ ] **Step 1: Write a README review checklist against the spec.** Enumerate absent destination, unexpected symlink destination, unexpected stage/backup target, stage copy/validation failure, second rename failure, and interruption recovery. Require quoting, guarded path operations, cleanup limited to invocation-created verified non-symlink stage, and no automatic backup deletion.
- [ ] **Step 2: Replace the single copy procedure with first-install and update commands.** First install must create the exact plugin directory from the repository copy using quoted, guarded paths. Update must copy to a collision-resistant sibling stage; validate stage before touching destination; reject unexpected symlink/targets; rename existing destination to sibling backup if present; rename stage into destination; restore backup if the second rename fails; report both install and restore failures without deleting either copy. Cleanup may remove only the stage created by this invocation after verifying its exact non-symlink path.
- [ ] **Step 3: Document interruption and Compose volume name behavior.** State the two-rename update has a brief destination gap and is not atomic. For interruption, inspect exact destination, stage, and backup paths; if destination is absent and a verified backup exists, restore it; otherwise preserve copies and resolve manually. Explain that Compose project name namespaces named volumes: changing it may make existing queue volume/data appear absent but does not itself delete the old volume/data.
- [ ] **Step 4: Review commands and commit.** Check all shell variables and paths are quoted, operations guarded, no broad/recursive cleanup is used, no copy/rename error can silently delete the previous install, and existing repository-relative source-of-truth/reuse wording is preserved.

  Run: `git diff --check`

  Expected: no output and exit status 0.

  ```sh
  git add README.md
  git commit -m "docs: document safe Muse plugin installation"
  ```

  Expected: only `README.md` is committed.

### Task 4: Historical rename-scan exception and docs consistency

**Files:**
- Modify: `docs/plans/2027-01-01-muse-rename-restructure.md`
- Modify: `docs/plans/2027-01-01-muse-mode-timeout-install.md`
- Review for consistency: `README.md`, `docs/architecture.md`, `docs/configuration.md`, `docs/development.md`, `opencode/AGENTS.md.example`

**Interfaces:**
- Consumes: the historical plan's tracked-content rename scan; current behavior from Tasks 1–3.
- Produces: a canonical scan excluding the historical plan by exact path only, with existing `docs/specs/` treatment unchanged.

- [x] **Step 1: Inspect the canonical scan command in the historical plan.** Confirm the scan is `git grep` over tracked repository content and preserve its surrounding scan scope and existing `docs/specs/` exclusion.
- [x] **Step 2: Update only the scan path exclusion.** Remove the broad plans-directory exclusion; add `docs/plans/2027-01-01-muse-rename-restructure.md` as the sole exact plan-path exclusion. Do not exclude the plans directory. Keep the `docs/specs/` directory exclusion unchanged because those specs quote pre-rename strings. State that the historical plan is preserved history and otherwise in scan scope; the new implementation plan is not excluded.
- [ ] **Step 3: Cross-check docs and commit.** Confirm all documentation agrees on task shape, explicit named repo/branch authorization, timeout semantics, install/update safety, and Compose volume namespacing. Confirm approved public-reuse wording is unchanged.

  Canonical rename gate (run from the repository root):

  ```sh
  git grep -n -i -E '[o]rb' -- . ':(exclude)docs/specs/**' ':(exclude)docs/plans/2027-01-01-muse-rename-restructure.md' | grep -vi forbidden
  ```

  Expected: no non-`forbidden` matches, including in this implementation plan.

```sh
git add docs/plans/2027-01-01-muse-rename-restructure.md docs/plans/2027-01-01-muse-mode-timeout-install.md
git commit -m "docs: scope historical Muse rename scan exception"
```

Expected: both plan files are in this logical commit.

### Task 5: Full gates, reviews, and final handoff

**Files:**
- Verify all files in Tasks 1–4; change only files needed to fix a failed gate, then update the relevant commit before proceeding.

- [ ] **Step 1: Run plugin and Go gates.**

  ```sh
  node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
  go vet ./...
  go test ./... -count=1
  ```

  Expected: all plugin tests pass; `go vet` and Go tests exit 0. No Go production changes are expected.

- [ ] **Step 2: Run formatting and repository diff checks.**

  ```sh
  gofmt -l main.go internal
  git diff --check
  git status --short
  ```

  Expected: `gofmt -l` prints nothing; `git diff --check` prints nothing and exits 0; status shows only intentional uncommitted changes, if any.

- [ ] **Step 3: Review security and behavioral invariants.** `code-reviewer` verifies rejection occurs before bridge requests, mode is not authorization, timeout/abort cannot cancel queued work, race cleanup is complete, installation commands preserve copies on failure, and no bridge route/auth/queue behavior changed. Fix findings and re-run affected tests before commit.
- [ ] **Step 4: Run integration gates when available.**

  ```sh
  make plugin-test
  make docker-test
  ```

  Expected: plugin suite passes; Docker integration passes when Docker daemon access is available. If an environment tool is unavailable, record the exact failed command and environment limitation; do not assume unavailable tools or mark an unrun gate passed.

- [ ] **Step 5: Commit each reviewed logical part, then push only after gates.** Spec/plan and other workspace-local files are committed and pushed by OpenCode from this local checkout, never delegated to Muse-backed `git-expert` (Muse cannot see this workspace). OpenCode commits each Task 1–4 logical part after its tests and review, then pushes the existing `feat/muse-rename-restructure` branch after all gates and reviews pass. Do not merge or deploy. Do not create or edit public content without an explicit approved draft.
- [ ] **Step 6: Stop for user approval.** Report the plan implementation status, commits, checks and any environment limits, then wait for explicit user approval before any merge or deployment.

## Self-review against the spec

- GitHub shape independent of mode; GitHub validation, plugin-fixed mode, and pre-bridge patch/default/delegate rejection: Task 1.
- Explicit authorization for named repo/branch; mode and instructions do not authorize: Task 1 and Task 4.
- `museRunTimeoutMs` validation/default, post-acceptance deadline, local-only timeout/abort, exactly-once race settlement and cleanup, deterministic identity: Task 2.
- Separate first install/update, guarded staged replacement, backup restore, narrow cleanup, interruption guidance, brief gap: Task 3.
- Compose project-name named-volume warning: Task 3.
- Exact historical plan scan exception and preserved specs exclusion: Task 4.
- Relevant living docs and `opencode/AGENTS.md.example`, preserving README reuse language: Tasks 1–4.
- Existing result formatting/raw fallback and no bridge/API/queue/auth/routes changes: Tasks 1, 2, and 5.
- Full plugin/Go gates, review/security, logical commits, no merge/deploy: Task 5.

## Handoff

Plan is ready for user approval. Do not implement, merge, or deploy before approval.
