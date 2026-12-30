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
# Voraussetzungen: Docker + python3 + curl auf dem Host.
# ISOLATION (Port-Kollision 2737c24): Der Test verwendet NIEMALS den
# produktiven Port 8787. Er ermittelt dynamisch einen freien Loopback-
# Port aus 20000-29999, uebergibt ihn per BRIDGE_PORT an den Test-
# container und richtet alle Requests/Healthchecks nur dorthin.
# Ursache des frueheren 401: Host-Netzwerk + fest 8787; lief dort schon
# die produktive Bridge, konnte der Testcontainer nicht binden, der
# Healthcheck antwortete aber von der produktiven Bridge, und der
# OpenCode-HMAC-Request mit Test-Secret ging an die Produktion (401).
# wait_health() prueft deshalb zusaetzlich Label, Running-Status,
# BRIDGE_PORT-Env und einen Healthcheck per docker exec IM Test-
# container. Cleanup entfernt nur eigene, per Label verifizierte
# Testcontainer/Testvolumes und fasst Produktion nie an.
# Nur Test-Secrets, keine echten Secrets.
set -eu
cd "$(dirname "$0")/.."

IMAGE="orb-opencode-bridge:integration-test"
TEST_ID="$$-$(date +%s)"
VOLUME="bridge-itest-$TEST_ID"
NONCE_VOLUME="bridge-itest-nonce-$TEST_ID"
CONTAINER="bridge-itest-$TEST_ID"
NONCE_CONTAINER="bridge-itest-nonce-$TEST_ID"
COMPACT_CONTAINER="bridge-itest-compact-$TEST_ID"
TEST_LABEL="orb-opencode-bridge.integration-test"
TEST_PORT=""
BASE_URL=""
CONTAINER_CREATED=0
NONCE_CONTAINER_CREATED=0
VOLUME_CREATED=0
NONCE_VOLUME_CREATED=0
MUSE_SECRET="claude-itest-secret-mindestens-32-zeichen!!"
OPENCODE_SECRET="opencode-itest-secret-mindestens-32-zeich!"
MUSE_BEARER_TOKEN="itest-muse-bearer-token-0123456789abcdef-XYZ_"
MARKER="itest-marker-$$"
MARKER2="itest-marker2-$$"
BEARER_NONCE="itest-bearer-nonce-$$-abcdefgh"
TMPDIR_ITEST="$(mktemp -d)"

remove_test_container() { # name created-flag
  [ "$2" = "1" ] || return 0
  label="$(docker inspect -f '{{index .Config.Labels "orb-opencode-bridge.integration-test"}}' "$1" 2>/dev/null || true)"
  if [ "$label" = "$TEST_ID" ]; then
    docker rm -f "$1" >/dev/null 2>&1 || true
  fi
}
remove_test_volume() { # name created-flag
  [ "$2" = "1" ] || return 0
  label="$(docker volume inspect -f '{{index .Labels "orb-opencode-bridge.integration-test"}}' "$1" 2>/dev/null || true)"
  if [ "$label" = "$TEST_ID" ]; then
    docker volume rm "$1" >/dev/null 2>&1 || true
  fi
}
cleanup() {
  # Ausschliesslich eigene Testcontainer/Testvolumes (Label-verifiziert).
  remove_test_container "$CONTAINER" "$CONTAINER_CREATED"
  remove_test_container "$NONCE_CONTAINER" "$NONCE_CONTAINER_CREATED"
  remove_test_volume "$VOLUME" "$VOLUME_CREATED"
  remove_test_volume "$NONCE_VOLUME" "$NONCE_VOLUME_CREATED"
  rm -rf "$TMPDIR_ITEST"
}
trap cleanup EXIT INT TERM

command -v docker >/dev/null || { echo "FEHLER: docker nicht gefunden" >&2; exit 1; }
command -v python3 >/dev/null || { echo "FEHLER: python3 nicht gefunden" >&2; exit 1; }
command -v curl >/dev/null || { echo "FEHLER: curl nicht gefunden" >&2; exit 1; }

for name in "$CONTAINER" "$NONCE_CONTAINER" "$COMPACT_CONTAINER"; do
  if docker container inspect "$name" >/dev/null 2>&1; then
    echo "FEHLER: Container $name existiert bereits, Abbruch ohne Eingriff" >&2; exit 1
  fi
done
for name in "$VOLUME" "$NONCE_VOLUME"; do
  if docker volume inspect "$name" >/dev/null 2>&1; then
    echo "FEHLER: Volume $name existiert bereits, Abbruch ohne Eingriff" >&2; exit 1
  fi
done

# Dynamisch freien Loopback-Port aus sicherem Bereich 20000-29999
# ermitteln (niemals 8787/Produktion, niemals 4096/OpenCode).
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
sys.exit("kein freier Test-Port in 20000-29999")
PYEOF
}
set_test_port() {
  TEST_PORT="$(pick_free_port)"
  case "$TEST_PORT" in
    ''|*[!0-9]*) echo "FEHLER: ungueltiger Test-Port: $TEST_PORT" >&2; exit 1 ;;
  esac
  if [ "$TEST_PORT" -lt 20000 ] || [ "$TEST_PORT" -gt 29999 ] || [ "$TEST_PORT" = "8787" ]; then
    echo "FEHLER: Test-Port ausserhalb 20000-29999: $TEST_PORT" >&2; exit 1
  fi
  BASE_URL="http://127.0.0.1:$TEST_PORT"
  echo "Dynamischer Test-Port: $TEST_PORT (Produktion 8787 wird nicht verwendet)"
}

echo "== Image bauen =="
docker build -t "$IMAGE" .

echo "== Frisches Volume: $VOLUME =="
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
  # Identitaet sichern: Nur gesund, wenn der EIGENE Testcontainer
  # (Label + Running + BRIDGE_PORT-Env) laeuft, der Healthcheck per
  # docker exec in genau diesem Container antwortet UND die dynamische
  # Testadresse antwortet. Ein fremder/produktiver Dienst kann den
  # Test damit nicht bestehen lassen.
  if [ -z "$TEST_PORT" ] || [ "$TEST_PORT" = "8787" ]; then
    echo "FEHLER: wait_health ohne dynamischen Test-Port" >&2; return 1
  fi
  i=0
  while [ $i -lt 50 ]; do
    label="$(docker inspect -f '{{index .Config.Labels "orb-opencode-bridge.integration-test"}}' "$CONTAINER" 2>/dev/null || true)"
    running="$(docker inspect -f '{{.State.Running}}' "$CONTAINER" 2>/dev/null || true)"
    if [ "$label" != "$TEST_ID" ]; then
      echo "FEHLER: Testcontainer-Label stimmt nicht (Identitaet)" >&2; return 1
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
    echo "FEHLER: Testcontainer nicht gesund auf $BASE_URL, Logs:" >&2
    docker logs "$CONTAINER" >&2 || true
    exit 1
  fi
}
# Erststart mit Retry nur bei echter Bind-Kollision im Test-Portbereich
# (Race zwischen Port-Ermittlung und Containerstart). Produktion auf
# 8787 ist davon nie betroffen.
start_bridge_initial() {
  attempt=1
  while [ $attempt -le 20 ]; do
    set_test_port
    if run_bridge && wait_health; then
      return 0
    fi
    if docker logs "$CONTAINER" 2>&1 | grep -qi "address already in use"; then
      echo "Test-Port $TEST_PORT wurde zwischenzeitlich belegt, neuer Versuch" >&2
      remove_test_container "$CONTAINER" "$CONTAINER_CREATED"
      attempt=$((attempt + 1))
      continue
    fi
    echo "FEHLER: Testcontainer-Start fehlgeschlagen, Logs:" >&2
    docker logs "$CONTAINER" >&2 || true
    exit 1
  done
  echo "FEHLER: kein freier Test-Port nach 20 Versuchen" >&2; exit 1
}

# Signierter Request (HMAC v2 wie auth.go) via python3.
signed_post() { # secret pfad body nonce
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

# Authentifizierter Muse-Bearer-Request via python3. Gibt immer
# "<status> <body>" aus (auch bei 401), damit Replay-Erwartungen
# exakt geprueft werden koennen. Token nur aus Test-Variable.
bearer_post() { # pfad body nonce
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
start_bridge_initial
echo "Testcontainer identifiziert und gesund auf $BASE_URL: OK"
# OpenCode-HMAC gegen den TESTcontainer (dynamischer Port, Test-Secret):
# Ergebnis an Muse senden. 202 hier plus spaeterer Claim des Markers
# aus dem Test-Volume beweist, dass nicht die Produktion antwortet.
OUT="$(signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER\",\"session_id\":\"ses-itest-orchestrator\"}" "itest-nonce-send-$$-abcdefgh")"
echo "$OUT" | grep -q '^202' || { echo "FEHLER: OpenCode-HMAC Ergebnis senden an Testcontainer: $OUT" >&2; docker logs "$CONTAINER" >&2; exit 1; }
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
wait_health_or_fail
# Replay derselben Bearer-Nonce nach Neustart muss mit 401 abgelehnt
# werden (persistenter Nonce-Store im Volume, nicht nur RAM).
OUT="$(bearer_post /webhook/orb \
  "{\"kind\":\"prompt\",\"prompt\":\"itest-bearer-auftrag-$$\"}" "$BEARER_NONCE")"
echo "$OUT" | grep -q '^401' || { echo "FEHLER: Bearer-Replay nach Neustart nicht 401: $OUT" >&2; exit 1; }
echo "Bearer-Replay nach Neustart abgelehnt: OK"
# Replay derselben OpenCode-HMAC-Nonce nach Neustart ebenfalls ablehnen.
OUT="$(signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER\",\"session_id\":\"ses-itest-orchestrator\"}" "itest-nonce-send-$$-abcdefgh")"
echo "$OUT" | grep -q '^401' || { echo "FEHLER: OpenCode-Replay nach Neustart nicht 401: $OUT" >&2; exit 1; }
echo "OpenCode-HMAC-Replay nach Neustart abgelehnt: OK"
# Ack war persistent: to_orb ist leer, Marker kommt nicht erneut.
OUT="$(bearer_post /queue/claim '{"direction":"to_orb"}' "itest-bearer-claim2-$$-abcdefgh")"
echo "$OUT" | grep -q '"item":null' || { echo "FEHLER: Ack nach Neustart nicht persistent: $OUT" >&2; exit 1; }
echo "Bearer-Ack nach Neustart persistent: OK"
# Frische Nonces funktionieren nach Neustart weiter (HMAC + Bearer).
OUT="$(signed_post "$OPENCODE_SECRET" /webhook/opencode \
  "{\"kind\":\"result\",\"text\":\"$MARKER2\",\"session_id\":\"ses-itest-orchestrator\"}" "itest-nonce-send2-$$-abcdefgh")"
echo "$OUT" | grep -q '^202' || { echo "FEHLER: OpenCode-HMAC nach Neustart: $OUT" >&2; docker logs "$CONTAINER" >&2; exit 1; }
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

echo "== Nonce-Store-Fehler: kein Request akzeptiert (fail-closed, isoliert) =="
remove_test_container "$CONTAINER" "$CONTAINER_CREATED"
CONTAINER_CREATED=0
docker volume create --label "$TEST_LABEL=$TEST_ID" "$NONCE_VOLUME" >/dev/null
NONCE_VOLUME_CREATED=1
set_test_port
# Nonce-Pfad auf ein nicht anlegbares Verzeichnis im read-only Root-FS:
# Bridge muss den Start verweigern statt ohne Replay-Schutz zu laufen.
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
  -e BRIDGE_NONCE_DB=/nonce-store-fehler/nonces.jsonl \
  -e OPENCODE_URL= \
  "$IMAGE" >/dev/null
i=0
while [ $i -lt 25 ]; do
  [ "$(docker inspect -f '{{.State.Running}}' "$NONCE_CONTAINER" 2>/dev/null || true)" = "true" ] || break
  i=$((i + 1)); sleep 0.2
done
label="$(docker inspect -f '{{index .Config.Labels "orb-opencode-bridge.integration-test"}}' "$NONCE_CONTAINER" 2>/dev/null || true)"
[ "$label" = "$TEST_ID" ] || { echo "FEHLER: Nonce-Testcontainer-Label stimmt nicht" >&2; exit 1; }
if [ "$(docker inspect -f '{{.State.Running}}' "$NONCE_CONTAINER")" = "true" ]; then
  echo "FEHLER: Bridge laeuft trotz kaputtem Nonce-Store" >&2
  docker logs "$NONCE_CONTAINER" >&2; exit 1
fi
if curl -fsS --max-time 2 "$BASE_URL/health" >/dev/null 2>&1; then
  echo "FEHLER: Health auf Test-Port trotz kaputtem Nonce-Store erreichbar" >&2; exit 1
fi
echo "Nonce-Store-Fehler fail-closed (Start verweigert, isoliert): OK"
remove_test_container "$NONCE_CONTAINER" "$NONCE_CONTAINER_CREATED"
NONCE_CONTAINER_CREATED=0
remove_test_volume "$NONCE_VOLUME" "$NONCE_VOLUME_CREATED"
NONCE_VOLUME_CREATED=0

echo "== UID/Rechte pruefen (compact als Container-User auf dem Volume) =="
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
echo "Docker-Integrationstest BESTANDEN"
