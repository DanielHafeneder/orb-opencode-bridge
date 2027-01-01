# Muse mode, timeout, and plugin installation design

- Date: 2027-01-01
- Status: proposed; awaiting user review
- Scope: plugin task validation and waiting, install/update documentation, and rename-gate clarification

## Goal and non-goals

Make GitHub-mode dispatch unambiguous and explicitly authorized, bound how long an OpenCode tool call waits for Muse, and document safe first-time installation and replacement of the local plugin.

Do not change bridge/API/queue semantics, authentication, routes, or existing patch-mode behavior. Do not change the already-approved public-reuse wording. Do not deploy or merge. Work targets the existing `feat/muse-rename-restructure` branch; later commits are conventional and pushed only after gates.

## Current behavior

The plugin supports `muse_run` patch/default mode and GitHub mode. Its setup and bridge layers serialize tool work, correlate replies, and clean up transport state. The existing bridge HTTP request timeout is separate from the time spent waiting for the queued Muse task. The plugin README install guidance does not yet specify a safe staged replacement procedure.

The prior rename design and addendum establish the baseline contracts. This spec narrows GitHub recognition/rejection, adds a tool-call wait timeout, and specifies installation docs without altering the bridge.

## Proposed contract

### GitHub task shape and rejection

A **GitHub-shaped envelope** is a JSON object with all four keys `repo`, `branch`, `base_commit`, and `instructions` present and each value string-typed. Object `mode` does not affect this shape test.

- `muse_run` validates an object with non-blank string values for all four fields (non-blank means non-empty after trimming). Invalid GitHub input is rejected before any bridge request with a clear validation error. Valid GitHub work is serialized in a task envelope with plugin-injected fixed `mode: "github"`; caller-provided mode cannot override it.
- Muse recognition of GitHub work requires fixed serialized `mode: "github"` and all four fields present as strings. A mode selector alone is never authorization.
- Patch/default mode and `muse_delegate` reject any GitHub-shaped envelope before any bridge request, regardless of whitespace in those strings or the object's `mode` value. Other objects remain subject to the existing tool contracts.
- Preserve current structured-result handling and raw-response fallback for GitHub mode.

### Authorization boundary

Only explicit user authorization for the **named repository and branch** authorizes GitHub-mode work. Before selecting GitHub mode or calling the plugin, the agent must check that authorization against the user's explicit request. `mode` is a selector, not evidence of authorization; agent/task `instructions` describe work and never grant authorization. The plugin cannot establish or validate user authorization. Update `RUN_DESCRIPTION`, `MUSE_DEVELOPER_INSTRUCTIONS`, the `opencode/AGENTS.md.example` example, and docs consistently. No runtime authorization field or bridge/API change is introduced.

### Wait timeout and cancellation

Add plugin option `museRunTimeoutMs`: integer milliseconds from `1` through `2147483647` inclusive, default `1800000` (30 minutes). Reject non-integers, values outside this range, and values above Node's single `setTimeout` maximum during plugin setup with a clear configuration error. Do not chunk or clamp larger values. This option bounds only the wait for the accepted/queued Muse task; it is separate from the existing HTTP request timeout.

Start the deadline only after the bridge accepts/queues the task. On expiry, fail the tool call with a clear timeout error stating that the queued task may continue and its reply may no longer be delivered to this completed call. Caller abort stops local waiting only; it does not cancel queued work. Neither timeout nor caller abort sends a bridge cancellation or changes queue state.

Keep the deterministic transport session and idempotency key. A retry with the same tool-call identity deduplicates as today; a new tool call is distinct. A reply received at the deadline must settle exactly once: whichever completion wins the event-loop race (reply or deadline) ends the call, and all losing timeout/abort/reply handlers are cleaned up. Do not add sleeps or fixed waits.

### Data flow

```mermaid
sequenceDiagram
    participant User
    participant Agent
    participant Plugin
    participant Bridge
    participant Muse
    User->>Agent: request + optional explicit authorization
    Agent->>Agent: check authorization for named repo and branch
    Agent->>Plugin: tool args + optional abort; select GitHub mode only if authorized
    Plugin->>Plugin: validate shape, mode, and config
    Plugin->>Bridge: existing authenticated request + deterministic identity
    Bridge-->>Plugin: accepted/queued
    Plugin->>Plugin: start museRunTimeoutMs deadline
    Bridge->>Muse: existing queue delivery
    Muse-->>Bridge: existing correlated reply
    Bridge-->>Plugin: existing correlated reply
    Plugin-->>Agent: reply, timeout, or caller-abort result
```

Authorization is an agent policy check before the plugin tool call; it is not runtime/plugin validation. The plugin validates only the task shape, mode, and configuration. No new bridge exchange or queue behavior is implied.

## Configuration and installation documentation

Document `museRunTimeoutMs` and its default/validation in `docs/configuration.md`; update the implementation docs and README where they describe tool waiting or plugin setup.

README must separately describe first-time installation and updating:

- First install creates the exact plugin directory from the repository copy using quoted, guarded paths.
- Update copies a fresh stage to a collision-resistant sibling temporary path, validates the stage, renames the existing exact plugin directory to a sibling backup, then renames the stage into place. If the destination is absent, skip the backup rename. If staging/validation fails, leave the current install unchanged. If the second rename fails, restore the backup; report both install and restore failures without deleting either copy.
- Before operating, reject unexpected symlink destinations and unexpected stage/backup targets. Never follow an unexpected symlink or use broad/recursive cleanup. Cleanup may remove only a stage created by this invocation and only after verifying it is the expected non-symlink path; never automatically remove the backup.
- Document interruption recovery by inspecting the exact destination, stage, and backup paths: if destination is absent and a verified backup exists, restore it; otherwise preserve all copies and resolve manually. Do not claim atomic replacement. There can be a brief gap between the two renames.

This sequence is the required portable behavior; no stronger atomicity guarantee is made.

## Compose volume note

Document that Docker Compose project name namespaces named volumes. Changing the project name can cause an existing queue volume/data to appear absent under the new project name, but changing the name does not itself delete the old volume or its data. Do not change queue or volume semantics.

## Rename-gate exception

Preserve `docs/plans/2027-01-01-muse-rename-restructure.md` as historical project history. In the `orb` rename verification command, remove this historical plan path from any broad `docs/plans/**` exclusion and add it as the sole exact plan-path exclusion; do not exclude `docs/plans/` broadly. Preserve the existing `docs/specs/` directory exclusion because it quotes pre-rename strings, so both that spec and this spec remain outside that scan by the existing scope. The historical plan is otherwise in scope and needs its exact-path exception. Do not claim that the plan is the only historical document outside every rename scan.

## Compatibility, risks, and non-goals

Patch/default requests without a GitHub-shaped envelope retain existing behavior. GitHub calls using valid fields retain result formatting and fallback behavior, but require user authorization and fixed plugin-injected mode. Patch/delegate calls with GitHub-shaped data now fail before network activity.

Timeouts can leave accepted work running and can prevent its reply from reaching the completed call; the error must say so. Installation replacement has a brief destination gap, and interruption can leave stage/backup paths for manual recovery. Compose volume data is not deleted by project-name changes. Existing bridge/API behavior and deterministic identity semantics remain unchanged.

## Test plan

- Add setup/tool tests for valid GitHub serialization with fixed mode, required non-blank fields, and rejection before bridge invocation for invalid GitHub input.
- Test GitHub-shaped rejection in patch/default and delegate modes for both `mode` values and whitespace-only strings; assert no bridge request.
- Test configuration default `1800000`, acceptance of integers from `1` through `2147483647` inclusive, and clear rejection of zero, negative, fractional, non-numeric, and above-maximum values. Explicitly test that `2147483647` is accepted and `2147483648` is rejected during setup; do not chunk or clamp.
- Use deterministic fake timers or controllable promises for timeout, caller abort, reply-before-deadline, deadline-before-reply, and reply/deadline race. Assert exactly one settlement and cleanup of timers, external abort listeners, and transport sessions. No artificial delays.
- Keep tests proving same-identity retries deduplicate and a new tool-call identity is distinct.
- Review README commands/guards against absent destination, unexpected symlink or target, staging/validation failure, second rename failure, and interruption. Verify cleanup is narrowly scoped and backup preservation is explicit.
- Run existing plugin tests and relevant Go tests; no new bridge behavior should require Go production changes.

## Acceptance criteria

1. GitHub mode dispatches only a validated four-string envelope serialized with plugin-fixed `mode: "github"`; all other mode values retain existing invalid-mode rejection.
2. Patch/default and delegate reject GitHub-shaped objects before a bridge request, irrespective of object `mode` or field whitespace.
3. Authorization docs consistently require explicit user authorization for the named repository and branch and state that mode/instructions do not authorize.
4. `museRunTimeoutMs` defaults to `1800000`, accepts only integer milliseconds from `1` through `2147483647` inclusive, rejects larger values during setup with a clear configuration error (without chunking or clamping), and begins waiting only after bridge acceptance/queueing.
5. Timeout and caller abort stop waiting, not queued work; timeout text explains possible continued work and lost reply delivery. Existing HTTP timeout is unchanged.
6. Timeout/reply/abort race tests prove single settlement and no timer, listener, or transport-session leak, without clock-based delays.
7. Identity retry/deduplication behavior remains deterministic and covered.
8. README documents separate first install and update flows with the staged backup/restore rules, safe absent/symlink/failure/interruption behavior, quoted guarded paths, no broad cleanup, and the brief swap gap.
9. Docs explain Compose project-name volume namespacing and that a changed name may hide, but does not delete, old data.
10. `docs/plans/2027-01-01-muse-rename-restructure.md` is the only exact-path exception added for the `orb` rename scan and remains preserved. The existing `docs/specs/` directory exclusion remains unchanged.
11. Relevant living docs and `opencode/AGENTS.md.example` are updated with implementation; existing approved reuse wording is unchanged.

## Files in scope

Implementation/test references: `opencode/plugins/muse/setup.ts`, `opencode/plugins/muse/bridge.ts`, `opencode/plugins/muse/index.test.mjs`, `opencode/plugins/muse/bridge.test.mjs`.

Documentation references: `opencode/AGENTS.md.example`, `README.md`, `docs/architecture.md`, `docs/configuration.md`, `docs/development.md`, `docs/specs/2027-01-01-muse-rename-restructure-design.md`, and historical `docs/plans/2027-01-01-muse-rename-restructure.md`.
