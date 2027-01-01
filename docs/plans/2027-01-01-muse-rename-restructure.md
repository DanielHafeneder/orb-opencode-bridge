# Muse OpenCode Bridge — Rename and Restructure Implementation Plan

> **For agentic workers:** execute this plan via the orchestrator loop: implement → verify → `code-reviewer` → `git-expert` commit. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Rename `orb` identifiers and related values to `muse`, translate German prose and runtime strings, remove the four dead symbols, and restructure the docs. Add `muse_run` GitHub mode while keeping patch mode unchanged; bridge auth and wire behavior stay unchanged apart from the planned breaking renames.

**Architecture:** Completed work is recorded below for Tasks 1–3. Remaining work is ordered: (4) sync the repository plugin with approved GitHub mode and tests, (5) finalize the docs drafts, (6) final verification. The wire format changes (`POST /webhook/muse`, `to_muse`, role `"muse"`, plugin hash prefixes); the maintainer upgrades bridge and plugin together. Specialists are Muse-backed and have no workspace access: each task text below is the complete instruction, including exact old→new strings and exact commands.

**Tech Stack:** Go 1.24 stdlib (no dependencies), TypeScript OpenCode 2.7.0 plugin, Node 22 test runner (`--experimental-strip-types`), Docker (Dockerfile, docker-compose.yml, integration shell script).

**Spec:** `docs/specs/2027-01-01-muse-rename-restructure-design.md`

## Global Constraints

- Repository: `/tmp/opencode/orb-opencode-bridge`, branch `feat/muse-rename-restructure`, baseline commit `68fc120`. GitHub repo name changes to `muse-opencode-bridge` manually by the maintainer (out of scope here).
- Wire break accepted: bridge image and installed plugin are upgraded together (spec §10 host steps).
- Unchanged invariants (must not change behaviour): signature v2 construction, bearer handling, 401/403 semantics, nonce persistence and fail-closed behaviour, replay window `5 * time.Minute`, role check order, queue JSONL/fsync/statuses (`pending`, `claimed`, `sending`, `done`, `delivered`, `dead`, `unknown`), claim lease, ack/nack, dead-letter after `BRIDGE_MAX_ATTEMPTS`, retention, compaction, resource limits, deterministic IDs, `reply_to`/`reply_resume`, synthetic delivery, `HasKnownSession`, `opencode_result` feedback, loopback only, production port `8787`, integration-test ports `20000–29999`, OpenCode `http://127.0.0.1:4096` only, Tailscale Serve external `443`, no Funnel.
- Already-Muse names stay: `BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_MUSE_BEARER_TOKEN`, all other `BRIDGE_*`/`OPENCODE_*`, `muse_delegate`, `muse_run`, `muse-developer`, `ses_muse_` transport prefix, `<background-result kind="muse" ...>` wrapper text, `idempotency_key` format `muse:<hex>`, Docker volume `bridge-data`.
- English everywhere in code, comments, logs, errors, tests, scripts, Docker files, `.env.example`, Makefile, README, `docs/*.md` (except `docs/specs/`, which quote the pre-rename strings, and this exact historical plan file, which is preserved as project history).
- No security-coverage test removed. Deletions limited to `Queue.Counts`, `Queue.HasDeliveredSession`, `Verifier.NonceCount`, `Sign`. Kept test seams: `NewQueue`, `Queue.List`, `Queue.LogBytes`, `Queue.StoredCount`, `OpenCodeClient.Health`, `NonceStore.Count`.
- Test edits limited to: renamed identifiers/paths/env names, translated German strings, the inline legacy-signature fixture (Task 1), the four `Config` literal consolidations (Task 1), the shared plugin fixture (Task 2).
- Toolchain (no Go, Node or Docker on PATH by default). Prepend to every shell step:
  `export PATH=/tmp/opencode/toolchain/go/bin:/tmp/opencode/toolchain/node/bin:$PATH GOCACHE=/tmp/opencode/gocache GOPATH=/tmp/opencode/gopath`
  Go 1.24.6, Node 22.14.0.
- Host limits: `docker` daemon socket not accessible (Docker integration test is a manual host check); `go test -race` needs `CGO_ENABLED=1` plus a C compiler, which this host lacks (manual host check); `docker compose config` needs a `.env` file (create from `.env.example`, remove afterwards).
- No artificial delays or new wait loops in code, scripts or tests. Existing readiness checks in `scripts/docker-integration-test.sh` stay as they are.
- Two test-secret literals keep the spelling mandated by the spec replacement table (`Test secret value` rows, spec §3.2), including `mindestens`/`zeichen`: Go `testSecret = "muse-test-secret-mindestens-32-zeichen!!"` (`auth_test.go`), script `MUSE_SECRET="muse-itest-secret-mindestens-32-zeichen!!"` (`scripts/docker-integration-test.sh`). `testOpenCodeSecret` and script `OPENCODE_SECRET` stay unchanged. Do not "fix" these four values.

### Canonical verification snippets

Baseline and task checks use these two German-text gates (run from the repository root, case-sensitive, with the toolchain PATH exported):

```sh
grep -rInE 'ungueltig|gueltig|Fehler|fehlt|Zeile|Antwort|Auftrag|Anfrage|Nachricht|Zustell|abgelehnt|Rueck|Schluessel|waehrend|pruef|loesch|Zeichen|beschaedigt|drueck|moeglich|noetig|laenger|ausserhalb|verschieden|Verzeichnis|Datei|geheim|falsch|kaputt|ueber|fuer|koennen|muessen|waehlen|naechste|Versuch|Richtung|Eigentum|dauerhaft|weitergegeben|unveraendert|verweigert|erwartet|bekam|Befehl|Verwendung|Kompaktierung|laeuft|Fahre|herunter|antwortete' <paths>
```

```sh
grep -rInEw 'der|die|das|und|oder|nicht|nur|muss|darf|wird|werden|ist|sind|fuer|mit|von|auf|aus|bei|nach|vor|wenn|dann|noch|schon|auch|aber|jede|jeder|dieser|diese|dieses|kein|keine|soll|kann|haben|wurde|zwischen|immer|niemals|jetzt|hier|dabei|damit|deshalb|sonst|statt|bereits|unter|ohne|gegen|seit|trotz|wegen|vom|zum|zur' <paths>
```

Expected after a translated task: no output from either gate for the task's file set.

Gate notes:
- The gates are heuristics, not proof. A translated file must also be read for German sentences the patterns miss, and the gates must not be satisfied by weakening English: avoid the English word `die` and avoid English words containing `orb` (for example `absorb`, `orbit`), both of which trip a gate.
- The inert secret literals keep lowercase `mindestens`/`zeichen`; the gates match `Zeichen` (capital) and neither `mindestens` nor `zeichen` lowercase, so those values never trip a gate.
- The gates match German only; the `orb` and `claude` gates from spec §8.7 and §8.8 are quoted verbatim in Task 5.

### Task map

Tasks 1–3 are completed in their existing commits. Tasks 4–5 are complete and reviewed. Task 6's available-environment verification is complete; race and Docker integration checks remain manual host checks because this environment lacks a C compiler/CGO and an accessible Docker daemon.

| Task | Scope | Commit |
|---|---|---|
| 1 — completed | Go bridge rename, English translation, dead-code removal | `refactor(go): rename bridge to Muse, translate to English, drop dead code` |
| 2 — completed | OpenCode plugin rename, English translation, shared fixture | `refactor(plugin): rename orb-muse plugin to muse, translate, share fixture`; six commits squashed by maintainer into `bbd32c5` |
| 3 — completed | Deploy and ops files | `chore(ops): rename deploy files to Muse, translate comments, add plugin-test`; latest Task 3 commit: `0e73873889e1895d81d64056b050f1690bfe38cd` |
| 4 — completed | Mode-only GitHub support and tests | `dc823cbe`; `13197c0`; `b722032`; `c9c85c9` |
| 5 — completed | Finalize README and three docs from drafts | `59e33fa` |
| 6 — completed (available environment) | Final verification gate | no commit; race and Docker integration are manual host checks |

---

### Task 1: Go bridge rename, English translation, dead-code removal

**Files:**
- Modify: `go.mod`, `main.go`, `internal/bridge/auth.go`, `internal/bridge/config.go`, `internal/bridge/queue.go`, `internal/bridge/opencode.go`, `internal/bridge/server.go`, `internal/bridge/nonce_store.go`, `internal/bridge/client.go`
- Modify (tests): `internal/bridge/auth_test.go`, `internal/bridge/bearer_test.go`, `internal/bridge/config_test.go`, `internal/bridge/fault_injection_test.go`, `internal/bridge/nonce_store_test.go`, `internal/bridge/opencode_test.go`, `internal/bridge/queue_test.go`, `internal/bridge/routing_test.go`, `internal/bridge/security_test.go`, `internal/bridge/server_test.go`

**Interfaces:**
- Consumes: baseline `68fc120`.
- Produces (later tasks and docs rely on these exact names): module `github.com/DanielHafeneder/muse-opencode-bridge`; route `POST /webhook/muse`; handler `handleMuseWebhook`; `DirToMuse = "to_muse"`; `DirToOpenCode = "to_opencode"` (unchanged); `RoleMuse Role = "muse"`; `RoleOpenCode Role = "opencode"`; `Config.MuseSecret`; health JSON `{"ok":true,"service":"muse-opencode-bridge"}`; deterministic-ID domains `muse-bridge-session:`, `muse-bridge:`, `muse-bridge-synthetic:`; metadata `source: "muse"`; synthetic description `Muse reply (queue ID <replyTo>)`; CLI subcommand `send-muse`; test helper `testConfig()` (keeps returning `*Config` with `MuseSecret: testSecret`).

- [x] **Step 1: Verify baseline is green**

```sh
export PATH=/tmp/opencode/toolchain/go/bin:/tmp/opencode/toolchain/node/bin:$PATH GOCACHE=/tmp/opencode/gocache GOPATH=/tmp/opencode/gopath
cd /tmp/opencode/orb-opencode-bridge
go vet ./... && go test ./... -count=1 && node --experimental-strip-types --test opencode/plugins/orb-muse/bridge.test.mjs opencode/plugins/orb-muse/index.test.mjs
```

Expected: `go vet` exits 0, `ok ... internal/bridge`, `# pass 20`, `# fail 0`. If red, stop and report.

- [x] **Step 2: Rename the Go module path**

```sh
sed -i 's#github.com/DanielHafeneder/orb-opencode-bridge#github.com/DanielHafeneder/muse-opencode-bridge#' go.mod
```

Expected `go.mod` line 1: `module github.com/DanielHafeneder/muse-opencode-bridge`. (`main.go` import follows in Step 3.)

- [x] **Step 3: Apply the mechanical Go renames**

```sh
files=$(git ls-files '*.go')
sed -i \
 -e 's/DirToOrb/DirToMuse/g' \
 -e 's/RoleClaude/RoleMuse/g' \
 -e 's/ClaudeSecret/MuseSecret/g' \
 -e 's/handleOrbWebhook/handleMuseWebhook/g' \
 -e 's#/webhook/orb#/webhook/muse#g' \
 -e 's/"orb-muse"/"muse"/g' \
 -e 's/"orb-bridge-session:/"muse-bridge-session:/g' \
 -e 's/"orb-bridge-synthetic:/"muse-bridge-synthetic:/g' \
 -e 's/"orb-bridge:/"muse-bridge:"/g' \
 -e 's/orb-opencode-bridge/muse-opencode-bridge/g' \
 -e 's/to_orb/to_muse/g' \
 -e 's/TO_ORB/TO_MUSE/g' \
 -e 's/TestOpenCodeToOrbFlow/TestOpenCodeToMuseFlow/g' \
 -e 's/TestOrbToOpenCodeWorkerDelivery/TestMuseToOpenCodeWorkerDelivery/g' \
 -e 's/TestOrbWebhookValidation/TestMuseWebhookValidation/g' \
 -e 's/TestClaudeCannotTouchToOpenCodeOrForgeEvents/TestMuseCannotTouchToOpenCodeOrForgeEvents/g' \
 $files
grep -n 'func TestMuseCannotTouchToOpenCodeOrForgeEvents' internal/bridge/security_test.go
```

Expected: one match. Only `Claude` becomes `Muse`; the `Or` in `OrForge` stays.

Then the two role/identifier fixes that a global sed would over-reach:

```sh
sed -i 's/"claude"/"muse"/' internal/bridge/auth.go
sed -i 's/\bclaude\b/muse/g' internal/bridge/security_test.go
```

Expected after these: the `Role` const block in `auth.go` reads `RoleMuse     Role = "muse"` next to `RoleOpenCode Role = "opencode"` (Step 9's `gofmt -w` fixes the padding), and `grep -n 'claude' internal/bridge/security_test.go` prints nothing.

- [x] **Step 4: Targeted edits (exact old → new)**

| File | Old | New |
|---|---|---|
| `main.go` (`case`) | `case "send-orb":` | `case "send-muse":` |
| `main.go` (`send-orb` comment) | `// OpenCode -> Orb: bridge send-orb "Text"` | `// OpenCode -> Muse: bridge send-muse "text"` |
| `main.go` (`send-opencode` comment) | `// Orb -> OpenCode: bridge send-opencode "Prompt"` | `// Muse -> OpenCode: bridge send-opencode "prompt"` |
| `main.go` (`poll` comment) | `// bridge poll [to_muse] -- Muse darf nur to_muse abholen.` | `// bridge poll [to_muse] -- Muse may only poll to_muse.` |
| `main.go` (`default`) | `unbekannter Befehl %q (serve\|healthcheck\|send-orb\|send-opencode\|poll\|ack\|compact)` | `unknown command %q (serve\|healthcheck\|send-muse\|send-opencode\|poll\|ack\|compact)` |
| `main.go` lines 1-3 | German header comment | `// Muse <-> OpenCode Bridge: direct webhook channel between Muse and` / `// OpenCode on the mini PC, no Telegram. Loopback/Tailscale only,` / `// every message HMAC-signed. See README.md.` |
| `auth_test.go` `testSecret` | `const testSecret = "claude-test-secret-mindestens-32-zeichen!!"` | `const testSecret = "muse-test-secret-mindestens-32-zeichen!!"` |
| `opencode.go` `description` | `"description": "Muse-Antwort (Queue-ID " + replyTo + ")",` | `"description": "Muse reply (queue ID " + replyTo + ")",` |

Already produced by the Step 3 sed (assert in Step 9, do not edit again): `main.go` import path and `cliSend(bridge.DirToMuse, ...)`; `server.go` health `"service": "muse-opencode-bridge"`; `opencode.go` `"source": "muse"`; all `/webhook/muse` routes; every `to_muse` direction and test payload. The model ID `claude-sonnet-4-5` in `routing_test.go` is untouched.

Strings that must change in tests together with production text (spec §6):

| Production | New English | Test assertion |
|---|---|---|
| `queue.go` `"Queue-Log beschaedigt: Zeile %d ist kein gueltiges JSON: %w"` | `"queue log corrupted: line %d is not valid JSON: %w"` | `queue_test.go` `"Zeile 2"` → `"line 2"` |
| `queue.go` `"Queue-Log beschaedigt: Zeile %d: %w"` | `"queue log corrupted: line %d: %w"` | same (`"line 2"`) |
| `queue.go` `"Queue-Log-Zeile laenger als %d Bytes"` | `"queue log line longer than %d bytes"` | none |
| `nonce_store.go` `"Nonce-Datei beschaedigt: Zeile %d"` (two occurrences, load and compact) | `"nonce file corrupted: line %d"` | none (marker assertion only) |
| `opencode.go` `"Muse-Antwort (Queue-ID " + replyTo + ")"` | `"Muse reply (queue ID " + replyTo + ")"` | `opencode_test.go:565` `"Muse reply (queue ID orig-queue-1)"`; `routing_test.go:216` `"Muse reply (queue ID "+claim.Item.ID+")"`; shared fixture in Task 2 |

- [x] **Step 5: Delete the four dead symbols**

Delete these exact blocks (comment lines included):

1. `internal/bridge/auth.go` — remove `Sign`:

```go
// Sign ist das alte Schema ohne Methode/Ziel. Nur noch fuer Tests der
// Ablehnung alter Signaturen; Server und Client nutzen SignRequest.
func Sign(secret string, timestamp int64, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s.", timestamp, nonce)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
```

2. `internal/bridge/auth.go` — remove `NonceCount`:

```go
// NonceCount ist fuer Tests/Metriken.
func (v *Verifier) NonceCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.nonces)
}
```

3. `internal/bridge/queue.go` — remove `HasDeliveredSession` (comment lines included):

```go
// HasDeliveredSession meldet, ob diese Session-ID von einer bereits an
// OpenCode zugestellten Bridge-Nachricht stammt. Muse darf nur solche
// Sessions fortsetzen, keine fremden/erratenen OpenCode-Sessions.
func (q *Queue) HasDeliveredSession(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, it := range q.items {
		if it.Direction == DirToOpenCode && it.Status == StatusDelivered && it.SessionID == sessionID {
			return true
		}
	}
	return false
}
```

4. `internal/bridge/queue.go` — remove `Counts`:

```go
// Counts fuer Metriken/Health.
func (q *Queue) Counts() map[string]int {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	out := map[string]int{}
	for _, it := range q.items {
		out[it.Direction+"/"+effectiveStatus(it, now)]++
	}
	return out
}
```

Keep everything else. `HasKnownSession` (starts at the comment right after `HasDeliveredSession`) and `Compact` stay.

- [x] **Step 6: Inline the legacy-signature fixture in `security_test.go`**

Add `"crypto/hmac"`, `"crypto/sha256"`, `"encoding/hex"`, `"fmt"` to the import block so it reads (alphabetical, gofmt order):

```go
import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)
```

Replace the legacy block (after Step 3 the path already reads `/webhook/muse`):

```go
	// Altes Signaturschema ohne Methode/Ziel -> 401.
	sigLegacy := Sign(testSecret, now, "nonce-http-legacy-12", body)
	mustCode(t, send(now, "nonce-http-legacy-12", "/webhook/muse", sigLegacy), http.StatusUnauthorized, "Legacy-Signatur")
```

with:

```go
	// Legacy signature schema without method/target -> 401.
	mac := hmac.New(sha256.New, []byte(testSecret))
	fmt.Fprintf(mac, "%d.%s.", now, "nonce-http-legacy-12")
	mac.Write(body)
	sigLegacy := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	mustCode(t, send(now, "nonce-http-legacy-12", "/webhook/muse", sigLegacy), http.StatusUnauthorized, "legacy signature")
```

- [x] **Step 7: Consolidate the four `&Config{}` literals onto `testConfig()`**

`testConfig()` stays in `internal/bridge/server_test.go` (after Step 3 it has `MuseSecret: testSecret`). Replace the three literals in `config_test.go` and one in `security_test.go` with these exact bodies (the explicit limits preserve each test's previous values):

`config_test.go`, `TestConfigValidate` (`base`):

```go
	base := func() *Config {
		cfg := testConfig()
		cfg.MaxBodyBytes = 1024
		cfg.MaxQueueItems = 100
		cfg.MaxAttempts = 3
		cfg.RatePerMinute = 120
		return cfg
	}
```

`config_test.go`, `TestOpenCodePasswordRequiredWithURL` (`base`):

```go
	base := func() *Config {
		cfg := testConfig()
		cfg.OpenCodeURL = "http://127.0.0.1:4096"
		cfg.MaxBodyBytes = 1024
		cfg.MaxQueueItems = 100
		cfg.MaxAttempts = 3
		cfg.RatePerMinute = 120
		return cfg
	}
```

`config_test.go`, `TestConfigQueueResourceLimits` (`base`):

```go
	base := func() *Config {
		cfg := testConfig()
		cfg.MaxBodyBytes = 1024
		cfg.MaxQueueItems = 100
		cfg.MaxAttempts = 3
		cfg.RatePerMinute = 120
		return cfg
	}
```

`security_test.go`, `TestConfigRoleSecretsAndLoopbackOnly` (`base`; the test then uses `c.OpenCodeSecret = c.MuseSecret`):

```go
	base := func() *Config {
		cfg := testConfig()
		cfg.MaxBodyBytes = 1024
		cfg.MaxQueueItems = 100
		cfg.MaxAttempts = 3
		cfg.RatePerMinute = 120
		return cfg
	}
```

- [x] **Step 8: Translate every remaining German comment, log, error and test message to English**

Worklist: read the files in the workspace and enumerate the remaining German lines with the two gates from "Canonical verification snippets" using paths `main.go internal`, plus a read of every `//` comment and every user-facing string. Fix the Go sources and the test sources together so the pinned strings stay in sync.

Rules (spec §6):
- Translate by meaning. Keep identifiers, env names, routes, header names, status values and numeric limits byte-for-byte.
- Error strings returned to HTTP clients stay generic: no prompts, no OpenCode response bodies, no secrets. The marker tests (`security_test.go` log test, `queue_test.go` corrupt-line test, `nonce_store_test.go` corrupt-line test, `opencode_test.go` response-body tests) must keep passing with their marker-only assertions.
- Do not change the `<background-result kind="muse" queue="..." state="completed">` wrapper text or its line breaks.
- Keep the pinned strings from Step 4 exactly.
- Test payload data is German and may be translated (e.g. `"Aufgabe"`→`"task"`, `"Ergebnis"`→`"result"`, `"geheim"`→`"secret"`, `"falsch"`→`"wrong"`, `"quatsch"`→`"garbage"`, `"Baue Feature X"`→`"Build feature X"`), but keep assertions and values consistent within a test. The invalid-direction list in `security_test.go` must stay invalid: `[]string{"", "garbage", "TO_MUSE", "to_muse ", "../to_muse"}`.
- Keep `claude-sonnet-4-5` in `routing_test.go` (real model ID).
- Keep the inert test secret literals from Global Constraints.
- Avoid the English words `die`, `absorb`, `orbit` in comments/strings so the German/`orb` grep gates stay clean.

Wording anchors (use these for the visible runtime strings; the rest by meaning):

| Old | New |
|---|---|
| `"Fehler:"` (main.go) | `"Error:"` |
| `"poll ist nur fuer to_muse erlaubt"` | `"poll is only allowed for to_muse"` |
| `"Verwendung: bridge ack <id>"` | `"usage: bridge ack <id>"` |
| `varName + " fehlt/zu kurz"` | `varName + " is missing or too short"` |
| `"Bridge antwortete mit %d"` | `"bridge answered with %d"` |
| `"Text/Prompt fehlt"` | `"text/prompt is missing"` |
| `"Kompaktierung fehlgeschlagen"` | `"compaction failed"` |
| `"Bridge laeuft"` | `"bridge running"` |
| `"Fahre herunter ..."` | `"shutting down ..."` |
| `"Queue-Log kompaktiert:"` | `"queue log compacted:"` |
| `"bearer auth abgelehnt"` / `"falsche Rolle abgelehnt"` / `"auth abgelehnt"` / `"bearer replay abgelehnt"` | `"bearer auth rejected"` / `"wrong role rejected"` / `"auth rejected"` / `"bearer replay rejected"` |
| `"OpenCode -> Muse"` / `"Muse -> OpenCode zugestellt"` | `"OpenCode -> Muse"` / `"Muse -> OpenCode delivered"` |
| `"Queue-Fehler"` | `"queue error"` |
| `"zu viele Requests"` | `"too many requests"` |
| `"Zustellergebnis unbekannt"` / `"Zustellung fehlgeschlagen"` | `"delivery outcome unknown"` / `"delivery failed"` |
| `ErrStorage` `"persistenter Queue-Speicher im Fehlerzustand"` | `"persistent queue storage in error state"` |
| `ErrNotFound` `"Nachricht nicht gefunden"` | `"message not found"` |
| `ErrAlreadyDone` `"Nachricht bereits erledigt"` | `"message already done"` |
| `ErrInvalidDir` `"ungueltige Richtung"` | `"invalid direction"` |
| `ErrQueueFull` `"Queue voll"` / `ErrQueueLogFull` `"Log-Dateigrenze erreicht"` | `"queue full"` / `"log file limit reached"` |
| `ErrDuplicate` `"Idempotenz-Schluessel bereits vorhanden"` | `"idempotency key already present"` |
| `ErrForbidden` `"Zugriff auf diese Queue-Richtung verboten"` | `"access to this queue direction forbidden"` |
| `ErrReplyForbidden` `"reply_to gehoert zu keinem OpenCode-Auftrag"` | `"reply_to does not belong to an OpenCode task"` |
| `ErrReplyConflict` `"reply_to-Auftrag ist nicht geclaimt"` | `"reply_to task is not claimed"` |
| `"Bridge nicht erreichbar: %w"` (client.go) | `"bridge unreachable: %w"` |
| `auth.go` validation errors (`fehlende Auth-Header`, `ungueltige Signatur`, `Request zu alt oder aus der Zukunft`, `Nonce bereits verwendet (Replay)`, `Nonce konnte nicht persistent verbraucht werden`, `Nonce ungueltig`, `ungueltiges Bearer-Token`) | `missing auth headers`, `invalid signature`, `request too old or from the future`, `nonce already used (replay)`, `nonce could not be consumed persistently`, `invalid nonce`, `invalid bearer token` |
| `config.go` validation errors | translate by meaning, keep every env name and every numeric limit (`8787`, `20000-29999`, `32`, `43`, `4096`, `1..100000`, `0..1000000`, `0..4GiB`, `16KiB`, `1..20`, `1..10000`, `0..3650`) verbatim and keep the error that mentions `OPENCODE_SERVER_PASSWORD` naming that variable |

- [x] **Step 9: Format and verify**

```sh
export PATH=/tmp/opencode/toolchain/go/bin:$PATH GOCACHE=/tmp/opencode/gocache GOPATH=/tmp/opencode/gopath
gofmt -w main.go internal && gofmt -l main.go internal
go vet ./...
go test ./... -count=1
grep -rin 'orb' --include='*.go' main.go internal | grep -vi forbidden
grep -rinE '\bclaude\b|Claude|ClaudeSecret' main.go internal | grep -v 'claude-sonnet-4-5'
grep -rn 'func (q \*Queue) Counts\|func (q \*Queue) HasDeliveredSession\|func (v \*Verifier) NonceCount\|^func Sign(' internal
grep -rn 'func NewQueue\|func (q \*Queue) List\|func (q \*Queue) LogBytes\|func (q \*Queue) StoredCount\|func (c \*OpenCodeClient) Health\|func (s \*NonceStore) Count' internal
grep -n 'muse-opencode-bridge' go.mod main.go
grep -n 'service.*muse-opencode-bridge' internal/bridge/server.go
```

Expected: `gofmt -l` prints nothing; `go vet` exits 0; `go test` prints `ok .../internal/bridge`; first two greps print nothing; dead-symbol grep prints nothing; keep-list grep prints 6 lines; module grep prints `go.mod:1` and `main.go` import; health grep prints one line.

Then run the two German-text gates from "Canonical verification snippets" with paths `main.go internal`; expected: no output.

```sh
grep -rInE 'ungueltig|gueltig|Fehler|fehlt|Zeile|Antwort|Auftrag|Anfrage|Nachricht|Zustell|abgelehnt|Rueck|Schluessel|waehrend|pruef|loesch|Zeichen|beschaedigt|drueck|moeglich|noetig|laenger|ausserhalb|verschieden|Verzeichnis|Datei|geheim|falsch|kaputt|ueber|fuer|koennen|muessen|waehlen|naechste|Versuch|Richtung|Eigentum|dauerhaft|weitergegeben|unveraendert|verweigert|erwartet|bekam|Befehl|Verwendung|Kompaktierung|laeuft|Fahre|herunter|antwortete' main.go internal
grep -rInEw 'der|die|das|und|oder|nicht|nur|muss|darf|wird|werden|ist|sind|fuer|mit|von|auf|aus|bei|nach|vor|wenn|dann|noch|schon|auch|aber|jede|jeder|dieser|diese|dieses|kein|keine|soll|kann|haben|wurde|zwischen|immer|niemals|jetzt|hier|dabei|damit|deshalb|sonst|statt|bereits|unter|ohne|gegen|seit|trotz|wegen|vom|zum|zur' main.go internal
```

`go test ./... -count=1 -race` is a manual host check (needs `CGO_ENABLED=1` and a C compiler; not available here).

- [x] **Step 10: Commit (git-expert)**

```sh
git add go.mod main.go internal/bridge
git commit -m "refactor(go): rename bridge to Muse, translate to English, drop dead code"
```

Do not add `docs/` or `opencode/` in this commit.

---

### Task 2: OpenCode plugin rename, English translation, shared fixture

**Files:**
- Move: `opencode/plugins/orb-muse/` → `opencode/plugins/muse/` (`git mv`, keeps history)
- Modify: `opencode/plugins/muse/index.ts`, `opencode/plugins/muse/setup.ts`, `opencode/plugins/muse/bridge.ts`, `opencode/plugins/muse/bridge.test.mjs`, `opencode/plugins/muse/index.test.mjs`
- Create: `opencode/plugins/muse/test-fixtures.mjs`

**Interfaces:**
- Consumes: unchanged bridge route `POST /webhook/opencode` (Task 1 left it unchanged); Task 1 produces `source: "muse"` and description `Muse reply (queue ID <replyTo>)` so plugin and bridge agree.
- Produces: plugin id `"muse"`, `export async function setupMuse(ctx, Schema)`, `DEFAULT_SECRET_ENV = "BRIDGE_OPENCODE_HMAC_SECRET"` (no `LEGACY_SECRET_ENV`), env `MUSE_BRIDGE_URL`, `MUSE_OPENCODE_SECRET_FILE`, hash inputs `` `muse\n...` `` and `` `muse-transport\n...` ``, unchanged transport prefix `ses_muse_`, `opencode/plugins/muse/test-fixtures.mjs` exporting `syntheticEvent(sessionID, queueID, text, metadata = {})`.

- [x] **Step 1: Move the plugin directory**

```sh
cd /tmp/opencode/orb-opencode-bridge
git mv opencode/plugins/orb-muse opencode/plugins/muse
```

- [x] **Step 2: Mechanical renames**

```sh
sed -i -e 's/setupOrbMuse/setupMuse/g' -e 's/"orb-muse"/"muse"/g' \
  opencode/plugins/muse/index.ts opencode/plugins/muse/setup.ts opencode/plugins/muse/index.test.mjs
sed -i -e 's/ORB_TEST_SECRET/MUSE_TEST_SECRET/g' -e 's/source: "orb-muse"/source: "muse"/g' \
  opencode/plugins/muse/index.test.mjs
sed -i -e 's/to_orb/to_muse/g' -e 's/source: "orb-muse"/source: "muse"/g' \
  -e 's/ungueltige Signatur/invalid signature/' opencode/plugins/muse/bridge.test.mjs
sed -i -e 's/ORB_OPENCODE_HMAC_SECRET/BRIDGE_OPENCODE_HMAC_SECRET/g' \
  -e 's/ORB_OPENCODE_SECRET_FILE/MUSE_OPENCODE_SECRET_FILE/g' \
  -e 's/ORB_BRIDGE_URL/MUSE_BRIDGE_URL/g' \
  -e 's/source !== "orb-muse"/source !== "muse"/' \
  -e 's/`orb-muse/`muse/g' \
  opencode/plugins/muse/bridge.ts
grep -rn 'ORB_' opencode/plugins/muse
grep -rn 'orb-muse' opencode/plugins/muse
```

Expected: the `ORB_` grep prints nothing. The `orb-muse` grep prints exactly one line, the German comment `// orb-muse-Metadaten und die Queue-ID; die Subscription wird bei` in `bridge.ts`, which Step 3 translates. The `` `orb-muse `` and `` `orb-muse-transport `` hash domains in `idempotencyKey`/`transportSessionID` become `` `muse `` / `` `muse-transport ``.

- [x] **Step 3: `bridge.ts` secrets, candidate list, error strings and comments**

Replace the two-constant header (Step 2 has already turned both values into `BRIDGE_OPENCODE_HMAC_SECRET`):

```ts
export const DEFAULT_SECRET_ENV = "BRIDGE_OPENCODE_HMAC_SECRET"
export const LEGACY_SECRET_ENV = "BRIDGE_OPENCODE_HMAC_SECRET"
```

with the single canonical constant:

```ts
export const DEFAULT_SECRET_ENV = "BRIDGE_OPENCODE_HMAC_SECRET"
```

Replace the candidate block in `readSecret`:

```ts
  const candidates = configuredEnv
    ? [configuredEnv, DEFAULT_SECRET_ENV, LEGACY_SECRET_ENV]
    : [DEFAULT_SECRET_ENV, LEGACY_SECRET_ENV]
```

with:

```ts
  const candidates = configuredEnv ? [configuredEnv, DEFAULT_SECRET_ENV] : [DEFAULT_SECRET_ENV]
```

Keep the `secretEnv` option and `const name = configuredEnv || DEFAULT_SECRET_ENV`. Exact error-string replacements (old → new; the `MUSE_*` names are already in place after Step 2):

| Old | New |
|---|---|
| `throw new Error("leer")` (empty secret file, in `readSecret`) | `throw new Error("empty")` |
| `"Orb-Bridge-URL ist ungueltig (bridgeURL / MUSE_BRIDGE_URL)"` | `"Muse bridge URL is invalid (bridgeURL / MUSE_BRIDGE_URL)"` |
| `"Orb-Bridge-URL muss http:// oder https:// nutzen"` | `"Muse bridge URL must use http:// or https://"` |
| `"Orb-Bridge-URL darf keine Zugangsdaten enthalten"` | `"Muse bridge URL must not contain credentials"` |
| `"Orb-Bridge-URL darf keinen Pfad, Query oder Hash enthalten"` | `"Muse bridge URL must not contain a path, query, or hash"` |
| `"Orb-Bridge-Secret konnte nicht aus secretFile / MUSE_OPENCODE_SECRET_FILE gelesen werden"` | `"Muse bridge secret could not be read from secretFile / MUSE_OPENCODE_SECRET_FILE"` |
| `` `Orb-Bridge-Secret fehlt (secretFile / MUSE_OPENCODE_SECRET_FILE oder Umgebungsvariable ${name})` `` | `` `Muse bridge secret is missing (secretFile / MUSE_OPENCODE_SECRET_FILE or environment variable ${name})` `` |
| `"Muse-Antwort abgebrochen"` (two occurrences: `abort` and stream-end) | `"Muse reply aborted"` |
| `"Muse-Antwort-Stream beendet, ohne Antwort zu liefern"` | `"Muse reply stream ended without delivering a reply"` |
| `"Muse-Queue-ID fehlt"` | `"Muse queue ID missing"` |
| `"Muse-Queue-ID wurde nicht gesetzt"` | `"Muse queue ID was not set"` |
| `"Orb-Bridge-Anfrage abgebrochen oder Timeout"` | `"Muse bridge request aborted or timed out"` |
| `"muse_delegate: task darf nicht leer sein"` | `"muse_delegate: task must not be empty"` |
| `` `muse_delegate: task ist zu lang (max ${MAX_TASK_BYTES} Bytes)` `` | `` `muse_delegate: task is too long (max ${MAX_TASK_BYTES} bytes)` `` |
| `"Orb-Bridge antwortete mit ungueltigem JSON"` | `"Muse bridge responded with invalid JSON"` |
| `"Orb-Bridge-Antwort enthaelt keine Queue-ID"` | `"Muse bridge response contains no queue ID"` |
| `` `Orb-Bridge lehnte Delegation ab (HTTP ${response.status})${detail}` `` | `` `Muse bridge rejected the delegation (HTTP ${response.status})${detail}` `` |
| `lastError.message.startsWith("Orb-Bridge lehnte Delegation ab")` | `lastError.message.startsWith("Muse bridge rejected the delegation")` |
| `"Netzwerkfehler"` | `"network error"` |
| `` `Orb-Bridge nicht erreichbar (${input.bridgeURL}): ${reason}` `` | `` `Muse bridge unreachable (${input.bridgeURL}): ${reason}` `` |

Then translate the remaining German comments in `bridge.ts` and `setup.ts` (e.g. `bridge.ts`: `watchMuseReply` header block, the JSDoc on `expect`/`WatchOptions.closeTimeoutMs`, the `reply.catch` note, the buffers-before-`expect` note, the buffered-reply note, the `close()` teardown block; `setup.ts`: the `setupMuse` header comment, the transport-session comment, the subscribe-before-queueing note) by meaning. Do not change the `DELEGATE_DESCRIPTION`, `RUN_DESCRIPTION` or `MUSE_DEVELOPER_INSTRUCTIONS` text.

- [x] **Step 4: Create the shared fixture module**

```sh
cat > opencode/plugins/muse/test-fixtures.mjs <<'EOF'
// Shared synthetic inbox event fixture for the Muse plugin tests.
export function syntheticEvent(sessionID, queueID, text, metadata = {}) {
  return {
    type: "session.inbox.enqueued",
    data: {
      sessionID,
      inboxID: `msg_${queueID}`,
      item: {
        type: "synthetic",
        payload: {
          text: `<background-result kind="muse" queue="${queueID}" state="completed">\n${text}\n</background-result>`,
          description: `Muse reply (queue ID ${queueID})`,
          metadata: { source: "muse", queueID, ...metadata },
        },
      },
    },
  }
}
EOF
```

- [x] **Step 5: Use the fixture in `bridge.test.mjs` and translate its German test text**

Add the import after the `./bridge.ts` import block:

```js
import { syntheticEvent } from "./test-fixtures.mjs"
```

Delete the module-level `function syntheticEvent(sessionID, queueID, text, metadata = {}) {` … `}` block that sits between the `test("definite 4xx rejection is not retried", ...)` test and the `test("unwrapMuseReply removes only the matching wrapper", ...)` test; the shared module replaces it. Then apply (old → new):

| Old | New |
|---|---|
| `const wrapped = '<background-result kind="muse" queue="queue-1" state="completed">\nAntwort\n</background-result>'` | `const wrapped = '<background-result kind="muse" queue="queue-1" state="completed">\nReply\n</background-result>'` |
| `assert.equal(unwrapMuseReply(wrapped, "queue-1"), "Antwort")` | `assert.equal(unwrapMuseReply(wrapped, "queue-1"), "Reply")` |
| `assert.equal(unwrapMuseReply("Klartext", "queue-1"), "Klartext")` | `assert.equal(unwrapMuseReply("plain text", "queue-1"), "plain text")` |
| `control.push(syntheticEvent("ses_transport", "queue-1", "Antwort"))` + `assert.equal(await watcher.wait(), "Antwort")` | `control.push(syntheticEvent("ses_transport", "queue-1", "Reply"))` + `assert.equal(await watcher.wait(), "Reply")` |
| `control.push(syntheticEvent("ses_transport", "queue-early", "fruehe Antwort"))` + `assert.equal(await watcher.wait(), "fruehe Antwort")` | `control.push(syntheticEvent("ses_transport", "queue-early", "early reply"))` + `assert.equal(await watcher.wait(), "early reply")` |
| `syntheticEvent("ses_transport", "queue-other", "falsch")` and the two inline `payload: { text: "falsch", ... }` fixtures | `"wrong"` in all three (`"wrong"` anywhere else in the file too) |
| `assert.rejects(aborted.wait(), /abgebrochen/)` | `assert.rejects(aborted.wait(), /aborted/)` |
| `assert.rejects(ended.wait(), /Stream beendet/)` | `assert.rejects(ended.wait(), /stream ended/)` |
| `` `close dauerte ${elapsed} ms` `` | `` `close took ${elapsed} ms` `` |
| `new Error("cleanup kaputt")` | `new Error("cleanup failed")` |
| `"gesunder Stream darf nicht auf den Timeout warten"` | `"a healthy stream must not wait for the timeout"` |
| German comments (stuck stream, cleanup-error block) | English by meaning |

- [x] **Step 6: Use the fixture in `index.test.mjs` and translate its German text**

Add after the `./bridge.ts` import:

```js
import { syntheticEvent } from "./test-fixtures.mjs"
```

Replace the first inline event literal (in `muse_run creates transport session, correlates reply and cleans up`) with:

```js
  const events = (async function* () {
    yield syntheticEvent(transportID, "q-run", "Patch ok")
  })()
```

Replace the second inline event literal (in `muse_run result survives cleanup failure`) with:

```js
  const events = (async function* () {
    yield syntheticEvent(transportID, "q-run", "Reply")
  })()
```

Then apply (old → new):

| Old | New |
|---|---|
| `{ task: "Termin morgen?" }` | `{ task: "Dentist tomorrow?" }` |
| `assert.match(result.content, /Antwort/)` | `assert.match(result.content, /Reply/)` |
| `test("index.ts verdrahtet Plugin.define mit setupMuse (statisch)", async () => {` | `test("index.ts wires Plugin.define with setupMuse (static)", async () => {` |
| The German comment block inside that test (`Einschränkung: ...`) | English: `// Limitation: index.ts imports @opencode/plugin and effect, which are not installed here, so the actual Plugin.define entry point cannot run. The wiring is checked in the source; behaviour itself is covered above through setupMuse() with a mocked context.` |

Keep the static assertions matching the new source: `assert.match(src, /id:\s*"muse"/)` and `assert.match(src, /await setupMuse\(ctx, Schema\)/)` (produced by Step 2).

- [x] **Step 7: Verify**

```sh
export PATH=/tmp/opencode/toolchain/node/bin:$PATH
cd /tmp/opencode/orb-opencode-bridge
node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
grep -rin 'orb' opencode/plugins/muse | grep -vi forbidden
grep -rinE 'claude' opencode/plugins/muse
grep -rn 'LEGACY_SECRET_ENV\|ORB_' opencode/plugins/muse
```

Expected: `# tests 20`, `# pass 20`, `# fail 0`; grep for `orb` prints only `forbidden` lines (or nothing after the second filter); the other two greps print nothing.

Run the two German-text gates with path `opencode/plugins/muse`; expected: no output.

- [x] **Step 8: Commit (git-expert)**

```sh
git add opencode/plugins/muse/setup.ts opencode/plugins/muse/index.test.mjs
git commit -m "refactor(plugin): rename orb-muse plugin to muse, translate, share fixture"
```

`git add` on the moved directory records the renames (use `git add -A opencode/plugins` so the deletion of `orb-muse` is staged too).

---

### Task 3: Deploy and ops files

**Files:**
- Modify: `scripts/docker-integration-test.sh`, `Dockerfile`, `docker-compose.yml`, `.env.example`, `Makefile`, `opencode/AGENTS.md.example`
- Delete: `meta_muse_spark_opencode_delegation_strategy.md`, `opencode_codex_integration_guide.md`

**Interfaces:**
- Consumes: Task 1 output (route `/webhook/muse`, `to_muse`, `DirToMuse`, health `service: "muse-opencode-bridge"`), Task 2 output (plugin dir `opencode/plugins/muse`).
- Produces: image/label `muse-opencode-bridge:integration-test` / `muse-opencode-bridge.integration-test`; Makefile target `plugin-test` running `node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs`; docs (Task 4) reference `make plugin-test`, `.env.example`, and the integration-test image.

- [x] **Step 1: Rename identifiers in `scripts/docker-integration-test.sh`**

```sh
cd /tmp/opencode/orb-opencode-bridge
sed -i -e 's/orb-opencode-bridge/muse-opencode-bridge/g' \
  -e 's#/webhook/orb#/webhook/muse#g' \
  -e 's/to_orb/to_muse/g' \
  -e 's/MUSE_SECRET="claude-itest-secret-mindestens-32-zeichen!!"/MUSE_SECRET="muse-itest-secret-mindestens-32-zeichen!!"/' \
  scripts/docker-integration-test.sh
```

Expected: `IMAGE="muse-opencode-bridge:integration-test"`, `TEST_LABEL="muse-opencode-bridge.integration-test"`, `MUSE_SECRET="muse-itest-secret-mindestens-32-zeichen!!"` (keep `OPENCODE_SECRET` unchanged), all label probes read `muse-opencode-bridge.integration-test`, all paths `/webhook/muse`, all directions `to_muse`.

- [x] **Step 2: Translate comments and messages in the script to English**

Translate every German comment (header block, isolation/test notes, `choose free port`, `wait_health`, `sign_request`, `bearer_post`, `claim_id`, restart/ack/nonce notes, fail-closed notes) and every `echo`/`echo "FEHLER: ..."` message by meaning. Rules:
- `FEHLER:` → `ERROR:`; `== ... ==` headings English (e.g. `== Build image ==`, `== Start 1 (fresh volume, UID 65534 must create the queue) ==`, `== Muse bearer: task to /webhook/muse ==`, `== Muse bearer: claim/ack for to_muse ==`, `== Restart (same container, same volume) ==`, `== Nonce file persistent in the volume (no plaintext) ==`, `== Nonce store failure: no request accepted (fail-closed, isolated) ==`, `== Check UID/permissions (compact as container user on the volume) ==`, `== Docker integration test PASSED ==`).
- Keep every shell construct, variable, env name, port range `20000-29999`, `8787`, label, healthcheck command, `set -eu`, trap and cleanup logic unchanged. Do not add wait loops, retries or sleeps; existing readiness checks (`wait_health` on label, running state, `BRIDGE_PORT` env and in-container healthcheck) stay exactly as they are.
- Keep the two inert test secret values (`MUSE_SECRET`, `OPENCODE_SECRET`) exactly as in Step 1.

- [x] **Step 3: Translate `Dockerfile`, `docker-compose.yml`, `.env.example`**

- `Dockerfile`: translate the header comment, the `/data` ownership comment (contains `vorbereiten`), the CA comment, and the loopback/Host-network comment. Keep all instructions, `65534:65534`, `0700`, `BRIDGE_HOST=127.0.0.1 BRIDGE_PORT=8787 BRIDGE_DB=/data/bridge-queue.jsonl`, `EXPOSE 8787`, `HEALTHCHECK`, `ENTRYPOINT` unchanged.
- `docker-compose.yml`: translate the host-network comment; keep `network_mode: host`, volumes, `restart`, `read_only`, `cap_drop`, `security_opt`, `tmpfs` unchanged.
- `.env.example`: translate every comment line; remove the `Orb` wording:
  - line 1: `# Copy to .env, real values only locally on the Debian host, never commit.`
  - line 2-3: `# Generate two separate secrets (run once each, the values must differ):  openssl rand -hex 32`
  - line 4: `# BRIDGE_MUSE_HMAC_SECRET is known only to the Muse side (+ bridge server).`
  - line 5: `# BRIDGE_OPENCODE_HMAC_SECRET is known only to the OpenCode side (+ bridge server) and is also the plugin secret environment variable (BRIDGE_OPENCODE_HMAC_SECRET).`
  - line 6: `# Never share a secret with the other role.`
  - lines 9-11: bear token comment (keep `>=32 Byte`→`>=32 bytes of randomness`, `openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'`, `openssl rand -hex 32`, `Base64url/Hex without padding`).
  - lines 13-16: loopback/Tailscale Serve/port comment (keep `HTTPS 443`, `127.0.0.1:8787`, `BRIDGE_PORT`, `8787`, `20000-29999`).
  - lines 20-23: OpenCode local comment (`opencode serve --hostname 127.0.0.1 --port 4096`, `OPENCODE_URL`, `OPENCODE_SERVER_PASSWORD`).
  - lines 27-29: prompt metadata comment (keep `build`, `opencode`, `muse-ember-1.1-free`).
  - line 33: `# Optional: 1 = the Muse webhook waits synchronously for the OpenCode answer`.
  - lines 35-42: queue limits, nonce file comments (keep every key name and default value).
  Keep every key line (`BRIDGE_MUSE_HMAC_SECRET=`, `BRIDGE_OPENCODE_HMAC_SECRET=`, `BRIDGE_MUSE_BEARER_TOKEN=`, `BRIDGE_HOST=127.0.0.1`, `BRIDGE_PORT=8787`, `BRIDGE_DB=/data/bridge-queue.jsonl`, `OPENCODE_URL=http://127.0.0.1:4096`, `OPENCODE_SERVER_USERNAME=opencode`, `OPENCODE_SERVER_PASSWORD=`) and every commented-out `# KEY=value` line byte-for-byte.

- [x] **Step 4: Makefile `plugin-test` target**

Replace the `.PHONY` line and add the target:

```make
.PHONY: build test test-race vet fmt run docker-test plugin-test
```

```make
plugin-test:
	node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
```

Keep `GO ?= go` and all existing targets (`build`, `test`, `test-race`, `vet`, `fmt`, `run`, `docker-test`) unchanged.

- [x] **Step 5: `opencode/AGENTS.md.example` line 3**

Replace `The `orb-muse` plugin provides two explicit paths:` with `The `muse` plugin provides two explicit paths:`.

- [x] **Step 6: Delete the two orphaned root markdown files**

```sh
git rm meta_muse_spark_opencode_delegation_strategy.md opencode_codex_integration_guide.md
```

- [x] **Step 7: Verify**

```sh
export PATH=/tmp/opencode/toolchain/node/bin:$PATH
cd /tmp/opencode/orb-opencode-bridge
sh -n scripts/docker-integration-test.sh
grep -inE '/webhook/orb|to_orb|orb-opencode-bridge|claude' scripts/docker-integration-test.sh
cp .env.example .env && docker compose config >/dev/null && rm -f .env
make plugin-test
grep -rin 'orb' main.go internal opencode scripts Dockerfile docker-compose.yml .env.example Makefile | grep -vi forbidden
grep -rIn 'claude\|Claude\|ClaudeSecret' main.go internal opencode scripts Dockerfile docker-compose.yml .env.example Makefile | grep -v 'claude-sonnet-4-5'
```

Expected: `sh -n` exits 0; first grep prints nothing; `docker compose config` exits 0 (`rm -f .env` always runs; `.env` is gitignored and must not be committed); `make plugin-test` reports `# pass 20`; the two `grep` gates print nothing. `README.md` is not part of those two greps; it is rewritten in Task 4.

German-text gates for this task's files:

```sh
grep -rInE 'ungueltig|gueltig|Fehler|fehlt|Zeile|Antwort|Auftrag|Anfrage|Nachricht|Zustell|abgelehnt|Rueck|Schluessel|waehrend|pruef|loesch|Zeichen|beschaedigt|drueck|moeglich|noetig|laenger|ausserhalb|verschieden|Verzeichnis|Datei|geheim|falsch|kaputt|ueber|fuer|koennen|muessen|waehlen|naechste|Versuch|Richtung|Eigentum|dauerhaft|weitergegeben|unveraendert|verweigert|erwartet|bekam|Befehl|Verwendung|Kompaktierung|laeuft|Fahre|herunter|antwortete' scripts/docker-integration-test.sh Dockerfile docker-compose.yml .env.example Makefile opencode/AGENTS.md.example
grep -rInEw 'der|die|das|und|oder|nicht|nur|muss|darf|wird|werden|ist|sind|fuer|mit|von|auf|aus|bei|nach|vor|wenn|dann|noch|schon|auch|aber|jede|jeder|dieser|diese|dieses|kein|keine|soll|kann|haben|wurde|zwischen|immer|niemals|jetzt|hier|dabei|damit|deshalb|sonst|statt|bereits|unter|ohne|gegen|seit|trotz|wegen|vom|zum|zur' scripts/docker-integration-test.sh Dockerfile docker-compose.yml .env.example Makefile opencode/AGENTS.md.example
```

Expected: no output (`mindestens`/`zeich` inside the four test secret literals stay, by Global Constraints).

- [x] **Step 8: Commit (git-expert)**

```sh
git add scripts/docker-integration-test.sh Dockerfile docker-compose.yml .env.example Makefile opencode/AGENTS.md.example
git commit -m "chore(ops): rename deploy files to Muse, translate comments, add plugin-test"
```

Use `git status` to confirm `.env` is absent from the staged set.

---

### Task 4: Sync plugin GitHub mode and tests

**Files:**
- Modify: `opencode/plugins/muse/setup.ts`, `opencode/plugins/muse/index.test.mjs`
- No other files may change for the corrective step.

**Interfaces:**
- Consumes: current `muse_run` `task` string and transport flow; existing authentication and cleanup behavior.
- Produces: optional `mode` (`patch` by default, including when omitted; `github` selects GitHub mode); rejects other mode values. GitHub mode requires `task` to be a JSON string containing `repo`, `branch`, `base_commit`, and `instructions`. Pass GitHub mode to Muse without changing queue correlation, transport session, cleanup, bridge authentication, or the default patch task behavior.
- A valid successful structured response is a JSON object with string fields `commit_sha`, `branch`, and `message`. Return that structured result; on any other response, return Muse’s raw response. Do not treat an error response as a successful commit result.
- Preserve the explicit-only public-side-effect rule in the specialist instructions: GitHub mode may commit and push only when the user explicitly authorizes those actions. No public GitHub operation is implied by ordinary patch mode.

- [x] **Step 1: Add mode input and exact dispatch behavior**

Completed commit chain: `dc823cbe` (add mode), `13197c0` (temporary separate confirmation gate), `b722032` (remove gate per user decision; mode is the sole selector), and `c9c85c9` (whitespace cleanup). Final code and security reviews are clean. The direct Node plugin suite and `make plugin-test` each passed 24/24.

**Changed implementation files:** `opencode/plugins/muse/setup.ts`, `opencode/plugins/muse/index.test.mjs`.

Remove `confirm_github` from schema, runtime validation, tests, and descriptions. Keep `mode: "github"` as the sole mode selector; omitted and `"patch"` retain default patch mode. Keep instruction-level requirement to use GitHub mode only after the user explicitly authorizes work on the named repo/branch. Preserve required GitHub JSON fields (`repo`, `branch`, `base_commit`, `instructions`), response formatting/raw fallback, correlation, cleanup, and auth. No docs or public-reuse wording changes.

For GitHub mode, validate that the task string parses as JSON and contains `repo`, `branch`, `base_commit`, and `instructions`. Do not invent extra repository, branch, or commit-format restrictions. Preserve the existing transport ID, `replyResume: false`, `watcher.expect(result.queued)`, reply wait, and `finally` cleanup flow.

Update descriptions to describe the two modes and their explicit authorization boundary. Instructions must require explicit user authorization to work on the named repo/branch before GitHub mode; GitHub mode directs Muse to check the supplied base commit, run requested checks, and return the documented JSON response. Do not add a package manifest or npm publication instructions.

- [x] **Step 2: Parse the successful structured response with raw fallback** (implemented in the existing Task 4 commits; retain unchanged)

After the correlated reply arrives in GitHub mode, parse JSON and recognize success only when `commit_sha`, `branch`, and `message` are strings. Return the structured success result in the tool result. If parsing fails or the response does not satisfy that shape, return the original Muse response as raw text. Keep patch-mode result text unchanged.

- [x] **Step 3: Add focused tests** (existing tests cover mode dispatch, required fields, structured result/raw fallback, cleanup, and patch behavior; correction must remove confirmation-field assertions)

In `index.test.mjs`, add or adapt focused tests for:

1. Omitted `mode` and explicit `"patch"` both use patch mode and preserve current response behavior.
2. `"github"` accepts the required JSON task fields, passes through correlated Muse flow, and returns valid `{ "commit_sha": "...", "branch": "...", "message": "..." }`.
3. An unstructured or invalid JSON Muse reply in GitHub mode falls back to the exact raw reply.
4. An unsupported mode and a GitHub task missing any required field are rejected without queueing.

Retain assertions for session cleanup and result survival if cleanup fails. Do not add fixed waits, sleeps, retries, or polling loops.

- [x] **Step 4: Remove confirmation field, verify and review**

```sh
node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
make plugin-test
```

Completed: direct Node suite and `make plugin-test` pass 24/24; tests pin mode dispatch, required task fields, structured result/raw fallback, and no-queue rejection. Correlation, cleanup, patch-mode, and auth behavior remain passing. Final code and security reviews are clean.

- [x] **Step 5: Commit correction after review**

```sh
git add opencode/plugins/muse
git commit -m "fix(plugin): use mode as GitHub authorization selector"
```

---

### Task 5: Finalize README and docs drafts

**Files:**
- Modify: `README.md`, `docs/architecture.md`, `docs/configuration.md`, `docs/development.md`
- Do not modify the design spec or this plan in the implementation task.

**Interfaces:**
- Consumes: completed bridge and plugin behavior, `.env.example`, Makefile targets, and Task 4 GitHub-mode contract.
- Produces: reviewed, safe public-facing docs. Public-facing docs contain no absolute local paths and no concrete loopback IP literals. Use generic path placeholders and loopback descriptions; retain exact ports, routes, environment names, and behavior. Preserve the existing bridge server setup wording and user-approved public-reuse wording.

- [x] **Step 1: Correct and review the README**

Keep exactly four second-level sections, in this order: `What is it?`, `How does it work?`, `OpenCode install`, `Bridge server setup`. Keep the README short, link to `docs/architecture.md`, `docs/configuration.md`, and `docs/development.md`, and include the local plugin directory reuse from the GitHub repository as source of truth. Preserve the user's explicit decision not to revise public-reuse wording; they expect the repository to become public again. Do not add npm publication or package-manifest setup.

Document all three required bridge secrets exactly: `BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_MUSE_BEARER_TOKEN`, and `BRIDGE_OPENCODE_HMAC_SECRET`. State that the Muse connector may use Bearer authentication and the OpenCode plugin signs requests with the OpenCode HMAC secret. Keep `BRIDGE_URL` as the Muse connector URL setting. Do not imply auth behavior changed.

- [x] **Step 2: Align architecture and configuration docs**

In `docs/architecture.md`, accurately describe current routes and roles, authentication, queue persistence and delivery, session routing, security boundary/logging, and deployment/network behavior. Keep the 8787 production port and Tailscale Serve HTTPS 443 behavior accurate; say loopback without printing a loopback IP literal.

In `docs/configuration.md`, document current bridge, CLI, and plugin settings, defaults and validation rules; state `.env.example` is the canonical key list. Identify the three required bridge secrets above, distinguish Muse Bearer use from OpenCode HMAC signing, and retain exact 32-character, 43-character, and mutual-distinctness rules where applicable. Do not add legacy secret fallback or any `ORB_*` names.

- [x] **Step 3: Align development docs**

In `docs/development.md`, document the exact test commands:

```sh
go vet ./...
go test ./... -count=1
go test ./... -count=1 -race
node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
make plugin-test
make docker-test
```

Explain Node 22 `--experimental-strip-types`, Go 1.24 and Node 22 toolchains, available Make targets, and that race and Docker integration checks require suitable host capabilities. Document plugin GitHub mode and its structured success result/raw-response fallback accurately. Do not suggest artificial delays or retries.

- [x] **Step 4: Redact and review the public-facing drafts**

Search the four files for absolute local paths and concrete loopback IP literals; replace them with generic path placeholders and loopback descriptions without changing runtime contract details. Review every command and environment reference against the current files. Run the humanizer pass on `README.md` and the three docs. Review for accidental secrets, private URLs/hostnames, internal hosts, PII, or other private project data; resolve all findings before user approval and before committing.

- [x] **Step 5: Verify docs**

```sh
test "$(grep -c '^## ' README.md)" -eq 4
grep -i 'orb' README.md
grep -i 'canonical' docs/configuration.md
test -f docs/architecture.md && test -f docs/configuration.md && test -f docs/development.md
```

Acceptance: README has exactly the four required sections and all three links; it uses `Bridge server setup`; README has no `orb` match; configuration names `.env.example` as canonical; docs agree with handlers, configuration, plugin behavior, and Makefile. Run both German-text gates from “Canonical verification snippets” over the three docs and README; expected output is empty. Confirm links resolve. Reviewer must approve the public-data redaction before commit.

- [x] **Step 6: Commit after review and approval**

```sh
git add README.md docs/architecture.md docs/configuration.md docs/development.md
git commit -m "docs: finalize Muse bridge documentation"
```

Completed in `59e33fa` after clean code/security reviews and user approval of the exact four-file draft before local commit/push. Public-reuse wording is preserved per user decision.

---

### Task 6: Final verification gate

**Files:** none (verification only).

- [x] **Step 1: Run available tests and syntax/config checks**

```sh
go vet ./...
go test ./... -count=1
node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
make plugin-test
sh -n scripts/docker-integration-test.sh
```

Run with the Go and Node toolchains configured as in Global Constraints.
Acceptance: each command exits 0. `docker compose config` is checked with a temporary `.env` copied from `.env.example` and removed afterwards. The Docker integration test and Go race test remain manual host checks due to this environment’s host limitations.

Verification result: `go vet ./...`, `go test ./... -count=1`, the direct Node plugin suite, and `make plugin-test` passed; both plugin runs passed 24/24. `sh -n scripts/docker-integration-test.sh` and `docker compose config` (using a temporary `.env`, removed afterwards) passed. The race test was not run because no C compiler/CGO is available; Docker integration was not run because the Docker daemon is unavailable.

- [x] **Step 2: Run repository rename, docs, and history checks**

Canonical rename gate (run from the repository root): scan tracked repository content, excluding `docs/specs/` and only this exact historical plan path. The historical plan is preserved project history; all other tracked plan files, including future plans, remain in scope. `docs/specs/` remains excluded because it quotes pre-rename strings.

```sh
git grep -n -i -E '[o]rb' -- . ':(exclude)docs/specs/**' ':(exclude)docs/plans/2027-01-01-muse-rename-restructure.md' | grep -vi forbidden
```

Expected: no non-`forbidden` matches. The exact plan exception does not exclude the plans directory or the new implementation plan.

Also run the spec §8 checks: no `claude`/`Claude`/`ClaudeSecret` outside the allowed model ID; no German text in code, script, Docker/config, README, or docs; README has the required four sections and links; `.env.example` is canonical; orphan root markdown files are absent; module path and import are correct; renamed file history follows; dead symbols are absent and retained seams remain; legacy signature test still asserts 401; baseline test coverage remains.

For safe public documentation, repeat the absolute-local-path and concrete-loopback-IP scan against `README.md` and `docs/{architecture,configuration,development}.md`.

Completed checks: rename scan clean apart from words containing `forbidden`; Claude scan contains only the approved `claude-sonnet-4-5`; German gates clean; README structure/links and path/IP redaction checks passed; module/import/history checks passed; obsolete production symbols are absent and retained helper checks passed.

- [x] **Step 3: Map acceptance criteria and report manual checks**

| Spec criterion | Verification |
|---|---|
| 1–3 Go vet, unit tests, race tests | Go checks passed; race not run because no C compiler/CGO is available |
| 4 plugin tests and `make plugin-test` | Both passed 24/24, including mode-only tests |
| 5 compose config | Step 1 with temporary `.env` |
| 6 integration script and Docker integration | `sh -n` passed; Docker run not run because Docker daemon is unavailable |
| 7–9 rename and English gates | Step 2 |
| 10 README/docs contracts | Task 5 Step 5 and Step 2 |
| 11–16 deletions, module/history, dead code, legacy signature, test coverage | Step 2 |
| Approved addendum: mode-only GitHub selection, structured result/fallback, auth unchanged | Task 4 correction/tests and Task 5 doc review |

Available-environment final verification is complete. Code/security reviews are clean. Manual host checks remaining: `go test ./... -count=1 -race` (requires CGO and a C compiler) and Docker integration (requires an available Docker daemon). Do not commit this verification task.
