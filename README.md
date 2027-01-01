# Muse OpenCode Bridge

## What is it?

A small authenticated bridge between Muse and OpenCode. It queues Muse tasks for OpenCode and returns OpenCode results to Muse. The bridge exposes no shell or arbitrary file access.

## How does it work?

Muse can submit tasks for OpenCode, and OpenCode can ask Muse to implement feature work. In GitHub mode, Muse works on the authorized branch and returns commit details; its reply can be delivered to the originating OpenCode session. OpenCode also posts results and events to a persistent queue for Muse to claim and acknowledge. See the [architecture](docs/architecture.md), [configuration](docs/configuration.md), and [development](docs/development.md) guides.

## OpenCode install

Reuse the repository-relative plugin directory `opencode/plugins/muse`; the repository is the source of truth. Run these commands from the repository root, with `OPENCODE_WORKSPACE` set to your OpenCode workspace path. The workspace root is where `opencode.json` is located:

```sh
set -eu
: "${OPENCODE_WORKSPACE:?Set OPENCODE_WORKSPACE to the directory containing opencode.json}"
mkdir -p "$OPENCODE_WORKSPACE/.opencode/plugins/muse"
cp -R opencode/plugins/muse/. "$OPENCODE_WORKSPACE/.opencode/plugins/muse/"
```

Add the plugin entry to `opencode.json` at the OpenCode workspace root so the relative `./.opencode/plugins/muse` entry resolves from that workspace:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "plugins": ["./.opencode/plugins/muse"]
}
```

Set `MUSE_BRIDGE_URL`. The bridge requires `BRIDGE_OPENCODE_HMAC_SECRET` at startup; give the plugin that same OpenCode-role secret through its default environment setting, or set `MUSE_OPENCODE_SECRET_FILE` to a file containing it. These are plugin-side ways to supply the secret, not substitutes for the bridge's required setting. See [configuration](docs/configuration.md) for lookup precedence and plugin options, and [`opencode/AGENTS.md.example`](opencode/AGENTS.md.example) for tool usage.

## Bridge server setup

Run the bridge on an intermediary or home-lab server. Startup requires `BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_MUSE_BEARER_TOKEN`, and `BRIDGE_OPENCODE_HMAC_SECRET`. The two HMAC secrets must differ, and the bearer token must differ from both HMAC secrets and `OPENCODE_SERVER_PASSWORD`. The Muse connector may authenticate with its Bearer token; the OpenCode plugin signs requests with the OpenCode HMAC secret. Set `BRIDGE_URL` in the Muse connector to the bridge base URL. Production listens on loopback port `8787`; use Tailscale Serve for tailnet access (HTTPS port `443` to local port `8787`), never Funnel. `.env.example` lists the bridge settings.
