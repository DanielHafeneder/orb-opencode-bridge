#!/bin/sh
# Echter Docker-Integrationstest mit komplett frischem Volume.
#
# Prueft: Container (UID 65534, read-only, cap_drop ALL) kann auf einem
# frischen benannten Volume die Queue-Datei erstellen, beschreiben und
# nach einem Neustart wieder lesen. Keine root-Loesung, keine offenen
# Rechte: Das Image enthaelt /data mit 0700 / 65534:65534, ein frisches
# Volume uebernimmt Eigentum/Rechte beim ersten Start.
# Ausserdem: OpenCode-HMAC, authentifizierter Muse-Bearer-Request an
# /webhook/orb, Bearer-Claim/Ack fuer to_orb, persistenter Nonce-Replay-
# Schutz ueber Container-Neustart und Fail-closed bei kaputtem
# Nonce-Store-Pfad (Start verweigert, kein Request akzeptiert).
#
# Voraussetzungen: Docker + python3 + curl auf dem Host, Port 8787 auf
# 127.0.0.1 frei (Host-Netzwerk wie in docker-compose.yml).
# Nur Test-Secrets, keine echten Secrets.
set -eu
cd "$(dirname "$0")/.."

IMAGE="orb-opencode-bridge:integration-test"
VOLUME="bridge-itest-$$"
CONTAINER="bridge-itest-$$"
MUSE_SECRET="claude-itest-secret-mindestens-32-zeichen!!"
OPENCODE_SECRET="opencode-itest-secret-mindestens-32-zeich!"
MUSE_BEARER_TOKEN="itest-muse-bearer-token-0123456789abcdef-XYZ_"
MARKER="itest-marker-$$"
MARKER2="itest-marker2-$$"
BEARER_NONCE="itest-bearer-nonce-$$-abcdefgh"
TMPDIR_ITEST="$(mktemp -d)"

cleanup() {
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
  docker volume rm "$VOLUME" >/dev/null 2>&1 || true
  rm -rf "$TMPDIR_ITEST"
}
trap cleanup EXIT INT TERM

command -v docker >/dev/null || { echo "FEHLER: docker nicht gefunden" >&2; exit 1; }
command -v python3 >/dev/null || { echo "FEHLER: python3 nicht gefunden" >&2; exit 1; }
command -v curl >/dev/null || { echo "FEHLER: curl nicht gefunden" >&2; exit 1; }

echo "== Image bauen =="
docker build -t "$IMAGE" .

echo "== Frisches Volume: $VOLUME =="
docker volume create "$VOLUME" >/dev/null

run_bridge() {
  docker run -d --name "$CONTAINER" \
    --network host \
    --read-only --cap-drop ALL \
    --security-opt no-new-privileges:true \
    --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m \
    -v "$VOLUME:/data" \
    -e BRIDGE_MUSE_HMAC_SECRET="$MUSE_SECRET" \
    -e BRIDGE_OPENCODE_HMAC_SECRET="$OPENCODE_SECRET" \
    -e BRIDGE_MUSE_BEARER_TOKEN="$MUSE_BEARER_TOKEN" \
    -e OPENCODE_URL= \
    "$IMAGE" >/dev/null
}

wait_health() {
  i=0
  while [ $i -lt 50 ]; do
    if curl -fsS http://127.0.0.1:8787/health >/dev/null 2>&1; then return 0; fi
    i=$((i + 1)); sleep 0.2
  done
  echo "FEHLER: Bridge nicht gesund, Logs:" >&2
  docker logs "$CONTAINER" >&2 || true
  exit 1
}

# Signierter Request (HMAC v2 wie auth.go) via python3.
signed_post() { # secret pfad body nonce
  SECRET="$1" TARGET="$2" BODY="$3" NONCE="$4" python3 - <<'PY'
import hashlib, hmac, os, time, urllib.request
secret = os.environ["SECRET"].encode()
target, body, nonce = os.environ["TARGET"], os.environ["BODY"].encode(), os.environ["NONCE"]
ts = str(int(time.time()))
msg = b"v2\nPOST\n" + target.encode() + b"\n" + ts.encode() + b"\n" + nonce.encode() + b"\n" + body
sig = "sha256=" + hmac.new(secret, msg, hashlib.sha256).hexdigest()
req = urllib.request.Request("http://127.0.0.1:8787" + target, data=body, method="POST",
    headers={"Content-Type": "application/json", "X-Timestamp": ts,
             "X-Nonce": nonce, "X-Signature": sig})
with urllib.request.urlopen(req, timeout=5) as r:
    print(r.status, r.read().decode())
PY
}

# Authentifizierter Muse-Bearer-Request via python3. Gibt immer
# "<status> <body>" aus (auch bei 401), damit Replay-Erwartungen
# exakt geprueft werden koennen. Token nur aus Test-Variable.
bearer_post() { # pfad body nonce
  TOKEN="$MUSE_BEARER_TOKEN" TARGET="$1" BODY="$2" NONCE="$3" python3 - <<'PY'
import os, time, urllib.error, urllib.request
target, body, nonce = os.environ["TARGET"], os.environ["BODY"].encode(), os.environ["NONCE"]
req = urllib.request.Request("http://127.0.0.1:8787" + target, data=body, method="POST",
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

# Item-ID aus einer Claim-Antwort ("200 {json}") extrahieren.
claim_id() { # claim-ausgabe
  printf '%s' "$1" | python3 -c '
import json, sys
raw = sys.stdin.read()
item = json.loads(raw.split(" ", 1)[1]).get("item") or {}
print(item.get("id", ""))
'
}

echo "== Start 1 (frisches Volume, UID 65534 muss Queue anlegen) =="
run_bridge
wait_health
docker exec "$CONTAINER" /bridge healthcheck 2>/dev/null || true
# OpenCode-HMAC funktioniert weiterhin: Ergebnis an Muse senden.
signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER\"}" "itest-nonce-send-$$-abcdefgh" \
  | grep -q '^202' || { echo "FEHLER: OpenCode-HMAC Ergebnis senden" >&2; docker logs "$CONTAINER" >&2; exit 1; }
echo "OpenCode-HMAC + Queue-Datei erstellt und beschrieben: OK"

echo "== Muse-Bearer: Auftrag an /webhook/orb =="
OUT="$(bearer_post /webhook/orb \
  "{\"kind\":\"prompt\",\"prompt\":\"itest-bearer-auftrag-$$\"}" "$BEARER_NONCE")"
echo "$OUT" | grep -q '^202' || { echo "FEHLER: Bearer /webhook/orb: $OUT" >&2; docker logs "$CONTAINER" >&2; exit 1; }
echo "Bearer /webhook/orb akzeptiert: OK"

echo "== Muse-Bearer: Claim/Ack fuer to_orb =="
OUT="$(bearer_post /queue/claim '{"direction":"to_orb"}' "itest-bearer-claim-$$-abcdefgh")"
echo "$OUT" | grep -q '^200' || { echo "FEHLER: Bearer Claim Status: $OUT" >&2; exit 1; }
echo "$OUT" | grep -q "$MARKER" || { echo "FEHLER: Bearer Claim ohne Marker: $OUT" >&2; exit 1; }
ITEM_ID="$(claim_id "$OUT")"
[ -n "$ITEM_ID" ] || { echo "FEHLER: Claim ohne Item-ID: $OUT" >&2; exit 1; }
OUT="$(bearer_post /queue/ack "{\"id\":\"$ITEM_ID\"}" "itest-bearer-ack-$$-abcdefgh")"
echo "$OUT" | grep -q '^200' || { echo "FEHLER: Bearer Ack: $OUT" >&2; exit 1; }
echo "Bearer Claim/Ack to_orb: OK"

echo "== Neustart (gleicher Container, gleiches Volume) =="
docker restart "$CONTAINER" >/dev/null
wait_health
# Replay derselben Bearer-Nonce nach Neustart muss mit 401 abgelehnt
# werden (persistenter Nonce-Store im Volume, nicht nur RAM).
OUT="$(bearer_post /webhook/orb \
  "{\"kind\":\"prompt\",\"prompt\":\"itest-bearer-auftrag-$$\"}" "$BEARER_NONCE")"
echo "$OUT" | grep -q '^401' || { echo "FEHLER: Bearer-Replay nach Neustart nicht 401: $OUT" >&2; exit 1; }
echo "Bearer-Replay nach Neustart abgelehnt: OK"
# Replay derselben OpenCode-HMAC-Nonce nach Neustart ebenfalls ablehnen.
if signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER\"}" "itest-nonce-send-$$-abcdefgh" >/dev/null 2>&1; then
  echo "FEHLER: OpenCode-Replay nach Neustart akzeptiert" >&2; exit 1
fi
echo "OpenCode-HMAC-Replay nach Neustart abgelehnt: OK"
# Ack war persistent: to_orb ist leer, Marker kommt nicht erneut.
OUT="$(bearer_post /queue/claim '{"direction":"to_orb"}' "itest-bearer-claim2-$$-abcdefgh")"
echo "$OUT" | grep -q '"item":null' || { echo "FEHLER: Ack nach Neustart nicht persistent: $OUT" >&2; exit 1; }
echo "Bearer-Ack nach Neustart persistent: OK"
# Frische Nonces funktionieren nach Neustart weiter (HMAC + Bearer).
signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER2\"}" "itest-nonce-send2-$$-abcdefgh" \
  | grep -q '^202' || { echo "FEHLER: OpenCode-HMAC nach Neustart" >&2; docker logs "$CONTAINER" >&2; exit 1; }
OUT="$(bearer_post /queue/claim '{"direction":"to_orb"}' "itest-bearer-claim3-$$-abcdefgh")"
echo "$OUT" | grep -q "$MARKER2" || { echo "FEHLER: Marker2 nach Neustart nicht lesbar: $OUT" >&2; exit 1; }
ITEM_ID="$(claim_id "$OUT")"
[ -n "$ITEM_ID" ] || { echo "FEHLER: Claim2 ohne Item-ID: $OUT" >&2; exit 1; }
OUT="$(bearer_post /queue/ack "{\"id\":\"$ITEM_ID\"}" "itest-bearer-ack2-$$-abcdefgh")"
echo "$OUT" | grep -q '^200' || { echo "FEHLER: Bearer Ack nach Neustart: $OUT" >&2; exit 1; }
echo "Nach Neustart wieder gelesen (HMAC + Bearer): OK"

echo "== Nonce-Datei persistent im Volume (kein Klartext) =="
docker cp "$CONTAINER:/data/bridge-queue.jsonl.nonces.jsonl" "$TMPDIR_ITEST/nonces.jsonl"
[ -s "$TMPDIR_ITEST/nonces.jsonl" ] || { echo "FEHLER: Nonce-Datei leer/fehlt" >&2; exit 1; }
if grep -q "$BEARER_NONCE" "$TMPDIR_ITEST/nonces.jsonl"; then
  echo "FEHLER: Bearer-Nonce im Klartext in Nonce-Datei" >&2; exit 1
fi
if grep -q "$MUSE_BEARER_TOKEN" "$TMPDIR_ITEST/nonces.jsonl"; then
  echo "FEHLER: Bearer-Token in Nonce-Datei" >&2; exit 1
fi
echo "Nonce persistent gespeichert, kein Klartext: OK"

echo "== Nonce-Store-Fehler: kein Request akzeptiert (fail-closed) =="
docker rm -f "$CONTAINER" >/dev/null
# Nonce-Pfad auf ein nicht anlegbares Verzeichnis im read-only Root-FS:
# Bridge muss den Start verweigern statt ohne Replay-Schutz zu laufen.
docker run -d --name "$CONTAINER" \
  --network host \
  --read-only --cap-drop ALL \
  --security-opt no-new-privileges:true \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m \
  -v "$VOLUME:/data" \
  -e BRIDGE_MUSE_HMAC_SECRET="$MUSE_SECRET" \
  -e BRIDGE_OPENCODE_HMAC_SECRET="$OPENCODE_SECRET" \
  -e BRIDGE_MUSE_BEARER_TOKEN="$MUSE_BEARER_TOKEN" \
  -e BRIDGE_NONCE_DB=/nonce-store-fehler/nonces.jsonl \
  -e OPENCODE_URL= \
  "$IMAGE" >/dev/null
sleep 2
if [ "$(docker inspect -f '{{.State.Running}}' "$CONTAINER")" = "true" ]; then
  echo "FEHLER: Bridge laeuft trotz kaputtem Nonce-Store" >&2
  docker logs "$CONTAINER" >&2; exit 1
fi
if curl -fsS --max-time 2 http://127.0.0.1:8787/health >/dev/null 2>&1; then
  echo "FEHLER: Health trotz kaputtem Nonce-Store erreichbar" >&2; exit 1
fi
echo "Nonce-Store-Fehler fail-closed (Start verweigert): OK"
docker rm -f "$CONTAINER" >/dev/null

echo "== UID/Rechte pruefen (compact als Container-User auf dem Volume) =="
docker run --rm --read-only --cap-drop ALL \
  --security-opt no-new-privileges:true \
  -v "$VOLUME:/data" \
  -e BRIDGE_MUSE_HMAC_SECRET="$MUSE_SECRET" \
  -e BRIDGE_OPENCODE_HMAC_SECRET="$OPENCODE_SECRET" \
  -e BRIDGE_MUSE_BEARER_TOKEN="$MUSE_BEARER_TOKEN" \
  -e OPENCODE_URL= \
  --entrypoint /bridge "$IMAGE" compact
echo "Docker-Integrationstest BESTANDEN"
