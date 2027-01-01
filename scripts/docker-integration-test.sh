#!/bin/sh
# Real Docker integration test with a completely fresh volume.
#
# Checks: container (UID 65534, read-only, cap_drop ALL) can create
# the queue file on a fresh named volume, write to it, and read it
# again after a restart. No root workaround, no open permissions:
# the image contains /data with 0700 / 65534:65534, a fresh volume
# adopts ownership/permissions on first start.
# Plus: OpenCode HMAC, authenticated Muse bearer request to
# /webhook/muse, bearer claim/ack for to_muse, persistent nonce
# replay protection across container restarts, and fail-closed
# behaviour with a broken nonce store path (startup refused, no
# request accepted).
#
# Requirements: Docker + python3 + curl on the host.
# ISOLATION (port collision 2737c24): the test NEVER uses the
# production port 8787. It dynamically picks a free loopback port
# from 20000-29999, passes it to the test container via BRIDGE_PORT,
# and points every request/healthcheck only there.
# Cause of the earlier 401: host networking + fixed 8787; when the
# production bridge was already listening there, the test container
# could not bind, yet the healthcheck answered from the production
# bridge, and the OpenCode HMAC request with the test secret went to
# production (401).
# wait_health() therefore checks label, running state, BRIDGE_PORT
# env, and a healthcheck via docker exec INSIDE the test container
# as well. Cleanup removes only its own label-verified test
# containers/test volumes and never touches production.
# Test secrets only, no real secrets.
set -eu
cd "$(dirname "$0")/.."

IMAGE="muse-opencode-bridge:integration-test"
TEST_ID="$$-$(date +%s)"
VOLUME="bridge-itest-$TEST_ID"
NONCE_VOLUME="bridge-itest-nonce-$TEST_ID"
CONTAINER="bridge-itest-$TEST_ID"
NONCE_CONTAINER="bridge-itest-nonce-$TEST_ID"
COMPACT_CONTAINER="bridge-itest-compact-$TEST_ID"
TEST_LABEL="muse-opencode-bridge.integration-test"
TEST_PORT=""
BASE_URL=""
CONTAINER_CREATED=0
NONCE_CONTAINER_CREATED=0
VOLUME_CREATED=0
NONCE_VOLUME_CREATED=0
MUSE_SECRET="muse-itest-secret-mindestens-32-zeichen!!"
OPENCODE_SECRET="opencode-itest-secret-mindestens-32-zeich!"
MUSE_BEARER_TOKEN="itest-muse-bearer-token-0123456789abcdef-XYZ_"
MARKER="itest-marker-$$"
MARKER2="itest-marker2-$$"
BEARER_NONCE="itest-bearer-nonce-$$-abcdefgh"
TMPDIR_ITEST="$(mktemp -d)"

remove_test_container() { # name created-flag
  [ "$2" = "1" ] || return 0
  label="$(docker inspect -f '{{index .Config.Labels "muse-opencode-bridge.integration-test"}}' "$1" 2>/dev/null || true)"
  if [ "$label" = "$TEST_ID" ]; then
    docker rm -f "$1" >/dev/null 2>&1 || true
  fi
}
remove_test_volume() { # name created-flag
  [ "$2" = "1" ] || return 0
  label="$(docker volume inspect -f '{{index .Labels "muse-opencode-bridge.integration-test"}}' "$1" 2>/dev/null || true)"
  if [ "$label" = "$TEST_ID" ]; then
    docker volume rm "$1" >/dev/null 2>&1 || true
  fi
}
cleanup() {
  # Only its own test containers/test volumes (label-verified).
  remove_test_container "$CONTAINER" "$CONTAINER_CREATED"
  remove_test_container "$NONCE_CONTAINER" "$NONCE_CONTAINER_CREATED"
  remove_test_volume "$VOLUME" "$VOLUME_CREATED"
  remove_test_volume "$NONCE_VOLUME" "$NONCE_VOLUME_CREATED"
  rm -rf "$TMPDIR_ITEST"
}
trap cleanup EXIT INT TERM

command -v docker >/dev/null || { echo "ERROR: docker not found" >&2; exit 1; }
command -v python3 >/dev/null || { echo "ERROR: python3 not found" >&2; exit 1; }
command -v curl >/dev/null || { echo "ERROR: curl not found" >&2; exit 1; }

for name in "$CONTAINER" "$NONCE_CONTAINER" "$COMPACT_CONTAINER"; do
  if docker container inspect "$name" >/dev/null 2>&1; then
    echo "ERROR: container $name already exists, aborting without changes" >&2; exit 1
  fi
done
for name in "$VOLUME" "$NONCE_VOLUME"; do
  if docker volume inspect "$name" >/dev/null 2>&1; then
    echo "ERROR: volume $name already exists, aborting without changes" >&2; exit 1
  fi
done

# Dynamically pick a free loopback port from the safe range
# 20000-29999 (never 8787/production, never 4096/OpenCode).
pick_free_port() {
  python3 - <<'PYEOF'
import random, socket, sys
ports = list(range(20000, 30000))
random.SystemRandom().shuffle(ports)
for port in ports:
    sock = socket.socket()
    try:
        sock.bind(("127.0.0.1", port))
    except OSError:
        sock.close()
        continue
    sock.close()
    print(port)
    sys.exit(0)
sys.exit("no free test port in 20000-29999")
PYEOF
}
set_test_port() {
  TEST_PORT="$(pick_free_port)"
  case "$TEST_PORT" in
    ''|*[!0-9]*) echo "ERROR: invalid test port: $TEST_PORT" >&2; exit 1 ;;
  esac
  if [ "$TEST_PORT" -lt 20000 ] || [ "$TEST_PORT" -gt 29999 ] || [ "$TEST_PORT" = "8787" ]; then
    echo "ERROR: test port outside 20000-29999: $TEST_PORT" >&2; exit 1
  fi
  BASE_URL="http://127.0.0.1:$TEST_PORT"
  echo "Dynamic test port: $TEST_PORT (production 8787 is not used)"
}

echo "== Build image =="
docker build -t "$IMAGE" .

echo "== Fresh volume: $VOLUME =="
docker volume create --label "$TEST_LABEL=$TEST_ID" "$VOLUME" >/dev/null
VOLUME_CREATED=1

run_bridge() {
  CONTAINER_CREATED=1
  docker run -d --name "$CONTAINER" \
    --label "$TEST_LABEL=$TEST_ID" \
    --network host \
    --read-only --cap-drop ALL \
    --security-opt no-new-privileges:true \
    --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m \
    -v "$VOLUME:/data" \
    -e BRIDGE_MUSE_HMAC_SECRET="$MUSE_SECRET" \
    -e BRIDGE_OPENCODE_HMAC_SECRET="$OPENCODE_SECRET" \
    -e BRIDGE_MUSE_BEARER_TOKEN="$MUSE_BEARER_TOKEN" \
    -e BRIDGE_HOST=127.0.0.1 \
    -e BRIDGE_PORT="$TEST_PORT" \
    -e OPENCODE_URL= \
    "$IMAGE" >/dev/null
}

wait_health() {
  # Verify identity: healthy only when the OWN test container
  # (label + running + BRIDGE_PORT env) runs, the healthcheck via
  # docker exec in exactly this container answers, AND the dynamic
  # test address answers. A foreign/production service cannot make
  # the test pass this way.
  if [ -z "$TEST_PORT" ] || [ "$TEST_PORT" = "8787" ]; then
    echo "ERROR: wait_health without a dynamic test port" >&2; return 1
  fi
  i=0
  while [ $i -lt 50 ]; do
    label="$(docker inspect -f '{{index .Config.Labels "muse-opencode-bridge.integration-test"}}' "$CONTAINER" 2>/dev/null || true)"
    running="$(docker inspect -f '{{.State.Running}}' "$CONTAINER" 2>/dev/null || true)"
    if [ "$label" != "$TEST_ID" ]; then
      echo "ERROR: test container label mismatch (identity)" >&2; return 1
    fi
    if [ "$running" != "true" ]; then
      return 1
    fi
    if docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$CONTAINER" 2>/dev/null | grep -qx "BRIDGE_PORT=$TEST_PORT" \
       && docker exec "$CONTAINER" /bridge healthcheck >/dev/null 2>&1 \
       && curl -fsS --max-time 2 "$BASE_URL/health" >/dev/null 2>&1; then
      return 0
    fi
    i=$((i + 1)); sleep 0.2
  done
  return 1
}
wait_health_or_fail() {
  if ! wait_health; then
    echo "ERROR: test container not healthy at $BASE_URL, logs:" >&2
    docker logs "$CONTAINER" >&2 || true
    exit 1
  fi
}
# First start with retry only on a real bind collision inside the
# test port range (race between port selection and container start).
# Production on 8787 is never affected.
start_bridge_initial() {
  attempt=1
  while [ $attempt -le 20 ]; do
    set_test_port
    if run_bridge && wait_health; then
      return 0
    fi
    if docker logs "$CONTAINER" 2>&1 | grep -qi "address already in use"; then
      echo "Test port $TEST_PORT was taken in the meantime, retrying" >&2
      remove_test_container "$CONTAINER" "$CONTAINER_CREATED"
      attempt=$((attempt + 1))
      continue
    fi
    echo "ERROR: test container start failed, logs:" >&2
    docker logs "$CONTAINER" >&2 || true
    exit 1
  done
  echo "ERROR: no free test port after 20 attempts" >&2; exit 1
}

# Signed request (HMAC v2 as in auth.go) via python3.
signed_post() { # secret path body nonce
  SECRET="$1" BASE_URL="$BASE_URL" TARGET="$2" BODY="$3" NONCE="$4" python3 - <<'PY'
import hashlib, hmac, os, time, urllib.error, urllib.request
secret = os.environ["SECRET"].encode()
target, body, nonce = os.environ["TARGET"], os.environ["BODY"].encode(), os.environ["NONCE"]
ts = str(int(time.time()))
msg = b"v2\nPOST\n" + target.encode() + b"\n" + ts.encode() + b"\n" + nonce.encode() + b"\n" + body
sig = "sha256=" + hmac.new(secret, msg, hashlib.sha256).hexdigest()
req = urllib.request.Request(os.environ["BASE_URL"] + target, data=body, method="POST",
    headers={"Content-Type": "application/json", "X-Timestamp": ts,
             "X-Nonce": nonce, "X-Signature": sig})
try:
    with urllib.request.urlopen(req, timeout=5) as r:
        print(r.status, r.read().decode())
except urllib.error.HTTPError as e:
    print(e.code, e.read().decode())
PY
}

# Authenticated Muse bearer request via python3. Always prints
# "<status> <body>" (including on 401), so replay expectations can
# be checked exactly. Token from the test variable only.
bearer_post() { # path body nonce
  TOKEN="$MUSE_BEARER_TOKEN" BASE_URL="$BASE_URL" TARGET="$1" BODY="$2" NONCE="$3" python3 - <<'PY'
import os, time, urllib.error, urllib.request
target, body, nonce = os.environ["TARGET"], os.environ["BODY"].encode(), os.environ["NONCE"]
req = urllib.request.Request(os.environ["BASE_URL"] + target, data=body, method="POST",
    headers={"Content-Type": "application/json",
             "Authorization": "Bearer " + os.environ["TOKEN"],
             "X-Timestamp": str(int(time.time())), "X-Nonce": nonce})
try:
    with urllib.request.urlopen(req, timeout=5) as r:
        print(r.status, r.read().decode())
except urllib.error.HTTPError as e:
    print(e.code, e.read().decode())
PY
}

# Extract the item ID from a claim response ("200 {json}").
claim_id() { # claim-ausgabe
  printf '%s' "$1" | python3 -c '
import json, sys
raw = sys.stdin.read()
item = json.loads(raw.split(" ", 1)[1]).get("item") or {}
print(item.get("id", ""))
'
}

echo "== Start 1 (fresh volume, UID 65534 must create the queue) =="
start_bridge_initial
echo "Test container identified and healthy at $BASE_URL: OK"
# OpenCode HMAC against the TEST container (dynamic port, test
# secret): send a result to Muse. A 202 here plus a later claim of
# the marker from the test volume proves production is not answering.
OUT="$(signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER\",\"session_id\":\"ses-itest-orchestrator\"}" "itest-nonce-send-$$-abcdefgh")"
echo "$OUT" | grep -q '^202' || { echo "ERROR: OpenCode HMAC sending result to test container: $OUT" >&2; docker logs "$CONTAINER" >&2; exit 1; }
echo "OpenCode HMAC + queue file created and written: OK"

echo "== Muse bearer: task to /webhook/muse =="
OUT="$(bearer_post /webhook/muse \
  "{\"kind\":\"prompt\",\"prompt\":\"itest-bearer-task-$$\"}" "$BEARER_NONCE")"
echo "$OUT" | grep -q '^202' || { echo "ERROR: Bearer /webhook/muse: $OUT" >&2; docker logs "$CONTAINER" >&2; exit 1; }
echo "Bearer /webhook/muse accepted: OK"

echo "== Muse bearer: claim/ack for to_muse =="
OUT="$(bearer_post /queue/claim '{"direction":"to_muse"}' "itest-bearer-claim-$$-abcdefgh")"
echo "$OUT" | grep -q '^200' || { echo "ERROR: Bearer claim Status: $OUT" >&2; exit 1; }
echo "$OUT" | grep -q "$MARKER" || { echo "ERROR: Bearer claim without marker: $OUT" >&2; exit 1; }
ITEM_ID="$(claim_id "$OUT")"
[ -n "$ITEM_ID" ] || { echo "ERROR: Claim without item ID: $OUT" >&2; exit 1; }
OUT="$(bearer_post /queue/ack "{\"id\":\"$ITEM_ID\"}" "itest-bearer-ack-$$-abcdefgh")"
echo "$OUT" | grep -q '^200' || { echo "ERROR: Bearer ack: $OUT" >&2; exit 1; }
echo "Bearer claim/Ack to_muse: OK"

echo "== Restart (same container, same volume) =="
docker restart "$CONTAINER" >/dev/null
wait_health_or_fail
# Replay of the same bearer nonce after restart must be rejected
# with 401 (persistent nonce store in the volume, not just RAM).
OUT="$(bearer_post /webhook/muse \
  "{\"kind\":\"prompt\",\"prompt\":\"itest-bearer-task-$$\"}" "$BEARER_NONCE")"
echo "$OUT" | grep -q '^401' || { echo "ERROR: Bearer replay after restart not 401: $OUT" >&2; exit 1; }
echo "Bearer replay after restart rejected: OK"
# Replay of the same OpenCode HMAC nonce after restart is rejected too.
OUT="$(signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER\",\"session_id\":\"ses-itest-orchestrator\"}" "itest-nonce-send-$$-abcdefgh")"
echo "$OUT" | grep -q '^401' || { echo "ERROR: OpenCode replay after restart not 401: $OUT" >&2; exit 1; }
echo "OpenCode HMAC replay after restart rejected: OK"
# Ack persisted: to_muse is empty, the marker does not return.
OUT="$(bearer_post /queue/claim '{"direction":"to_muse"}' "itest-bearer-claim2-$$-abcdefgh")"
echo "$OUT" | grep -q '"item":null' || { echo "ERROR: Ack after restart not persistent: $OUT" >&2; exit 1; }
echo "Bearer ack after restart persistent: OK"
# Fresh nonces keep working after restart (HMAC + bearer).
OUT="$(signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER2\",\"session_id\":\"ses-itest-orchestrator\"}" "itest-nonce-send2-$$-abcdefgh")"
echo "$OUT" | grep -q '^202' || { echo "ERROR: OpenCode HMAC after restart: $OUT" >&2; docker logs "$CONTAINER" >&2; exit 1; }
OUT="$(bearer_post /queue/claim '{"direction":"to_muse"}' "itest-bearer-claim3-$$-abcdefgh")"
echo "$OUT" | grep -q "$MARKER2" || { echo "ERROR: Marker2 after restart not readable: $OUT" >&2; exit 1; }
ITEM_ID="$(claim_id "$OUT")"
[ -n "$ITEM_ID" ] || { echo "ERROR: Claim2 without item ID: $OUT" >&2; exit 1; }
OUT="$(bearer_post /queue/ack "{\"id\":\"$ITEM_ID\"}" "itest-bearer-ack2-$$-abcdefgh")"
echo "$OUT" | grep -q '^200' || { echo "ERROR: Bearer ack after restart: $OUT" >&2; exit 1; }
echo "Read again after restart (HMAC + Bearer): OK"

echo "== Nonce file persistent in the volume (no plaintext) =="
docker cp "$CONTAINER:/data/bridge-queue.jsonl.nonces.jsonl" "$TMPDIR_ITEST/nonces.jsonl"
[ -s "$TMPDIR_ITEST/nonces.jsonl" ] || { echo "ERROR: Nonce file empty/missing" >&2; exit 1; }
if grep -q "$BEARER_NONCE" "$TMPDIR_ITEST/nonces.jsonl"; then
  echo "ERROR: Bearer nonce in plaintext in nonce file" >&2; exit 1
fi
if grep -q "$MUSE_BEARER_TOKEN" "$TMPDIR_ITEST/nonces.jsonl"; then
  echo "ERROR: Bearer token in nonce file" >&2; exit 1
fi
echo "Nonce stored persistently, no plaintext: OK"

echo "== Nonce store failure: no request accepted (fail-closed, isolated) =="
remove_test_container "$CONTAINER" "$CONTAINER_CREATED"
CONTAINER_CREATED=0
docker volume create --label "$TEST_LABEL=$TEST_ID" "$NONCE_VOLUME" >/dev/null
NONCE_VOLUME_CREATED=1
set_test_port
# Nonce path pointing at a directory that cannot be created in the
# read-only root FS: the bridge must refuse to start instead of
# running without replay protection.
NONCE_CONTAINER_CREATED=1
docker run -d --name "$NONCE_CONTAINER" \
  --label "$TEST_LABEL=$TEST_ID" \
  --network host \
  --read-only --cap-drop ALL \
  --security-opt no-new-privileges:true \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m \
  -v "$NONCE_VOLUME:/data" \
  -e BRIDGE_MUSE_HMAC_SECRET="$MUSE_SECRET" \
  -e BRIDGE_OPENCODE_HMAC_SECRET="$OPENCODE_SECRET" \
  -e BRIDGE_MUSE_BEARER_TOKEN="$MUSE_BEARER_TOKEN" \
  -e BRIDGE_HOST=127.0.0.1 \
  -e BRIDGE_PORT="$TEST_PORT" \
  -e BRIDGE_NONCE_DB=/nonce-store-failure/nonces.jsonl \
  -e OPENCODE_URL= \
  "$IMAGE" >/dev/null
i=0
while [ $i -lt 25 ]; do
  [ "$(docker inspect -f '{{.State.Running}}' "$NONCE_CONTAINER" 2>/dev/null || true)" = "true" ] || break
  i=$((i + 1)); sleep 0.2
done
label="$(docker inspect -f '{{index .Config.Labels "muse-opencode-bridge.integration-test"}}' "$NONCE_CONTAINER" 2>/dev/null || true)"
[ "$label" = "$TEST_ID" ] || { echo "ERROR: Nonce test container label mismatch" >&2; exit 1; }
if [ "$(docker inspect -f '{{.State.Running}}' "$NONCE_CONTAINER")" = "true" ]; then
  echo "ERROR: Bridge running despite broken nonce store" >&2
  docker logs "$NONCE_CONTAINER" >&2; exit 1
fi
if curl -fsS --max-time 2 "$BASE_URL/health" >/dev/null 2>&1; then
  echo "ERROR: Health reachable on test port despite broken nonce store" >&2; exit 1
fi
echo "Nonce store failure fail-closed (startup refused, isolated): OK"
remove_test_container "$NONCE_CONTAINER" "$NONCE_CONTAINER_CREATED"
NONCE_CONTAINER_CREATED=0
remove_test_volume "$NONCE_VOLUME" "$NONCE_VOLUME_CREATED"
NONCE_VOLUME_CREATED=0

echo "== Check UID/permissions (compact as container user on the volume) =="
docker run --rm --name "$COMPACT_CONTAINER" \
  --label "$TEST_LABEL=$TEST_ID" \
  --network none \
  --read-only --cap-drop ALL \
  --security-opt no-new-privileges:true \
  -v "$VOLUME:/data" \
  -e BRIDGE_MUSE_HMAC_SECRET="$MUSE_SECRET" \
  -e BRIDGE_OPENCODE_HMAC_SECRET="$OPENCODE_SECRET" \
  -e BRIDGE_MUSE_BEARER_TOKEN="$MUSE_BEARER_TOKEN" \
  -e BRIDGE_HOST=127.0.0.1 \
  -e BRIDGE_PORT="$TEST_PORT" \
  -e OPENCODE_URL= \
  --entrypoint /bridge "$IMAGE" compact
echo "Docker integration test PASSED"
