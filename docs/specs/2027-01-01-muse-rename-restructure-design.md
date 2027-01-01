# Muse OpenCode Bridge — rename ORB to Muse and restructure the repository

- Date: 2027-01-01
- Status: accepted
- Repository: `muse-opencode-bridge` (checked out as `orb-opencode-bridge`, baseline commit `68fc120`)
- Kind: breaking rename and documentation restructure; adds GitHub mode to the OpenCode plugin. Bridge wire and auth behavior otherwise change only as specified by the rename.

## 1. Summary

The project becomes "Muse OpenCode Bridge". Every `orb`/`Orb`/`ORB` identifier, route, queue
direction, role, env var, install path and hash-input prefix in the repository changes to
`muse`/`Muse`/`MUSE`. All German prose and German runtime strings in code, logs, errors and
docs become English. Structurally the repo drops two orphaned exploratory root markdown files,
grows a `docs/` directory, and keeps `README.md` to four sections.

The wire format changes (`POST /webhook/muse`, `to_muse`, role `muse`, plugin hash prefixes).
This is accepted: the maintainer upgrades both sides (bridge image and the installed OpenCode
plugin) together. Section 10 lists the host-side steps and the health-check consequences.

## 2. Scope and non-goals

In scope:

1. Rename map of section 3 (exact old → new strings).
2. Repository structure of section 4 (new `docs/`, README rewrite, deletions, Makefile target).
3. Dead-code and test-duplication removal of section 5.
4. English translation of all prose and runtime strings (section 6).
5. Acceptance criteria (section 8) and test strategy (section 9).
6. Preserve and test the installed plugin’s `muse_run` GitHub mode as defined in the addendum.

Out of scope — must not change:

- Auth rules: signature v2 construction, bearer handling, 401/403 semantics, nonce persistence
  and fail-closed behaviour, replay window (`5 * time.Minute`), role check order.
- Queue semantics: JSONL log, fsync-before-answer, statuses
  (`pending`, `claimed`, `sending`, `done`, `delivered`, `dead`, `unknown`), claim lease, ack/nack,
  dead-letter after `BRIDGE_MAX_ATTEMPTS`, retention, compaction, resource limits.
- Session routing and reply semantics: deterministic IDs, `reply_to`/`reply_resume`,
  synthetic delivery, `HasKnownSession`, `opencode_result` feedback.
- Network and bind rules: loopback only, production port `8787`, integration-test ports
  `20000–29999`, OpenCode `http://127.0.0.1:4096` only, Tailscale Serve external `443`,
  no Funnel.
- Tool and subagent names: `muse_delegate`, `muse_run`, `muse-developer`.
- Env names that already contain Muse: `BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_MUSE_BEARER_TOKEN`,
  and all other `BRIDGE_*`/`OPENCODE_*` variables.
- The `<background-result kind="muse" ...>` wrapper text and the transport-session prefix
  `ses_muse_`.

## 3. Rename map

### 3.1 Canonical replacements

| Area | Old | New | Files |
|---|---|---|---|
| Go module path | `github.com/DanielHafeneder/orb-opencode-bridge` | `github.com/DanielHafeneder/muse-opencode-bridge` | `go.mod:1`, import in `main.go:19` |
| GitHub repository name | `orb-opencode-bridge` | `muse-opencode-bridge` | renamed manually by the maintainer; GitHub keeps redirects |
| HTTP route | `POST /webhook/orb` | `POST /webhook/muse` | `internal/bridge/server.go:77`, `main.go:188`, all tests, `scripts/docker-integration-test.sh` |
| Handler | `handleOrbWebhook` | `handleMuseWebhook` | `internal/bridge/server.go:263,267,77` |
| Route `/webhook/opencode` | unchanged | unchanged | — |
| Queue direction | `to_orb` | `to_muse` | `internal/bridge/queue.go:22`, server, client payloads, tests, script |
| Direction constant | `DirToOrb` | `DirToMuse` | `internal/bridge/queue.go:22` and all references |
| Queue direction | `to_opencode` / `DirToOpenCode` | unchanged | — |
| Role constant | `RoleClaude` | `RoleMuse` | `internal/bridge/auth.go:41` and all references |
| Role value | `"claude"` | `"muse"` | `internal/bridge/auth.go:41`; feeds `nonceHash(role, nonce)` (`nonce_store.go:53-54`) |
| Role value (Go type) | `Role` | unchanged | — |
| Config field | `Config.ClaudeSecret` | `Config.MuseSecret` | `internal/bridge/config.go:19,108,138,144,150` and all tests |
| CLI subcommand | `send-orb` | `send-muse` | `main.go:34-36,60`, README |
| CLI usage/unknown-command | `serve\|healthcheck\|send-orb\|send-opencode\|poll\|ack\|compact` | `serve\|healthcheck\|send-muse\|send-opencode\|poll\|ack\|compact` | `main.go:60` |
| Plugin directory | `opencode/plugins/orb-muse/` | `opencode/plugins/muse/` | all five files below |
| Plugin id | `orb-muse` | `muse` | `opencode/plugins/muse/index.ts:6`, static wiring test |
| Setup function | `setupOrbMuse` | `setupMuse` | `setup.ts:44`, `index.ts:3,8`, `index.test.mjs` |
| Metadata `source` | `"orb-muse"` | `"muse"` | `internal/bridge/opencode.go:290`, `setup.ts:100`, `bridge.ts:139`, tests |
| Idempotency hash input | `` `orb-muse\n...` `` | `` `muse\n...` `` | `bridge.ts:274` |
| Transport hash input | `` `orb-muse-transport\n...` `` | `` `muse-transport\n...` `` | `bridge.ts:281` |
| Transport session prefix | `ses_muse_` | unchanged | `bridge.ts:284` |
| Bridge URL env (plugin) | `ORB_BRIDGE_URL` | `MUSE_BRIDGE_URL` | `bridge.ts:228,233`, README |
| Secret file env (plugin) | `ORB_OPENCODE_SECRET_FILE` | `MUSE_OPENCODE_SECRET_FILE` | `bridge.ts:248,255,268`, README |
| Secret env (plugin) | `DEFAULT_SECRET_ENV = "ORB_OPENCODE_HMAC_SECRET"` + `LEGACY_SECRET_ENV = "BRIDGE_OPENCODE_HMAC_SECRET"` | one canonical `DEFAULT_SECRET_ENV = "BRIDGE_OPENCODE_HMAC_SECRET"`; `LEGACY_SECRET_ENV` removed | `bridge.ts:5-6,258-268` |
| Plugin option `secretEnv` | kept | kept (candidate list `[configuredEnv, DEFAULT_SECRET_ENV]`) | `bridge.ts:258-266` |
| Install paths | `/etc/orb`, `/etc/orb/opencode-hmac-secret` | `/etc/muse`, `/etc/muse/opencode-hmac-secret` | README install section |
| Health `service` field | `"orb-opencode-bridge"` | `"muse-opencode-bridge"` | `internal/bridge/server.go:193` |

### 3.2 Derived renames (required by the "no `orb`" rule)

These strings are not in the approved table but contain `orb` and must change for the gate in
section 8 to pass:

| Item | Old | New | Where |
|---|---|---|---|
| Deterministic-ID hash domain (session) | `"orb-bridge-session:"` | `"muse-bridge-session:"` | `internal/bridge/opencode.go:238` |
| Deterministic-ID hash domain (message) | `"orb-bridge:"` | `"muse-bridge:"` | `internal/bridge/opencode.go:249` |
| Deterministic-ID hash domain (synthetic) | `"orb-bridge-synthetic:"` | `"muse-bridge-synthetic:"` | `internal/bridge/opencode.go:256` |
| Plugin error prefix | `Orb-Bridge` | `Muse bridge` | `bridge.ts:233,236,239,242,255,268,312,364,367,372,403,409` |
| Test names | `TestOpenCodeToOrbFlow`, `TestOrbToOpenCodeWorkerDelivery`, `TestOrbWebhookValidation`, `TestClaudeCannotTouchToOpenCodeOrForgeEvents` | `TestOpenCodeToMuseFlow`, `TestMuseToOpenCodeWorkerDelivery`, `TestMuseWebhookValidation`, `TestMuseCannotTouchToOpenCodeOrForgeEvents` | `server_test.go:109,139,168`; `security_test.go:74` |
| Test helper variable | `claude` | `muse` | `security_test.go:27,75,181,283,330` |
| Test secret value (Go) | `"claude-test-secret-mindestens-32-zeichen!!"` | `"muse-test-secret-mindestens-32-zeichen!!"` (keep length ≥ 32) | `auth_test.go:10` |
| Test secret value (script) | `MUSE_SECRET="claude-itest-secret-mindestens-32-zeichen!!"` | `MUSE_SECRET="muse-itest-secret-mindestens-32-zeichen!!"` | `scripts/docker-integration-test.sh:45` |
| Test-only env name (plugin test) | `ORB_TEST_SECRET` | `MUSE_TEST_SECRET` | `index.test.mjs:8,18` |
| Docker image and label | `orb-opencode-bridge:integration-test`, `orb-opencode-bridge.integration-test` | `muse-opencode-bridge:integration-test`, `muse-opencode-bridge.integration-test` | `scripts/docker-integration-test.sh:31,38,55,62,160,353` |

Consequence of the deterministic-ID domain change: OpenCode/Muse message IDs and session IDs
derived from a given queue ID differ from the pre-rename values. The old queue log is discarded
during the upgrade (section 10), so no cross-version idempotency is expected.

Consequence of role value `"claude"` → `"muse"`: nonce hashes in the nonce file change, so
nonces consumed under the old role are not recognised under the new role for up to the replay
window (`5 * time.Minute`). Section 10 removes the window by stopping the bridge during upgrade.

### 3.3 Explicitly unchanged

`BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_OPENCODE_HMAC_SECRET`, `BRIDGE_MUSE_BEARER_TOKEN`,
`BRIDGE_URL`, `BRIDGE_HOST`, `BRIDGE_PORT`, `BRIDGE_DB`, `BRIDGE_NONCE_DB`,
`BRIDGE_MAX_BODY_BYTES`, `BRIDGE_MAX_QUEUE_ITEMS`, `BRIDGE_MAX_STORED_QUEUE_ITEMS`,
`BRIDGE_MAX_QUEUE_LOG_BYTES`, `BRIDGE_DONE_RETENTION_DAYS`,
`BRIDGE_DEAD_LETTER_RETENTION_DAYS`, `BRIDGE_MAX_ATTEMPTS`, `BRIDGE_RATE_PER_MINUTE`,
`BRIDGE_OPENCODE_WAIT`, `OPENCODE_URL`, `OPENCODE_SERVER_USERNAME`,
`OPENCODE_SERVER_PASSWORD`, `OPENCODE_DEFAULT_AGENT`, `OPENCODE_DEFAULT_PROVIDER_ID`,
`OPENCODE_DEFAULT_MODEL_ID`, tool names `muse_delegate`/`muse_run`, subagent
`muse-developer`, Docker volume `bridge-data`, `/health`, `/webhook/opencode`, `/queue/claim`,
`/queue/ack`, `/queue/nack`, statuses, `idempotency_key` format `muse:<hex>`.

### 3.4 Occurrence inventory (baseline `68fc120`)

Case-insensitive substring count of `orb` per file. Counts include the German words
`vorbereiten`/`vorbeigeht`/`vorbehalten` and every word containing `forbidden` (`forbidden`,
`ErrForbidden`, `ErrReplyForbidden`, `StatusForbidden`), which are not renames.

| File | Matches |
|---|---|
| `internal/bridge/security_test.go` | 46 |
| `internal/bridge/server.go` | 45 |
| `README.md` | 36 (full rewrite) |
| `internal/bridge/queue.go` | 24 |
| `internal/bridge/queue_test.go` | 32 |
| `internal/bridge/routing_test.go` | 32 |
| `opencode/plugins/orb-muse/bridge.ts` | 22 |
| `internal/bridge/auth_test.go` | 19 |
| `scripts/docker-integration-test.sh` | 19 |
| `internal/bridge/bearer_test.go` | 16 |
| `opencode/plugins/orb-muse/index.test.mjs` | 16 |
| `main.go` | 16 |
| `internal/bridge/server_test.go` | 14 |
| `internal/bridge/fault_injection_test.go` | 7 |
| `internal/bridge/nonce_store_test.go` | 6 |
| `opencode/plugins/orb-muse/bridge.test.mjs` | 5 |
| `internal/bridge/opencode.go` | 4 |
| `opencode/plugins/orb-muse/index.ts` | 3 |
| `opencode/plugins/orb-muse/setup.ts` | 3 |
| `.env.example` | 2 |
| `go.mod` | 1 |
| `Dockerfile` | 1 (`vorbereiten`) |
| `internal/bridge/config.go` | 1 |
| `internal/bridge/opencode_test.go` | 1 |
| `opencode/AGENTS.md.example` | 1 |

Total 372 substring matches, of which 35 lines (in `queue.go`, `server.go`, `routing_test.go`,
`security_test.go`, `bridge.test.mjs`, `index.test.mjs`) match only because the Go identifier
`Forbidden` is a substring; those stay. All other matches map to the rules above.
`meta_muse_spark_opencode_delegation_strategy.md`,
`opencode_codex_integration_guide.md`, `docker-compose.yml`, `Makefile`, `.gitignore`,
`internal/bridge/client.go`, `internal/bridge/nonce_store.go` contain no `orb`.

## 4. Repository structure

### 4.1 Target tree

```
README.md
docs/architecture.md
docs/configuration.md
docs/development.md
docs/specs/2027-01-01-muse-rename-restructure-design.md
main.go
internal/bridge/*.go                    (code + tests, renamed symbols)
opencode/plugins/muse/index.ts
opencode/plugins/muse/setup.ts
opencode/plugins/muse/bridge.ts
opencode/plugins/muse/index.test.mjs
opencode/plugins/muse/bridge.test.mjs
opencode/plugins/muse/test-fixtures.mjs
opencode/AGENTS.md.example
scripts/docker-integration-test.sh
Dockerfile
docker-compose.yml
.env.example
Makefile
.gitignore
```

Moves and renames are plain file moves/renames so git history follows the files
(`git log --follow` keeps showing the pre-rename commits).

### 4.2 Deletions

Delete `meta_muse_spark_opencode_delegation_strategy.md` (759 lines) and
`opencode_codex_integration_guide.md` (704 lines). Both are orphaned exploratory notes with no
references anywhere in the repository (verified by grep for both file names).

### 4.3 Documentation files

| File | Content |
|---|---|
| `README.md` | Four sections only: "What is it?", "How does it work?", "OpenCode install", "Bridge server setup". English, human tone (written with the humanizer skill), no ORB wording. Links to `docs/architecture.md`, `docs/configuration.md`, `docs/development.md`; links to `opencode/AGENTS.md.example`. No duplicate security essay, no env-var reference list, no test command list, no queue/retention internals. Installation commands use `opencode/plugins/muse`, `<protected-secret-directory>`, `<protected-secret-file>`, `MUSE_BRIDGE_URL`, `MUSE_OPENCODE_SECRET_FILE`, `BRIDGE_OPENCODE_HMAC_SECRET`, and the `opencode.json` `plugins` example with package path `<OpenCode workspace>/.opencode/plugins/muse`. |
| `docs/architecture.md` | Internals moved out of README: route/role auth table; signature v2 and Muse bearer; queue, persistence, resource limits, delivery and reply semantics; session routing and synthetic replies; security boundary ("prompt ≠ sandbox") and logging rules; network, Docker and Tailscale Serve (including the `tailscale serve --bg --https=443 8787` instructions and "never funnel"). |
| `docs/configuration.md` | Env var reference for bridge, CLI and plugin (`BRIDGE_*`, `OPENCODE_*`, `MUSE_BRIDGE_URL`, `MUSE_OPENCODE_SECRET_FILE`), defaults and validation rules; states that `.env.example` is the canonical key list. Required-vs-optional and the 32-character / 43-character / mutual-distinctness rules are listed. |
| `docs/development.md` | Test commands (`go vet ./...`, `go test ./... -count=1`, `go test ./... -count=1 -race`, `node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs`), why `--experimental-strip-types` (Node 22 runs the `.ts` plugin sources directly), toolchain versions (Go 1.24, Node 22), `make` targets, and the Docker integration test including the note that it must be run on a Docker host. |
| `docs/specs/2027-01-01-muse-rename-restructure-design.md` | This spec. Contains the string `ORB` in the rename table; excluded from the grep gate. |

### 4.4 Makefile

Keep all existing targets (`build`, `test`, `test-race`, `vet`, `fmt`, `run`, `docker-test`) and
add:

```make
.PHONY: build test test-race vet fmt run docker-test plugin-test

plugin-test:
	node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
```

### 4.5 Script, Docker, compose, `.env.example`

- `scripts/docker-integration-test.sh`: update image name, test label, `/webhook/orb` → `/webhook/muse`,
  `"direction":"to_orb"` → `"direction":"to_muse"` (lines 267, 268, 270, 271, 273, 274, 281, 288,
  297, 298, 305), comments and echo text to English, and translate messages to English. No new
  wait loops or retries; existing readiness checks (`wait_health` on label, running state,
  `BRIDGE_PORT` env and in-container healthcheck) stay as they are.
- `Dockerfile`, `docker-compose.yml`, `.env.example`: translate comments to English; the only
  functional edits are comment-only. `.env.example:4` and `:33` lose the word ORB, and comment
  text for `BRIDGE_OPENCODE_HMAC_SECRET` notes it is also the plugin secret env
  (`BRIDGE_OPENCODE_HMAC_SECRET`).
- `opencode/AGENTS.md.example:3`: ``The `muse` plugin provides two explicit paths:``.

## 5. Dead code and duplication removal

### 5.1 Remove (zero production and zero test callers)

| Symbol | Location |
|---|---|
| `Queue.Counts` | `internal/bridge/queue.go:930` |
| `Queue.HasDeliveredSession` | `internal/bridge/queue.go:813` |
| `Verifier.NonceCount` | `internal/bridge/auth.go:197` |
| `Sign` (legacy signature without method/target) | `internal/bridge/auth.go:67` |

`Sign` stays covered as behaviour: the rejection of legacy signatures is still tested. Move the
legacy HMAC computation inline into the fixture block in `security_test.go:175`:

```go
mac := hmac.New(sha256.New, []byte(testSecret))
fmt.Fprintf(mac, "%d.%s.", now, "nonce-http-legacy-12")
mac.Write(body)
sigLegacy := "sha256=" + hex.EncodeToString(mac.Sum(nil))
```

(`crypto/hmac`, `crypto/sha256`, `encoding/hex` imports added to `security_test.go`.)

### 5.2 Keep (test-only seams, coverage-bearing)

`NewQueue` (`queue.go:170`), `Queue.List` (`queue.go:672`), `Queue.LogBytes` (`queue.go:228`),
`Queue.StoredCount` (`queue.go:235`), `OpenCodeClient.Health` (`opencode.go:208`),
`NonceStore.Count` (`nonce_store.go:313`). Do not delete these.

### 5.3 Consolidate duplicated test setup

1. `Config` literals: `config_test.go:26,58,117` and `security_test.go:222` each build a full
   `&Config{...}`. Replace all four with a `testConfig()` base (`server_test.go:15-20`) plus
   per-test field overrides. `testConfig()` itself is renamed consistently (field
   `ClaudeSecret` → `MuseSecret`). Where a test needs `MaxBodyBytes: 1024`,
   `MaxQueueItems: 100`, `MaxAttempts: 3`, `RatePerMinute: 120` instead of the `testConfig()`
   values (`256*1024`, `1000`, `3`, `10000`), set those fields explicitly in the test after
   `testConfig()` so validation boundaries stay unchanged.
2. Plugin synthetic event fixture: the `session.inbox.enqueued` object literal appears twice,
   in `index.test.mjs:131-145` and `index.test.mjs:195-209`; a `syntheticEvent` helper already
   exists in `bridge.test.mjs:168-184`. Extract the helper into a shared fixture module
   (e.g. `opencode/plugins/muse/test-fixtures.mjs`) that exports `syntheticEvent`, and import
   it from both test files. The helper's metadata literal becomes `{ source: "muse", queueID,
   ...metadata }` and the description becomes `Muse reply (queue ID ${queueID})`.

No security-coverage test and no test with a unique assertion is deleted. Test edits are
limited to: renamed identifiers/paths/env names, translated German strings, the legacy-signature
fixture change above, the four `Config` literal consolidations, and the shared plugin fixture.

## 6. English translation

Scope: every German comment, log message, error string, test message and doc line in
`main.go`, `internal/bridge/*.go` (including tests), `opencode/plugins/muse/*.ts`,
`opencode/plugins/muse/*.mjs`, `scripts/docker-integration-test.sh`, `Dockerfile`,
`docker-compose.yml`, `.env.example`, `Makefile` comments, `README.md`, `docs/*`.

Rules:

- Translate meaning, keep every identifier, env name, route, header name, status value and
  numeric limit byte-for-byte.
- Error strings that are returned to HTTP clients stay generic: no prompts, no OpenCode
  response bodies, no secrets (the log/payload marker tests in `security_test.go:335-352` and
  `opencode_test.go:322,348` must keep passing unchanged in intent).
- Tests that pin production text and their production strings change together:

| Production string | New English | Test assertion |
|---|---|---|
| `queue.go:303` `"Queue-Log beschaedigt: Zeile %d ist kein gueltiges JSON: %w"` | `"queue log corrupted: line %d is not valid JSON: %w"` | `queue_test.go:241` `"Zeile 2"` → `"line 2"` |
| `queue.go:309` `"Queue-Log beschaedigt: Zeile %d: %w"` | `"queue log corrupted: line %d: %w"` | same |
| `queue.go:351` `"Queue-Log-Zeile laenger als %d Bytes"` | `"queue log line longer than %d bytes"` | none |
| `nonce_store.go:126,132` `"Nonce-Datei beschaedigt: Zeile %d"` | `"nonce file corrupted: line %d"` | none (marker assertion only) |
| `opencode.go` `"Muse-Antwort (Queue-ID " + replyTo + ")"` | `"Muse reply (queue ID " + replyTo + ")"` | `opencode_test.go:565`, `routing_test.go:216`, `bridge.test.mjs:178` fixture |
| `bridge.ts:115,153-155,173,184` abort/stream/queue-ID errors | `"Muse reply aborted"`, `"Muse reply stream ended without delivering a reply"`, `"Muse queue ID missing"`, `"Muse queue ID was not set"` | `bridge.test.mjs:301` `/abgebrochen/` → `/aborted/`; `:306` `/Stream beendet/` → `/stream ended/` |

- The window text `<background-result kind="muse" queue="..." state="completed">` and its
  line breaks are not changed.
- `config_test.go:67` asserts the literal `OPENCODE_SERVER_PASSWORD`, which is unchanged.

## 7. Invariants

After the change, with equal secrets and equal payloads, the bridge produces the same HTTP
status codes, JSON response shapes, queue states and transitions, retry/lease/dead-letter
decision, session-routing decisions, and log redaction properties as at `68fc120`. The bridge’s
auth, wire, queue, and routing behavior remain unchanged apart from the specified renames and
English text. The sole additional behavior change is the plugin’s `muse_run` mode; patch mode
remains unchanged, and GitHub mode follows the addendum.

## 8. Acceptance criteria

All commands run from the repository root.

1. `go vet ./...` exits 0 (Go 1.24).
2. `go test ./... -count=1` passes.
3. `go test ./... -count=1 -race` passes.
4. `node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs`
   passes (Node 22); `make plugin-test` runs the same command and passes.
5. `docker compose config` exits 0.
6. `scripts/docker-integration-test.sh` contains no `/webhook/orb`, `to_orb`,
   `orb-opencode-bridge`, `claude` and no German text; `sh -n scripts/docker-integration-test.sh`
   exits 0. The Docker integration test itself is run manually on a Docker host (cannot run in
   this environment) and is expected to pass there.
7. No `orb` left in code, tests, script, Docker and config files:
   `grep -rin 'orb' --exclude-dir=.git --exclude-dir=specs . | grep -vi 'forbidden'` prints
   nothing. Plain `grep -rin 'orb' --exclude-dir=.git --exclude-dir=specs .` is expected to
   print only lines containing `forbidden` case-insensitively (the Go identifiers
   `ErrForbidden`, `ErrReplyForbidden`, `StatusForbidden` and the JSON value
   `{"error":"forbidden"}` in tests, 35 lines at baseline); any other match is a defect.
   `docs/specs/` is excluded because this spec quotes the old strings.
8. `grep -rIn 'claude\|Claude\|ClaudeSecret' main.go internal opencode scripts Dockerfile docker-compose.yml .env.example Makefile | grep -v 'claude-sonnet-4-5'`
   prints nothing (the OpenCode model ID `claude-sonnet-4-5` in `routing_test.go:53,60,98,100`
   is a real model name and stays).
9. No German text remains in Go and TypeScript/JavaScript sources, script comments/messages,
   Docker files, `.env.example`, Makefile, README or `docs/*` (reviewer spot check: `ue`/`ae`/`oe`
   transliterations, `Fehler`, `ungueltig`, `Anfrage`, `Antwort`, `Zeile`, `beschaedigt`, `druecken`
   gone; German articles and umlauts gone).
10. `README.md` contains exactly the four sections listed in 4.3, links to all three docs files,
    and contains no `ORB`/`Orb`/`orb` wording; `docs/configuration.md` names `.env.example` as
    the canonical key list.
11. `meta_muse_spark_opencode_delegation_strategy.md` and
    `opencode_codex_integration_guide.md` are deleted.
12. `go.mod` declares `module github.com/DanielHafeneder/muse-opencode-bridge`, and `main.go`
    imports `github.com/DanielHafeneder/muse-opencode-bridge/internal/bridge`.
13. `git log --follow --oneline opencode/plugins/muse/bridge.ts` lists the pre-rename commits
    (history preserved, file moved, not rewritten); same check for
    `opencode/plugins/muse/index.ts` and `internal/bridge/server.go`.
14. `git diff` shows deletions of `Queue.Counts`, `Queue.HasDeliveredSession`,
    `Verifier.NonceCount` and `Sign` in production code, and shows `NewQueue`, `Queue.List`,
    `Queue.LogBytes`, `Queue.StoredCount`, `OpenCodeClient.Health`, `NonceStore.Count` still
    present.
15. The legacy-signature test still expects `401` for a signature computed without method and
    target, now computed inline in the test.
16. Behaviour unchanged: every test from baseline still exists (only renamed/translated as
    listed in 5.3 and 6); no assertion was removed without a replacement; the marker-based
    redaction and 401/403 matrix tests are unchanged in intent.
17. Omitted or `patch` mode preserves the patch flow; `github` mode is supported; other values are rejected.
18. GitHub mode validates required task fields, formats valid structured results, and falls back to raw Muse output for unstructured responses.
19. Existing correlation and cleanup behavior remains covered, and the mode adds no bridge route or auth change.
20. GitHub mode is used only after the user explicitly authorizes work on the named repo and branch, as required by tool/agent usage instructions; this authorization is not represented by a separate API field.

## 9. Test strategy

- Unit and HTTP tests: existing Go suite (`internal/bridge/*_test.go`) is the regression net;
  the rename is validated by the suite passing after mechanical renames and string updates.
- Legacy signature rejection: inline fixture in `security_test.go` (section 5.1) keeps the 401
  assertion for schema v1 without keeping `Sign` in production code.
- Plugin tests: `bridge.test.mjs` covers HMAC v2, idempotency/transport IDs, retries, watcher;
  `index.test.mjs` covers `setupMuse` with a mocked OpenCode context and the static
  `Plugin.define` wiring (`id: "muse"`, `await setupMuse(ctx, Schema)`). The shared
  `syntheticEvent` fixture keeps both files on the same metadata contract
  (`source: "muse"`, `<background-result kind="muse">` text).
- Wire contract checks worth keeping explicit after the rename: `POST /webhook/muse` with
  `to_muse` claim/ack/nack; `/webhook/opencode` unchanged; `metadata.source == "muse"`.
- Docker integration test: `make docker-test` on a Docker host; it must exercise
  `/webhook/muse`, `to_muse`, image `muse-opencode-bridge:integration-test` and label
  `muse-opencode-bridge.integration-test`. Not runnable in this environment — record it as a
  manual host check in the change report.

## 10. Upgrade notes (breaking change, host side)

These are operator steps and belong in the change description, not in code:

1. Stop the old bridge container, drain remaining messages with the old CLI
   (`./bridge poll` → `./bridge ack <id>`, `./bridge send-opencode`, `./bridge send-orb` as applicable).
2. Remove the queue and nonce files from the `bridge-data` volume
   (`/data/bridge-queue.jsonl`, `/data/bridge-queue.jsonl.nonces.jsonl`). Reason: the old log
   contains `"direction":"to_orb"`, which the renamed binary rejects at replay with a clear
   corrupt-line error, and old nonce hashes use role `"claude"`.
3. Deploy the renamed image (`docker compose up -d --build`); GitHub redirects the renamed
   remote/module path, and `.env` keys (`BRIDGE_*`) are unchanged.
4. On the OpenCode side replace the plugin directory: remove
   `/srv/opencode/workspace/.opencode/plugins/orb-muse`, copy `opencode/plugins/muse`, and
   switch env/options to `MUSE_BRIDGE_URL`, `MUSE_OPENCODE_SECRET_FILE`,
   `BRIDGE_OPENCODE_HMAC_SECRET` (previously accepted `ORB_OPENCODE_HMAC_SECRET` is no longer
   read), and the plugin package path in `opencode.json` to
   `/srv/opencode/workspace/.opencode/plugins/muse`.
5. Move `/etc/orb/opencode-hmac-secret` to `/etc/muse/opencode-hmac-secret` and update the
   OpenCode service environment. Secrets themselves do not change.
6. Any external script or Muse-side tooling using `bridge send-orb`, `/queue/claim` with
   `direction=to_orb`, or `POST /webhook/orb` must be updated to `send-muse`, `to_muse`,
   `/webhook/muse`.

## 11. Risks and limits

- Wire break: a bridge and plugin at different rename states reject each other (403/400/401
  depending on route and role). Both sides are upgraded in the same maintenance window
  (section 10).
- Deterministic session and message IDs change for the same queue ID (section 3.2); after the
  queue file reset there are no old IDs to collide with.
- The plugin tests load `.ts` sources directly and therefore need Node 22 with
  `--experimental-strip-types`; documented in `docs/development.md` and wired into
  `make plugin-test`.
- The Docker integration test is only verifiable on a Docker host; it is part of the manual
  host check, not of the local gate.
- Translate German prose by meaning, not word-for-word; the humanizer pass applies to
  `README.md` and the three `docs/` files.

## Addendum: GitHub mode and public plugin reuse

- The repository is the source of truth for the OpenCode plugin. Keep the installed plugin’s `muse_run` GitHub-mode behavior in the repository while applying the planned Muse renames and environment-variable changes. Do not restore legacy `ORB_*` names or legacy secret fallback.
- `muse_run` accepts an optional `mode`: omitted or `patch` uses patch mode; `github` uses GitHub mode. Reject other values. GitHub-mode task JSON includes `repo`, `branch`, `base_commit`, and `instructions`, and returns Muse’s structured commit result when valid; otherwise, return Muse’s raw response. Preserve queue correlation, cleanup, and the existing authentication protocol.
- Use GitHub mode only after the user explicitly authorizes work on the named repo and branch, as required by tool/agent usage instructions. This is instruction-level policy, not a separate API field or runtime validation. Patch/default mode is unchanged.
- Tests cover the default patch mode, GitHub-mode result handling, and fallback for an unstructured Muse response.
- Public reuse is from the GitHub repository as a local OpenCode plugin directory. A package manifest or npm publication is out of scope; OpenCode can load a local plugin directory from its root `index.ts`.
- README’s fourth section is named “Bridge server setup.” Document that `BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_MUSE_BEARER_TOKEN`, and `BRIDGE_OPENCODE_HMAC_SECRET` are all required by the current bridge. Muse’s connector may authenticate with Bearer; the OpenCode plugin signs its requests with the OpenCode HMAC secret.
