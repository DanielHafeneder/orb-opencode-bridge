# Muse OpenCode Bridge — Rename and Restructure Implementation Plan

> **For agentic workers:** execute this plan via the orchestrator loop: implement → verify → `code-reviewer` → `git-expert` commit. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Rename every `orb` identifier, route, queue direction, role, env var, install path and hash prefix to `muse`, translate all German prose and runtime strings to English, remove the four dead symbols, and restructure the docs, with no behavioural change.

**Architecture:** Five sequential parts, each a self-contained commit: (1) Go bridge + Go tests, (2) OpenCode plugin + plugin tests, (3) deploy/ops files, (4) docs, (5) verification gate. The wire format changes (`POST /webhook/muse`, `to_muse`, role `"muse"`, plugin hash prefixes); the maintainer upgrades bridge and plugin together. Specialists are Muse-backed and have no workspace access: each task text below is the complete instruction, including exact old→new strings and exact commands.

**Tech Stack:** Go 1.24 stdlib (no dependencies), TypeScript OpenCode 2.7.0 plugin, Node 22 test runner (`--experimental-strip-types`), Docker (Dockerfile, docker-compose.yml, integration shell script).

**Spec:** `docs/specs/2027-01-01-muse-rename-restructure-design.md`

## Global Constraints

- Repository: `/tmp/opencode/orb-opencode-bridge`, branch `feat/muse-rename-restructure`, baseline commit `68fc120`. GitHub repo name changes to `muse-opencode-bridge` manually by the maintainer (out of scope here).
- Wire break accepted: bridge image and installed plugin are upgraded together (spec §10 host steps).
- Unchanged invariants (must not change behaviour): signature v2 construction, bearer handling, 401/403 semantics, nonce persistence and fail-closed behaviour, replay window `5 * time.Minute`, role check order, queue JSONL/fsync/statuses (`pending`, `claimed`, `sending`, `done`, `delivered`, `dead`, `unknown`), claim lease, ack/nack, dead-letter after `BRIDGE_MAX_ATTEMPTS`, retention, compaction, resource limits, deterministic IDs, `reply_to`/`reply_resume`, synthetic delivery, `HasKnownSession`, `opencode_result` feedback, loopback only, production port `8787`, integration-test ports `20000–29999`, OpenCode `http://127.0.0.1:4096` only, Tailscale Serve external `443`, no Funnel.
- Already-Muse names stay: `BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_MUSE_BEARER_TOKEN`, all other `BRIDGE_*`/`OPENCODE_*`, `muse_delegate`, `muse_run`, `muse-developer`, `ses_muse_` transport prefix, `<background-result kind="muse" ...>` wrapper text, `idempotency_key` format `muse:<hex>`, Docker volume `bridge-data`.
- English everywhere in code, comments, logs, errors, tests, scripts, Docker files, `.env.example`, Makefile, README, `docs/*.md` (except `docs/specs/` and `docs/plans/`, which quote the pre-rename strings).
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

| Task | Scope | Commit |
|---|---|---|
| 1 | Go bridge rename, English translation, dead-code removal | `refactor(go): rename bridge to Muse, translate to English, drop dead code` |
| 2 | OpenCode plugin rename, English translation, shared fixture | `refactor(plugin): rename orb-muse plugin to muse, translate, share fixture` |
| 3 | Deploy and ops files | `chore(ops): rename deploy files to Muse, translate comments, add plugin-test` |
| 4 | Documentation | `docs: rewrite README, add architecture/configuration/development docs` |
| 5 | Final verification gate | (no commit; report) |

---

### Task 1: Go bridge rename, English translation, dead-code removal

**Files:**
- Modify: `go.mod`, `main.go`, `internal/bridge/auth.go`, `internal/bridge/config.go`, `internal/bridge/queue.go`, `internal/bridge/opencode.go`, `internal/bridge/server.go`, `internal/bridge/nonce_store.go`, `internal/bridge/client.go`
- Modify (tests): `internal/bridge/auth_test.go`, `internal/bridge/bearer_test.go`, `internal/bridge/config_test.go`, `internal/bridge/fault_injection_test.go`, `internal/bridge/nonce_store_test.go`, `internal/bridge/opencode_test.go`, `internal/bridge/queue_test.go`, `internal/bridge/routing_test.go`, `internal/bridge/security_test.go`, `internal/bridge/server_test.go`

**Interfaces:**
- Consumes: baseline `68fc120`.
- Produces (later tasks and docs rely on these exact names): module `github.com/DanielHafeneder/muse-opencode-bridge`; route `POST /webhook/muse`; handler `handleMuseWebhook`; `DirToMuse = "to_muse"`; `DirToOpenCode = "to_opencode"` (unchanged); `RoleMuse Role = "muse"`; `RoleOpenCode Role = "opencode"`; `Config.MuseSecret`; health JSON `{"ok":true,"service":"muse-opencode-bridge"}`; deterministic-ID domains `muse-bridge-session:`, `muse-bridge:`, `muse-bridge-synthetic:`; metadata `source: "muse"`; synthetic description `Muse reply (queue ID <replyTo>)`; CLI subcommand `send-muse`; test helper `testConfig()` (keeps returning `*Config` with `MuseSecret: testSecret`).

- [ ] **Step 1: Verify baseline is green**

```sh
export PATH=/tmp/opencode/toolchain/go/bin:/tmp/opencode/toolchain/node/bin:$PATH GOCACHE=/tmp/opencode/gocache GOPATH=/tmp/opencode/gopath
cd /tmp/opencode/orb-opencode-bridge
go vet ./... && go test ./... -count=1 && node --experimental-strip-types --test opencode/plugins/orb-muse/bridge.test.mjs opencode/plugins/orb-muse/index.test.mjs
```

Expected: `go vet` exits 0, `ok ... internal/bridge`, `# pass 20`, `# fail 0`. If red, stop and report.

- [ ] **Step 2: Rename the Go module path**

```sh
sed -i 's#github.com/DanielHafeneder/orb-opencode-bridge#github.com/DanielHafeneder/muse-opencode-bridge#' go.mod
```

Expected `go.mod` line 1: `module github.com/DanielHafeneder/muse-opencode-bridge`. (`main.go` import follows in Step 3.)

- [ ] **Step 3: Apply the mechanical Go renames**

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

- [ ] **Step 4: Targeted edits (exact old → new)**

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

- [ ] **Step 5: Delete the four dead symbols**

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

- [ ] **Step 6: Inline the legacy-signature fixture in `security_test.go`**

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

- [ ] **Step 7: Consolidate the four `&Config{}` literals onto `testConfig()`**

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

- [ ] **Step 8: Translate every remaining German comment, log, error and test message to English**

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

- [ ] **Step 9: Format and verify**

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

- [ ] **Step 10: Commit (git-expert)**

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

- [ ] **Step 1: Move the plugin directory**

```sh
cd /tmp/opencode/orb-opencode-bridge
git mv opencode/plugins/orb-muse opencode/plugins/muse
```

- [ ] **Step 2: Mechanical renames**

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

- [ ] **Step 3: `bridge.ts` secrets, candidate list, error strings and comments**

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

- [ ] **Step 4: Create the shared fixture module**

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

- [ ] **Step 5: Use the fixture in `bridge.test.mjs` and translate its German test text**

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

- [ ] **Step 6: Use the fixture in `index.test.mjs` and translate its German text**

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

- [ ] **Step 7: Verify**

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

- [ ] **Step 8: Commit (git-expert)**

```sh
git add opencode/plugins/muse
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

- [ ] **Step 1: Rename identifiers in `scripts/docker-integration-test.sh`**

```sh
cd /tmp/opencode/orb-opencode-bridge
sed -i -e 's/orb-opencode-bridge/muse-opencode-bridge/g' \
  -e 's#/webhook/orb#/webhook/muse#g' \
  -e 's/to_orb/to_muse/g' \
  -e 's/MUSE_SECRET="claude-itest-secret-mindestens-32-zeichen!!"/MUSE_SECRET="muse-itest-secret-mindestens-32-zeichen!!"/' \
  scripts/docker-integration-test.sh
```

Expected: `IMAGE="muse-opencode-bridge:integration-test"`, `TEST_LABEL="muse-opencode-bridge.integration-test"`, `MUSE_SECRET="muse-itest-secret-mindestens-32-zeichen!!"` (keep `OPENCODE_SECRET` unchanged), all label probes read `muse-opencode-bridge.integration-test`, all paths `/webhook/muse`, all directions `to_muse`.

- [ ] **Step 2: Translate comments and messages in the script to English**

Translate every German comment (header block, isolation/test notes, `choose free port`, `wait_health`, `sign_request`, `bearer_post`, `claim_id`, restart/ack/nonce notes, fail-closed notes) and every `echo`/`echo "FEHLER: ..."` message by meaning. Rules:
- `FEHLER:` → `ERROR:`; `== ... ==` headings English (e.g. `== Build image ==`, `== Start 1 (fresh volume, UID 65534 must create the queue) ==`, `== Muse bearer: task to /webhook/muse ==`, `== Muse bearer: claim/ack for to_muse ==`, `== Restart (same container, same volume) ==`, `== Nonce file persistent in the volume (no plaintext) ==`, `== Nonce store failure: no request accepted (fail-closed, isolated) ==`, `== Check UID/permissions (compact as container user on the volume) ==`, `== Docker integration test PASSED ==`).
- Keep every shell construct, variable, env name, port range `20000-29999`, `8787`, label, healthcheck command, `set -eu`, trap and cleanup logic unchanged. Do not add wait loops, retries or sleeps; existing readiness checks (`wait_health` on label, running state, `BRIDGE_PORT` env and in-container healthcheck) stay exactly as they are.
- Keep the two inert test secret values (`MUSE_SECRET`, `OPENCODE_SECRET`) exactly as in Step 1.

- [ ] **Step 3: Translate `Dockerfile`, `docker-compose.yml`, `.env.example`**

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

- [ ] **Step 4: Makefile `plugin-test` target**

Replace the `.PHONY` line and add the target:

```make
.PHONY: build test test-race vet fmt run docker-test plugin-test
```

```make
plugin-test:
	node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
```

Keep `GO ?= go` and all existing targets (`build`, `test`, `test-race`, `vet`, `fmt`, `run`, `docker-test`) unchanged.

- [ ] **Step 5: `opencode/AGENTS.md.example` line 3**

Replace `The `orb-muse` plugin provides two explicit paths:` with `The `muse` plugin provides two explicit paths:`.

- [ ] **Step 6: Delete the two orphaned root markdown files**

```sh
git rm meta_muse_spark_opencode_delegation_strategy.md opencode_codex_integration_guide.md
```

- [ ] **Step 7: Verify**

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

- [ ] **Step 8: Commit (git-expert)**

```sh
git add scripts/docker-integration-test.sh Dockerfile docker-compose.yml .env.example Makefile opencode/AGENTS.md.example
git commit -m "chore(ops): rename deploy files to Muse, translate comments, add plugin-test"
```

Use `git status` to confirm `.env` is absent from the staged set.

---

### Task 4: Documentation

**Files:**
- Rewrite: `README.md`
- Create: `docs/architecture.md`, `docs/configuration.md`, `docs/development.md`
- Add (already on disk, untracked): `docs/specs/2027-01-01-muse-rename-restructure-design.md`, `docs/plans/2027-01-01-muse-rename-restructure.md`

**Interfaces:**
- Consumes: all previous tasks' output (wire names, env names, plugin path, test commands).
- Produces: human-readable README + three docs files. README links to docs; `docs/configuration.md` names `.env.example` as canonical key list.

- [ ] **Step 1: Rewrite `README.md` with the humanizer skill**

Load `humanizer` skill (`/var/lib/opencode/.config/opencode/skills/humanizer/SKILL.md`). Write a short, human README with exactly four sections:

1. **What is it?** — One paragraph: direct webhook bridge between Muse (your personal AI on WhatsApp/muse.ai) and OpenCode on your server. Loopback/Tailscale only, HMAC-signed. No Telegram, no shell access for Muse.
2. **How does it work?** — Two directions: Muse → OpenCode (Muse sends a task, bridge delivers to `opencode serve`, result comes back as `opencode_result` in the `to_muse` queue); OpenCode → Muse (OpenCode posts result/event, Muse claims and acks). Role-based auth (Muse HMAC/bearer, OpenCode HMAC), persistent queue, synthetic replies for round-trips.
3. **OpenCode install** — Copy `opencode/plugins/muse` to `/srv/opencode/workspace/.opencode/plugins/`, set `MUSE_BRIDGE_URL`/`MUSE_OPENCODE_SECRET_FILE`/`BRIDGE_OPENCODE_HMAC_SECRET`, add plugin entry to `opencode.json`, allow `muse-developer` subagent if you have a blanket deny, reload. Test with `muse_delegate` and `muse_run`.
4. **Muse-side setup** — Bridge runs on your server (Docker compose, loopback 8787, Tailscale Serve `--https=443 8787`, never Funnel). Muse needs `BRIDGE_MUSE_HMAC_SECRET` (or bearer `BRIDGE_MUSE_BEARER_TOKEN`) in its Secure Vault. `BRIDGE_URL` is your Tailscale HTTPS URL. That's it.

English, human tone (humanizer). No ORB wording. No duplicate security essay. Links to `docs/architecture.md`, `docs/configuration.md`, `docs/development.md`.

- [ ] **Step 2: Create `docs/architecture.md`**

Move the internals from the old README here: route/role auth table; signature v2 + Muse bearer; queue, persistence, resource limits, delivery and reply semantics; session routing and synthetic replies; security boundary ("prompt ≠ sandbox") and logging rules; network, Docker and Tailscale Serve (including `tailscale serve --bg --https=443 8787` and "never funnel").

- [ ] **Step 3: Create `docs/configuration.md`**

Env var reference for bridge, CLI and plugin (`BRIDGE_*`, `OPENCODE_*`, `MUSE_BRIDGE_URL`, `MUSE_OPENCODE_SECRET_FILE`), defaults and validation rules; states that `.env.example` is the canonical key list. Required-vs-optional and the 32-char / 43-char / mutual-distinctness rules.

- [ ] **Step 4: Create `docs/development.md`**

Test commands (`go vet ./...`, `go test ./... -count=1`, `go test ./... -count=1 -race`, `node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs`), why `--experimental-strip-types` (Node 22 runs `.ts` plugin sources directly), toolchain versions (Go 1.24, Node 22), `make` targets, Docker integration test note (must run on a Docker host).

- [ ] **Step 5: Verify**

```sh
cd /tmp/opencode/orb-opencode-bridge
# README has exactly 4 sections, no ORB wording, links to docs/*
grep -c '^## ' README.md   # should be 4 (or 5 counting "## What is it?")
grep -i 'orb' README.md     # nothing
grep -i 'muse' README.md    # present
# docs files exist
test -f docs/architecture.md && test -f docs/configuration.md && test -f docs/development.md && echo "docs present"
# .env.example named as canonical
grep -i 'canonical' docs/configuration.md && echo "canonical reference present"
# German gates on docs
grep -rInE 'ungueltig|gueltig|Fehler|fehlt|Zeile|Antwort|Auftrag|Anfrage|Nachricht|Zustell|abgelehnt|Rueck|Schluessel|waehrend|pruef|loesch|Zeichen|beschaedigt|drueck|moeglich|noetig|laenger|ausserhalb|verschieden|Verzeichnis|Datei|geheim|falsch|kaputt|ueber|fuer|koennen|muessen|waehlen|naechste|Versuch|Richtung|Eigentum|dauerhaft|weitergegeben|unveraendert|verweigert|erwartet|bekam|Befehl|Verwendung|Kompaktierung|laeuft|Fahre|herunter|antwortete' docs/
grep -rInEw 'der|die|das|und|oder|nicht|nur|muss|darf|wird|werden|ist|sind|fuer|mit|von|auf|aus|bei|nach|vor|wenn|dann|noch|schon|auch|aber|jede|jeder|dieser|diese|dieses|kein|keine|soll|kann|haben|wurde|zwischen|immer|niemals|jetzt|hier|dabei|damit|deshalb|sonst|statt|bereits|unter|ohne|gegen|seit|trotz|wegen|vom|zum|zur' docs/
```

Expected: German gates on `docs/` print nothing; links resolve.

- [ ] **Step 6: Commit (git-expert)**

```sh
git add README.md docs/architecture.md docs/configuration.md docs/development.md docs/specs/2027-01-01-muse-rename-restructure-design.md docs/plans/2027-01-01-muse-rename-restructure.md
git commit -m "docs: rewrite README, add architecture/configuration/development docs"
```

---

### Task 5: Final verification gate

**Files:** none (verification only).

- [ ] **Step 1: Full test suite**

```sh
export PATH=/tmp/opencode/toolchain/go/bin:/tmp/opencode/toolchain/node/bin:$PATH GOCACHE=/tmp/opencode/gocache GOPATH=/tmp/opencode/gopath
cd /tmp/opencode/orb-opencode-bridge
go vet ./...
go test ./... -count=1
node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
make plugin-test
```

Expected: `go vet` exits 0; `go test` passes; node tests print `# tests 20`, `# pass 20`, `# fail 0`; `make plugin-test` runs the same and passes.

- [ ] **Step 2: German-text gate across the repository (excluding `docs/specs`, `docs/plans`)**

```sh
grep -rInE 'ungueltig|gueltig|Fehler|fehlt|Zeile|Antwort|Auftrag|Anfrage|Nachricht|Zustell|abgelehnt|Rueck|Schluessel|waehrend|pruef|loesch|Zeichen|beschaedigt|drueck|moeglich|noetig|laenger|ausserhalb|verschieden|Verzeichnis|Datei|geheim|falsch|kaputt|ueber|fuer|koennen|muessen|waehlen|naechste|Versuch|Richtung|Eigentum|dauerhaft|weitergegeben|unveraendert|verweigert|erwartet|bekam|Befehl|Verwendung|Kompaktierung|laeuft|Fahre|herunter|antwortete' --exclude-dir=.git --exclude-dir=specs --exclude-dir=plans .
grep -rInEw 'der|die|das|und|oder|nicht|nur|muss|darf|wird|werden|ist|sind|fuer|mit|von|auf|aus|bei|nach|vor|wenn|dann|noch|schon|auch|aber|jede|jeder|dieser|diese|dieses|kein|keine|soll|kann|haben|wurde|zwischen|immer|niemals|jetzt|hier|dabei|damit|deshalb|sonst|statt|bereits|unter|ohne|gegen|seit|trotz|wegen|vom|zum|zur' --exclude-dir=.git --exclude-dir=specs --exclude-dir=plans .
```

Expected: no output.

- [ ] **Step 3: Spec §8 acceptance-criteria map**

| Criterion | Check |
|---|---|
| 1 `go vet ./...` | Step 1 |
| 2 `go test ./... -count=1` | Step 1 |
| 3 `go test ./... -count=1 -race` | manual host check (needs `CGO_ENABLED=1` + C compiler) |
| 4 node plugin tests + `make plugin-test` | Step 1 |
| 5 `docker compose config` | Step 1 (with temporary `.env`) |
| 6 script has no `/webhook/orb`, `to_orb`, `orb-opencode-bridge`, `claude`, German; `sh -n` | Task 3 Step 7; the Docker run itself is a manual host check |
| 7 no `orb` outside `forbidden` and the historical docs | Step 2 (`--exclude-dir=specs --exclude-dir=plans` refinement) |
| 8 no `claude`/`Claude`/`ClaudeSecret` except `claude-sonnet-4-5` | `grep -rIn 'claude\|Claude\|ClaudeSecret' main.go internal opencode scripts Dockerfile docker-compose.yml .env.example Makefile | grep -v 'claude-sonnet-4-5'` (nothing) |
| 9 no German text | Step 2 |
| 10 README four sections + links + no ORB wording; `docs/configuration.md` names `.env.example` | Task 4 Step 5 |
| 11 two orphan markdown files deleted | `test ! -e meta_muse_spark_opencode_delegation_strategy.md && test ! -e opencode_codex_integration_guide.md` |
| 12 module path and import | `grep -n muse-opencode-bridge go.mod main.go` |
| 13 `git log --follow` shows pre-rename commits | `git log --follow --oneline opencode/plugins/muse/bridge.ts | tail -3` etc. |
| 14 dead symbols gone, keep-list present | `grep -rn 'func (q \*Queue) Counts\|func (q \*Queue) HasDeliveredSession\|func (v \*Verifier) NonceCount\|^func Sign(' internal` (no output) and the six keep-list functions (6 matches) |
| 15 legacy signature still expects 401, computed inline | `grep -n 'sigLegacy' internal/bridge/security_test.go` shows the inline `hmac.New` fixture and `http.StatusUnauthorized` |
| 16 every baseline test still exists | `git diff 68fc120 --stat` and `grep -c '^func Test' internal/bridge/*_test.go` per file compared with `git show 68fc120:internal/bridge/<file> | grep -c '^func Test'` |

- [ ] **Step 4: Report diff summary and manual host checks**

```sh
git diff 68fc120 --stat
git status --short
```

Record as manual host checks (not runnable here):
1. `go test ./... -count=1 -race` on a host with `CGO_ENABLED=1` and a C compiler.
2. `make docker-test` (`scripts/docker-integration-test.sh`) on a host with a working Docker daemon; it must exercise `/webhook/muse`, `to_muse`, `muse-opencode-bridge:integration-test` and label `muse-opencode-bridge.integration-test`.
3. OpenCode 2.7.0 plugin load: install `opencode/plugins/muse` at `/srv/opencode/workspace/.opencode/plugins/muse`, reload OpenCode, verify `muse_delegate` queues a task and `muse_run` returns a reply.
4. Operator upgrade steps from spec §10: stop old bridge and drain messages with the old CLI (`./bridge poll`, `./bridge ack <id>`, `./bridge send-opencode`, `./bridge send-orb`); remove `/data/bridge-queue.jsonl` and `/data/bridge-queue.jsonl.nonces.jsonl` from the `bridge-data` volume; `docker compose up -d --build`; replace the plugin directory with `opencode/plugins/muse` and switch env/options to `MUSE_BRIDGE_URL`, `MUSE_OPENCODE_SECRET_FILE`, `BRIDGE_OPENCODE_HMAC_SECRET` and the `opencode.json` package path to `/srv/opencode/workspace/.opencode/plugins/muse`; move `/etc/orb/opencode-hmac-secret` to `/etc/muse/opencode-hmac-secret` and update the OpenCode service environment; update external callers to `send-muse`, `to_muse`, `POST /webhook/muse`.

No commit: this task makes no file changes.