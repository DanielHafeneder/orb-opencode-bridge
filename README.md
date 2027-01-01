# Muse OpenCode Bridge

## What is it?

A small authenticated bridge between Muse and OpenCode. It queues Muse tasks for OpenCode and returns OpenCode results to Muse. The bridge exposes no shell or arbitrary file access.

## How does it work?

Muse can submit tasks for OpenCode, and OpenCode can ask Muse to implement feature work. In GitHub mode, Muse works on the authorized branch and returns commit details; its reply can be delivered to the originating OpenCode session. OpenCode also posts results and events to a persistent queue for Muse to claim and acknowledge. See the [architecture](docs/architecture.md), [configuration](docs/configuration.md), and [development](docs/development.md) guides.

## OpenCode install

The procedures below are for the **OpenCode plugin only**. They update the target `$OPENCODE_WORKSPACE/.opencode/plugins/muse` from the repository-relative source of truth `opencode/plugins/muse` at the version currently checked out. They do not update the bridge or Compose configuration. Bridge/container upgrades are separate; check release compatibility to determine whether bridge and plugin versions need to move together.

<details>
<summary>OpenCode plugin install and update procedures</summary>

Run these procedures from the repository root. `OPENCODE_WORKSPACE` must be set to your OpenCode workspace path; the workspace root is where `opencode.json` is located.

### First-time install

This refuses an existing destination (including a symlink), creates the `.opencode/plugins` parent if needed, and copies the repository directory to the exact target. It does not overlay or create a nested `muse/muse` directory.
The workspace root, `.opencode`, and `.opencode/plugins` must not be symlinks. The procedure checks these components before creating the parent and checks them again afterward.

```sh
set -eu
: "${OPENCODE_WORKSPACE:?Set OPENCODE_WORKSPACE to the directory containing opencode.json}"
src='opencode/plugins/muse'
parent="$OPENCODE_WORKSPACE/.opencode/plugins"
dest="$parent/muse"
test -d "$src" && test ! -L "$src" || { echo "Invalid repository plugin source: $src" >&2; exit 1; }
test -d "$OPENCODE_WORKSPACE" && test ! -L "$OPENCODE_WORKSPACE" || { echo "Invalid workspace root: $OPENCODE_WORKSPACE" >&2; exit 1; }
opencode_dir="$OPENCODE_WORKSPACE/.opencode"
if test -L "$opencode_dir" || { test -e "$opencode_dir" && test ! -d "$opencode_dir"; }; then
  echo "Invalid OpenCode directory: $opencode_dir" >&2
  exit 1
fi
if test -L "$parent" || { test -e "$parent" && test ! -d "$parent"; }; then
  echo "Invalid plugin parent: $parent" >&2
  exit 1
fi
mkdir -p "$parent"
test -d "$OPENCODE_WORKSPACE" && test ! -L "$OPENCODE_WORKSPACE" || { echo "Invalid workspace root: $OPENCODE_WORKSPACE" >&2; exit 1; }
test -d "$opencode_dir" && test ! -L "$opencode_dir" || { echo "Invalid OpenCode directory: $opencode_dir" >&2; exit 1; }
test -d "$parent" && test ! -L "$parent" || { echo "Invalid plugin parent: $parent" >&2; exit 1; }
if test -e "$dest" || test -L "$dest"; then
  echo "Plugin destination already exists; use the update procedure: $dest" >&2
  exit 1
fi
cp -R "$src" "$dest"
test -d "$dest" && test ! -L "$dest" && test -f "$dest/index.ts" || {
  echo "Install verification failed; inspect destination before retrying: $dest" >&2
  exit 1
}
```

### Update

This stages a fresh copy as a unique sibling directory and validates it before touching the current install. It refuses unexpected symlinks and collisions. `mktemp -d` with a template is used for collision-resistant sibling names; `mktemp` is not specified by POSIX, so this procedure requires a common `mktemp` implementation. The backup is never automatically deleted.

```sh
set -eu
: "${OPENCODE_WORKSPACE:?Set OPENCODE_WORKSPACE to the directory containing opencode.json}"
src='opencode/plugins/muse'
parent="$OPENCODE_WORKSPACE/.opencode/plugins"
dest="$parent/muse"
test -d "$src" && test ! -L "$src" || { echo "Invalid repository plugin source: $src" >&2; exit 1; }
test -d "$OPENCODE_WORKSPACE" && test ! -L "$OPENCODE_WORKSPACE" || { echo "Invalid workspace root: $OPENCODE_WORKSPACE" >&2; exit 1; }
opencode_dir="$OPENCODE_WORKSPACE/.opencode"
test -d "$opencode_dir" && test ! -L "$opencode_dir" || { echo "Invalid OpenCode directory: $opencode_dir" >&2; exit 1; }
test -d "$parent" && test ! -L "$parent" || { echo "Invalid plugin parent: $parent" >&2; exit 1; }

stage=$(mktemp -d "$parent/.muse.stage.XXXXXX")
stage_owned=yes
cleanup_stage() {
  if test "${stage_owned:-no}" = yes && test -d "$stage" && test ! -L "$stage"; then
    rm -R "$stage"
  fi
}
trap cleanup_stage EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
if ! cp -R "$src/." "$stage/"; then
  echo "Staging copy failed; current install was not changed." >&2
  exit 1
fi
if test ! -f "$stage/index.ts" || test -L "$stage"; then
  echo "Staged plugin validation failed; current install was not changed." >&2
  exit 1
fi

backup=''
if test -e "$dest" || test -L "$dest"; then
  test -d "$dest" && test ! -L "$dest" || {
    echo "Refusing unexpected destination: $dest" >&2
    exit 1
  }
  backup=$(mktemp -d "$parent/.muse.backup.XXXXXX")
  test -d "$backup" && test ! -L "$backup" || {
    echo "Refusing unexpected backup target: $backup" >&2
    exit 1
  }
  rmdir "$backup"
  if test -e "$backup" || test -L "$backup"; then
    echo "Backup target appeared; refusing: $backup" >&2
    exit 1
  fi
  if ! mv "$dest" "$backup"; then
    echo "Could not move current install to backup; inspect $dest and $backup" >&2
    exit 1
  fi
fi

if test -e "$dest" || test -L "$dest"; then
  echo "Destination appeared during update; refusing to overwrite: $dest" >&2
  exit 1
fi
if mv "$stage" "$dest"; then
  stage_owned=no
else
  install_error=$?
  if test -n "$backup"; then
    if test ! -e "$dest" && test ! -L "$dest" && test -d "$backup" && test ! -L "$backup"; then
      if mv "$backup" "$dest"; then
        echo "Install rename failed; previous install restored at $dest (backup was $backup)." >&2
      else
        restore_error=$?
        stage_owned=no
        echo "Install rename failed (status $install_error); restore also failed (status $restore_error). Preserve and inspect stage $stage and backup $backup." >&2
      fi
    else
      stage_owned=no
      echo "Install rename failed (status $install_error); backup restore was not attempted because destination/backup paths changed. Preserve and inspect stage $stage, destination $dest, and backup $backup." >&2
    fi
  else
    echo "Install rename failed (status $install_error); inspect stage $stage and destination $dest." >&2
  fi
  exit 1
fi
test -f "$dest/index.ts" || { echo "Installed copy is missing index.ts: $dest" >&2; exit 1; }
echo "Updated plugin. Previous install, if any, remains at: ${backup:-"(no previous install)"}"
```

The update uses two renames, not an atomic swap; there is a brief gap when the destination does not exist. If interrupted, inspect the exact destination and `.muse.stage.*` and `.muse.backup.*` siblings. If the destination is absent and a verified non-symlink backup directory contains the previous plugin, restore it with `mv "$backup_path" "$OPENCODE_WORKSPACE/.opencode/plugins/muse"` after confirming the destination remains absent. Otherwise preserve all copies and resolve manually. Do not remove backups or use broad cleanup. Run one update at a time; these commands do not coordinate simultaneous updates.

</details>

Add the plugin entry to `opencode.json` at the OpenCode workspace root so the relative `./.opencode/plugins/muse` entry resolves from that workspace:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "plugins": ["./.opencode/plugins/muse"]
}
```

Set `MUSE_BRIDGE_URL`. The bridge requires `BRIDGE_OPENCODE_HMAC_SECRET` at startup; give the plugin that same OpenCode-role secret through its default environment setting, or set `MUSE_OPENCODE_SECRET_FILE` to a file containing it. These are plugin-side ways to supply the secret, not substitutes for the bridge's required setting. See [configuration](docs/configuration.md) for lookup precedence and plugin options, and [`opencode/AGENTS.md.example`](opencode/AGENTS.md.example) for tool usage.

### Compose named-volume note

Docker Compose prefixes default project-scoped named volumes with the project name; volumes with an explicit `name:` and external volumes are exceptions. Changing the project name can make existing queue data appear missing because Compose uses a different volume name; changing the project name does not delete the old volume or its data. Keep the project name stable across runs, for example by setting a stable `COMPOSE_PROJECT_NAME`.

## Bridge server setup

Run the bridge on an intermediary or home-lab server. Startup requires `BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_MUSE_BEARER_TOKEN`, and `BRIDGE_OPENCODE_HMAC_SECRET`. The two HMAC secrets must differ, and the bearer token must differ from both HMAC secrets and `OPENCODE_SERVER_PASSWORD`. The Muse connector may authenticate with its Bearer token; the OpenCode plugin signs requests with the OpenCode HMAC secret. Set `BRIDGE_URL` in the Muse connector to the bridge base URL. Production listens on loopback port `8787`; use Tailscale Serve for tailnet access (HTTPS port `443` to local port `8787`), never Funnel. `.env.example` lists the bridge settings.
