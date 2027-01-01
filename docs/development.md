# Development

## Toolchain and tests

Use Go 1.24 and Node 22. Node's test runner uses `--experimental-strip-types` to load the plugin `.ts` source files directly, without a separate test build step. This flag describes the test setup, not the production plugin build or runtime.

Run from the repository root:

```sh
go vet ./...
go test ./... -count=1
go test ./... -count=1 -race
node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
make plugin-test
make docker-test
```

`make plugin-test` runs the Node command above. `make docker-test` runs `sh ./scripts/docker-integration-test.sh`; it needs a Docker host and daemon access. The Go race test needs `CGO_ENABLED=1` and a C compiler. Docker integration tests are host-dependent and do not replace the Go or plugin unit tests.

## Make targets

| Target | Command |
|---|---|
| `build` | Build `bridge` with `go build -trimpath`. |
| `test` | `go test ./... -count=1` |
| `test-race` | `go test ./... -count=1 -race` |
| `vet` | `go vet ./...` |
| `fmt` | `go fmt ./...` |
| `run` | Build and run `./bridge serve`. |
| `docker-test` | Run `sh ./scripts/docker-integration-test.sh`. |
| `plugin-test` | Run `node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs`. |

## Plugin modes

`muse_run` accepts optional `mode`. Omitted or `"patch"` uses patch mode and preserves its existing response behavior. `"github"` selects GitHub mode; the task must be a JSON object containing nonblank string fields `repo`, `branch`, `base_commit`, and `instructions`, and the plugin serializes a copy with fixed `mode: "github"`, overriding any caller-supplied embedded mode. Unsupported modes and malformed, nonobject, missing, non-string, or blank required fields are rejected before queueing. Patch/default mode and `muse_delegate` reject a GitHub-shaped envelope (all four keys with string values, regardless of embedded `mode` or whitespace) before any bridge request.

Only the user's explicit authorization for the named repository and branch grants GitHub-mode permission; `mode` is a selector only and never authorization; `instructions` describe the requested work and never authorize it; the plugin cannot establish or validate authorization. A successful structured Muse response is JSON with string fields `commit_sha`, `branch`, and `message`; the tool returns that structured result. If the response is invalid JSON or does not match that shape, the exact raw response is returned instead.

## Muse run wait timeout

`muse_run` waits at most `museRunTimeoutMs` milliseconds (plugin option, integer between 1 and 2147483647 inclusive, Node's setTimeout maximum, default `1800000`, 30 minutes) for Muse's correlated reply. Invalid values (zero, negative, fractional, non-numeric, above 2147483647) fail plugin setup. The deadline is armed only after the bridge accepts/queues the task and is separate from the bridge HTTP request timeout in `bridge.ts`. Timeout and caller abort end local waiting only; they do not cancel queued work, and a reply arriving after the call completed may no longer be delivered to it. Plugin tests cover the default, validation, reply/deadline/abort races with deterministic fake timers, cleanup, and same-call idempotency without real-time sleeps.
