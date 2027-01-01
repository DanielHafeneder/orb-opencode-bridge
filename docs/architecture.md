# Architecture

## Routes and roles

All protected routes require authentication. A valid credential for the wrong role gets `403`; invalid authentication gets `401`. Protected routes reject query parameters. `GET /health` is public and returns only the static health and service fields `{"ok":true,"service":"muse-opencode-bridge"}`. There is no HTTP queue-list or metrics route.

| Method and route | Role | Purpose |
|---|---|---|
| `GET /health` | Public | Health check |
| `POST /webhook/muse` | Muse | Queue a prompt for OpenCode; accept `reply_to` for a reply |
| `POST /webhook/opencode` | OpenCode | Queue an event or result for Muse |
| `POST /queue/claim` | Muse | Claim only `to_muse` items |
| `POST /queue/ack` | Muse | Acknowledge a `to_muse` item |
| `POST /queue/nack` | Muse | Return a `to_muse` item for retry or dead-letter handling |

OpenCode authenticates with `BRIDGE_OPENCODE_HMAC_SECRET`. Muse can authenticate with `BRIDGE_MUSE_HMAC_SECRET` or its dedicated `BRIDGE_MUSE_BEARER_TOKEN`. All three bridge credentials are required at startup.

## Authentication

HMAC v2 signs the method, request URI (including query), timestamp, nonce, and body:

```text
sha256=HMAC-SHA256(secret, "v2\n" + METHOD + "\n" + PATH+QUERY + "\n" + Timestamp + "\n" + Nonce + "\n" + Body)
```

The bridge compares MACs in constant time. Timestamps must be within `5 * time.Minute`; each nonce is one-use per role. The bridge persists only a role-and-nonce hash in the nonce JSONL file, fsyncs before continuing, and fails closed if persistence fails. A restart therefore does not reopen the replay window.

Muse bearer authentication is exclusive when `Authorization` is present: the bridge never falls back to HMAC or accepts mixed bearer/HMAC headers. Bearer requests also need `X-Timestamp` and `X-Nonce`, use the same persistent replay protection, and cannot use OpenCode routes. Token values are not logged.

## Queue and delivery

The queue is an append-only JSONL log. Each successful state change is fsynced before the bridge confirms it; startup replays the log to restore state. A truncated final line is tolerated, while corruption in an earlier line stops startup. Queue and nonce writes fail closed: after a persistence error, later writes do not proceed as though durable.

Queue directions are `to_opencode` (Muse tasks) and `to_muse` (OpenCode results/events). Statuses are `pending`, `claimed`, `sending`, `done`, `delivered`, `dead`, and `unknown`. Claim uses a lease; Muse acknowledges with `ack` or reports a failed delivery with `nack`. Repeated requests use direction-scoped idempotency keys.

Before posting a prompt to OpenCode, the worker persists `sending`. A successful delivery becomes `delivered`; a definite failure can be retried and becomes `dead` after `BRIDGE_MAX_ATTEMPTS`. A timeout, connection loss after sending, `408`, `5xx`, or unusable response has an unknown outcome. The bridge records `unknown` and does not retry the prompt automatically. Recovery converts an interrupted `sending` item to `unknown`, including after restart. Only idempotent GET requests are retried.

`BRIDGE_MAX_QUEUE_ITEMS` limits active items (`pending` + `claimed` + `sending`). `BRIDGE_MAX_STORED_QUEUE_ITEMS` limits all stored items; `BRIDGE_MAX_QUEUE_LOG_BYTES` limits the log. At a limit, the bridge compacts first, removing only expired completed or dead items. Pending and claimed items are retained. If the limit still cannot be met, a new message is rejected with `503`, not silently discarded. Defaults and bounds are in [configuration](configuration.md).

## Sessions and synthetic replies

Without `session_id`, each Muse task gets a deterministic, independent OpenCode session derived from the queue item. With `session_id`, Muse can continue only a session already known to the bridge. OpenCode `kind=result` requests require a session ID; events may omit one, but then cannot be answered.

For a round-trip, Muse replies through `POST /webhook/muse` with `reply_to` and the matching session ID. The referenced task must already be claimed, and the bridge derives the idempotency key from `reply_to`. It sends the response to that session as a synthetic inbox message, not as a user prompt. The text uses the `<background-result kind="muse" queue="..." state="completed">` wrapper; synthetic event metadata includes `source: "muse"` and `queueID`. By default, delivery resumes the session and returns `opencode_result` feedback; `reply_resume=false` delivers to the inbox without starting a turn or returning feedback.

The plugin's `muse_run` accepts optional `mode`: omitted or `"patch"` preserves patch mode; `"github"` selects GitHub mode. GitHub tasks must be JSON objects with nonblank string fields `repo`, `branch`, `base_commit`, and `instructions`; the plugin serializes a copy with fixed `mode: "github"`, overriding any caller-supplied embedded mode, and Muse recognition requires that mode plus all four fields. Patch/default mode and `muse_delegate` reject a GitHub-shaped envelope (all four keys with string values, regardless of embedded `mode` or whitespace) before any bridge request. A successful structured response has string fields `commit_sha`, `branch`, and `message`; other responses are returned raw. Only the user's explicit authorization for the named repository and branch grants GitHub-mode permission; `mode` is a selector only and never authorization; `instructions` describe the requested work and never authorize it; the plugin cannot establish or validate authorization.

`muse_run` waiting is bounded by the `museRunTimeoutMs` plugin option (integer milliseconds between 1 and 2147483647 inclusive, Node's setTimeout maximum, default `1800000`, 30 minutes; invalid values are rejected during plugin setup). The deadline starts only after the bridge accepts/queues the task and is separate from the bridge HTTP request timeout. Reply, deadline, and caller abort race with exactly one settlement, and the timer, abort listener, reply watcher, and transport session are cleaned up on every outcome. Timeout and caller abort stop local waiting only: neither sends a bridge cancellation nor changes queued work, so an accepted task may continue and its reply may no longer be delivered to the completed call. The deterministic transport session and idempotency key are unchanged, so a retry of the same tool call deduplicates while a new tool call is distinct.

## Security boundary and logs

The bridge exposes no shell, arbitrary file, queue-list, or administration operation over HTTP. Its only filesystem state is the dedicated queue volume. It rejects unknown JSON fields, extra JSON values, unsupported content types, oversized bodies, and non-loopback bind addresses.

Prompt text is still an instruction to the OpenCode agent. **A prompt is not a sandbox.** OpenCode permissions and the host account must limit what an agent can do; the bridge's role checks do not constrain OpenCode's own tools.

Logs and client errors must not contain secrets, prompts, or OpenCode response bodies. Error responses are generic, and tests check these redaction properties.

## Network and deployment

Production binds to loopback port `8787`. OpenCode is addressed only at loopback port `4096`; if `OPENCODE_URL` is set, Basic Auth via `OPENCODE_SERVER_PASSWORD` is required. Port `20000–29999` is reserved for the isolated Docker integration test.

Docker uses host networking so loopback addresses refer to the host. The bridge image is `scratch`, runs as UID/GID `65534:65534`, has a read-only root filesystem, drops capabilities, and mounts only the `bridge-data` volume. The image prepares the mounted directory with owner `65534:65534` and mode `0700`; queue files use mode `0600`. Each bridge instance requires its own queue volume; replicas do not share queue state.

Expose the listener to the tailnet with Tailscale Serve:

```sh
tailscale serve --bg --https=443 8787
tailscale serve status
```

The external endpoint uses HTTPS port `443`; `8787` is the local target. Serve configuration persists across restarts. Never use Funnel.
