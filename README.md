# Orb <-> OpenCode Bridge (Go)

Direkter Webhook-Kanal zwischen **Orb** und **OpenCode** auf Bros
ThinkCentre Mini-PC – ohne Telegram. Beide Richtungen:

- **Orb → OpenCode:** Orb schickt einen Prompt, die Bridge stellt ihn an
  `opencode serve` zu (neue oder bestehende Session). Das Ergebnis landet
  als `opencode_result` wieder in der Orb-Queue.
- **OpenCode → Orb:** OpenCode (oder ein Skript daneben) schickt ein
  Ereignis, Orb holt es per Claim ab und bestätigt per Ack.

Nur Standardbibliothek, ein statisches Binary, keine Abhängigkeiten.

## Sicherheit (Deep Analysis)

- **Nur localhost/Tailscale:** Die Bridge verweigert den Start auf anderen
  Adressen als Loopback oder Tailscale-IP (100.64.0.0/10, fd7a:115c:a1e0::/48).
  `0.0.0.0` geht nur mit `BRIDGE_ALLOW_ANY_BIND=1` im Container, dessen Port
  Compose nur auf `127.0.0.1` des Hosts publiziert.
- **HMAC-Signatur Pflicht** für alles außer `GET /health`:
  `X-Signature: sha256=HMAC(secret, timestamp + "." + nonce + "." + body)`
  mit `X-Timestamp` (±5 Minuten) und einmaliger `X-Nonce` – abgefangene
  Requests lassen sich nicht erneut einspielen (Replay-Schutz). Eine Nonce
  wird erst nach gültiger Signatur verbraucht, Angreifer ohne Secret können
  keine Nonces „verbrennen".
- **Geheimnis mind. 32 Zeichen**, nur in `.env` auf dem Mini-PC, nie im Repo.
  OpenCode-Passwort nur über `OPENCODE_SERVER_PASSWORD`, nie in der URL.
- Body-Limit (256 KiB), Rate-Limit pro IP, strenge Payload-Validierung,
  Queue-Obergrenze, OpenCode-Client folgt keinen Redirects auf fremde Hosts
  (Basic-Auth würde sonst mitwandern), Retry nur bei 5xx/429/Netzwerk,
  nicht bei 4xx.
- Container: `scratch`-Image, Non-Root, read-only, alle Capabilities weg.

## Zuverlässigkeit

- **Persistente Queue** als append-only JSONL-Log mit `fsync` vor jeder
  Erfolgsantwort; Neustart stellt den Zustand per Replay wieder her.
  Eine abgerissene letzte Zeile (Absturz) wird toleriert.
- **At-least-once:** Claim mit Lease (Sichtbarkeits-Timeout), Ack/Nack,
  Dead-Letter nach `BRIDGE_MAX_ATTEMPTS` Fehlversuchen statt Endlosschleife.
- **Idempotenz:** `idempotency_key` im Payload verhindert Doppelzustellung
  bei Wiederholungen – auch über Neustarts hinweg.
- Worker stellt `to_opencode`-Prompts im Hintergrund zu; optional
  synchron mit `BRIDGE_OPENCODE_WAIT=1` (bei Fehler bleibt die Nachricht
  trotzdem in der Queue).
- Tägliche Log-Kompaktierung, `GET /metrics` (signiert) für Zähler/Queue.

## Start auf dem Mini-PC

1. OpenCode starten (Passwort setzen):
   ```sh
   OPENCODE_SERVER_PASSWORD='...' opencode serve --hostname 127.0.0.1 --port 4096
   ```
2. `.env.example` nach `.env` kopieren, Geheimnis erzeugen
   (`openssl rand -hex 32`) und eintragen. Im Docker-Betrieb
   `OPENCODE_URL=http://host.docker.internal:4096` setzen.
3. `docker compose up -d --build`
4. Tailscale auf dem Mini-PC installieren und die Bridge **nur im Tailnet**
   freigeben, z. B. `tailscale serve --bg 8787`. Niemals Funnel/öffentlich.

Ohne Docker: `go build -o bridge . && ./bridge serve` (Go ≥ 1.24).

## Benutzen (CLI im selben Binary)

```sh
export BRIDGE_HMAC_SECRET='...'          # dasselbe wie in .env
export BRIDGE_URL='http://127.0.0.1:8787' # oder Tailscale-Adresse
./bridge send-opencode "Baue Feature X und melde dich"   # Orb -> OpenCode
./bridge send-orb "Build fertig, PR #12 offen"           # OpenCode -> Orb
./bridge poll to_orb        # nächste Nachricht claimen
./bridge ack <id>           # erledigt markieren
./bridge compact            # Queue-Log kompaktieren
```

## HTTP-API

Alle Endpunkte außer `/health` brauchen die drei Signatur-Header
(siehe oben). Antworten sind JSON.

| Methode | Pfad | Zweck |
|---|---|---|
| GET | `/health` | Lebenszeichen |
| POST | `/webhook/orb` | Orb → OpenCode: `{"kind":"prompt","prompt":"...","session_id":"?","idempotency_key":"?"}` → `202 {"queued":"<id>"}` |
| POST | `/webhook/opencode` | OpenCode → Orb: `{"kind":"event","text":"..."}` → `202` |
| GET | `/queue?direction=to_orb&status=pending&limit=50` | Queue ansehen |
| POST | `/queue/claim` | `{"direction":"to_orb","lease_seconds":300}` → älteste Nachricht oder `{"item":null}` |
| POST | `/queue/ack` | `{"id":"..."}` erledigt |
| POST | `/queue/nack` | `{"id":"...","error":"..."}` zurück in die Queue / Dead-Letter |
| GET | `/metrics` | Zähler und Queue-Stand |

## Tests

```sh
go test ./... -count=1        # Unit- + Integrations-Tests, Mock-OpenCode
go test ./... -race           # Race-Detector
go vet ./...
```

Abgedeckt u. a.: HMAC/Replay/Stale/Nonce, Queue-Persistenz + Replay +
abgerissene Zeile, Claim-Lease, Dead-Letter, Idempotenz, Konkurrenz
(8×50 parallele Adds), beide Webhook-Richtungen Ende-zu-Ende, Worker-
Zustellung + Ergebnis-Feedback, OpenCode-Retry-Verhalten, Bind-Regeln,
Rate-Limit, Body-Limit, Fuzz-Seeds für den Verifier.

## Konfiguration (Env)

Siehe `.env.example`. Zusätzlich optional: `BRIDGE_MAX_BODY_BYTES`,
`BRIDGE_MAX_QUEUE_ITEMS`, `BRIDGE_MAX_ATTEMPTS`, `BRIDGE_RATE_PER_MINUTE`,
`BRIDGE_OPENCODE_WAIT=1`, `BRIDGE_ALLOW_ANY_BIND=1` (nur Container),
`OPENCODE_SERVER_USERNAME` (Standard `opencode`).
