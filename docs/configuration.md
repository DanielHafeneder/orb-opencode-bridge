# Configuration

`.env.example` is the canonical key list for bridge deployment. Copy it to `.env` locally, set restrictive file permissions, and do not commit real values.

## Bridge

| Variable | Required | Default | Rules |
|---|---:|---|---|
| `BRIDGE_MUSE_HMAC_SECRET` | Yes | — | At least 32 characters. Must differ from `BRIDGE_OPENCODE_HMAC_SECRET` and `BRIDGE_MUSE_BEARER_TOKEN`. |
| `BRIDGE_OPENCODE_HMAC_SECRET` | Yes | — | At least 32 characters. Must differ from `BRIDGE_MUSE_HMAC_SECRET` and `BRIDGE_MUSE_BEARER_TOKEN`. Also the plugin's default secret environment variable. |
| `BRIDGE_MUSE_BEARER_TOKEN` | Yes | — | 43–512 characters from `A-Za-z0-9_-`; at least 32 bytes of randomness. Must differ from both HMAC secrets and `OPENCODE_SERVER_PASSWORD`. |
| `BRIDGE_HOST` | No | IPv4 loopback | Loopback only: IPv4 loopback, IPv6 loopback, or `localhost`. |
| `BRIDGE_PORT` | No | `8787` | Production must use `8787`. `20000–29999` is allowed only for the isolated integration test. |
| `BRIDGE_DB` | No | Queue file in the mounted data directory | Queue JSONL path. |
| `BRIDGE_NONCE_DB` | No | `BRIDGE_DB` + `.nonces.jsonl` | Persistent nonce JSONL path. |
| `BRIDGE_MAX_BODY_BYTES` | No | `262144` | `1024`–`262144` bytes. |
| `BRIDGE_MAX_QUEUE_ITEMS` | No | `10000` | Active items, `1`–`100000`. |
| `BRIDGE_MAX_STORED_QUEUE_ITEMS` | No | `20000` | Stored items, `0`–`1000000`; if nonzero, at least `BRIDGE_MAX_QUEUE_ITEMS`. Zero selects the default. |
| `BRIDGE_MAX_QUEUE_LOG_BYTES` | No | `67108864` | `0`–`4GiB`; if nonzero, at least `16384`. Zero selects the default. |
| `BRIDGE_DONE_RETENTION_DAYS` | No | `7` | `0`–`3650`. |
| `BRIDGE_DEAD_LETTER_RETENTION_DAYS` | No | `30` | `0`–`3650`. |
| `BRIDGE_MAX_ATTEMPTS` | No | `5` | `1`–`20` definite delivery failures before dead-lettering. |
| `BRIDGE_RATE_PER_MINUTE` | No | `120` | `1`–`10000` requests per client IP per minute. |
| `BRIDGE_OPENCODE_WAIT` | No | Disabled | Set to `1` to synchronously wait for a newly queued Muse prompt's OpenCode operation to finish (including its answer) when the OpenCode client is configured. The caller still receives `202 Accepted` with `queued`, `direction`, and `duplicate`, plus `delivered` and `session_id` on success or `opencode_error` and `note` on delivery failure; the response does not contain the OpenCode answer. |

All three credentials are required at startup. The two HMAC secrets must differ from each other and from the bearer token; the bearer token must also differ from `OPENCODE_SERVER_PASSWORD`. The bearer token uses the base64url/hex alphabet without padding. Generate the HMAC secrets separately with `openssl rand -hex 32`; the example file gives bearer-token generation commands. The bridge checks minimum lengths and distinctness, but cannot measure entropy.

## OpenCode connection and CLI

| Variable | Required | Default | Rules |
|---|---:|---|---|
| `OPENCODE_URL` | No | `http://<loopback>:4096` in `.env.example`; empty in code means queue-only | If set, only IPv4 loopback, IPv6 loopback, or `localhost` on port `4096` is accepted. No credentials, path, query, or fragment. |
| `OPENCODE_SERVER_USERNAME` | No | `opencode` | Basic Auth username. |
| `OPENCODE_SERVER_PASSWORD` | Required when `OPENCODE_URL` is set | Empty | Non-empty; never placed in the URL. |
| `OPENCODE_DEFAULT_AGENT` | No | `build` | Simple identifier, max 128 characters; allowed characters `A-Za-z0-9._:/-`. |
| `OPENCODE_DEFAULT_PROVIDER_ID` | No | `opencode` | Same identifier validation. |
| `OPENCODE_DEFAULT_MODEL_ID` | No | `muse-ember-1.1-free` | Same identifier validation. |
| `BRIDGE_URL` | No | `http://<loopback>:8787` | Base URL used by the `send-muse`, `send-opencode`, `poll`, and `ack` CLI commands. It is not a bridge daemon setting. |

CLI commands use the role's HMAC secret: Muse-side commands (`send-opencode`, `poll`, `ack`) use `BRIDGE_MUSE_HMAC_SECRET`; OpenCode-side `send-muse` uses `BRIDGE_OPENCODE_HMAC_SECRET`.

## OpenCode plugin

| Variable or option | Required | Default | Rules |
|---|---:|---|---|
| `MUSE_BRIDGE_URL` | No | `http://<loopback>:8787` | Plugin bridge URL; `bridgeURL` option takes precedence. |
| `MUSE_OPENCODE_SECRET_FILE` | No | — | Path to a file containing the OpenCode-role secret; `secretFile` option takes precedence. This supplies the plugin only; the bridge still requires `BRIDGE_OPENCODE_HMAC_SECRET` at startup. |
| `BRIDGE_OPENCODE_HMAC_SECRET` | Yes for bridge; default plugin source | — | The bridge requires this at startup. The plugin can read the same value from this environment variable (or the variable named by `secretEnv`), or from a secret file; these plugin inputs are alternatives, not additional requirements. At least 32 characters. |
| `bridgeURL` | No | As above | Plugin option for the bridge URL. |
| `secretFile` | No | As above | Plugin option for the secret file. |
| `secretEnv` | No | `BRIDGE_OPENCODE_HMAC_SECRET` | Plugin option naming a secret environment variable. |
| `museRunTimeoutMs` | No | `1800000` (30 minutes) | Plugin option bounding how long `muse_run` waits for Muse's reply, in milliseconds. Must be an integer between 1 and 2147483647 inclusive (Node's setTimeout maximum); zero, negative, fractional, non-numeric, and above-maximum values are rejected during plugin setup. Separate from the bridge HTTP request timeout. |

Secret lookup is ordered. `secretFile` takes precedence over `MUSE_OPENCODE_SECRET_FILE`; if either sets a path, an unreadable or empty file is an error and there is no environment fallback. Without a file path, the plugin tries the environment variable named by `secretEnv`, then `BRIDGE_OPENCODE_HMAC_SECRET`. If `secretEnv` is unset, it tries only `BRIDGE_OPENCODE_HMAC_SECRET`. The plugin must receive the same OpenCode-role secret configured for the bridge. Keep it distinct from the Muse HMAC secret and bearer token.

`museRunTimeoutMs` starts only after the bridge has accepted/queued the `muse_run` task; it does not bound queueing or the HTTP request itself. On expiry the tool call fails locally with a timeout error: the queued task may continue, and its reply may no longer be delivered to the completed call. Caller abort likewise stops local waiting only. Neither timeout nor abort sends a bridge cancellation or changes queue state.
