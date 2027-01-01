# Orb <-> OpenCode Bridge (Go)

Direkter Webhook-Kanal zwischen **Muse (Orb)** und **OpenCode** auf Bros
Debian-Server – ohne Telegram, ohne Shell-Zugriff für Muse. Beide Richtungen:

- **Muse → OpenCode:** Muse schickt eine Aufgabe, die Bridge stellt sie an
  `opencode serve` zu (neue oder eigene bestehende Session). Das Ergebnis
  landet als `opencode_result` wieder in der `to_orb`-Queue.
- **OpenCode → Muse:** OpenCode (oder ein Skript daneben) schickt ein
  Ergebnis/Ereignis, Muse holt es per Claim ab und bestätigt per Ack/Nack.

Nur Standardbibliothek, ein statisches Binary, keine Abhängigkeiten,
kein `exec.Command`, keine Shell und kein beliebiger
Host-Dateisystemzugriff über die HTTP-API. Die Bridge selbst benötigt
selbstverständlich Dateizugriff auf ihr dediziertes Queue-Volume
(`/data`, nur dort, siehe unten).

## Rollenbasierte Berechtigungen

Zwei getrennte HMAC-Secrets plus ein dediziertes Muse-Bearer-Token
(`BRIDGE_MUSE_BEARER_TOKEN`, nur Muse-Rolle, aus dem Secure Vault),
serverseitig pro Route geprüft. Die Rolle ergibt sich nur aus der
erfolgreich geprüften Authentifizierung – sie kann nicht per Header oder
Payload behauptet werden. Gültige Auth der falschen Rolle ergibt **403**,
ungültige **401**.

| Route | Muse (HMAC `BRIDGE_MUSE_HMAC_SECRET` oder Bearer `BRIDGE_MUSE_BEARER_TOKEN`) | OpenCode (`BRIDGE_OPENCODE_HMAC_SECRET`) |
|---|---|---|
| `POST /webhook/orb` (Aufgabe an OpenCode) | ✅ | ❌ 403 |
| `POST /webhook/opencode` (Ergebnis an Muse) | ❌ 403 | ✅ |
| `POST /queue/claim` nur `direction=to_orb` | ✅ (`to_opencode` = 403) | ❌ 403 |
| `POST /queue/ack` / `/queue/nack` nur `to_orb`-IDs | ✅ (`to_opencode`-ID = 403) | ❌ 403 |
| `GET /health` | offen, keine Details | offen, keine Details |

Es gibt bewusst **keine** Queue-Liste, **keine** Metrics und keine sonstige
Verwaltungsroute über HTTP (404 für beide Rollen). Muse kann `to_opencode`
weder lesen noch manipulieren, OpenCode kann keine Aufgaben im Namen von
Muse einreichen und nichts claimen/bestätigen. `compact` ist eine rein
lokale Host-CLI (direkter DB-Zugriff), über das Netz nicht erreichbar.

## Sicherheit

- **Signatur v2:** `X-Signature: sha256=HMAC-SHA256(secret, "v2\n" + METHODE
  + "\n" + PFAD+QUERY + "\n" + Timestamp + "\n" + Nonce + "\n" + Body)`,
  MAC-Vergleich in konstanter Zeit (`hmac.Equal`). Methode+Ziel sind
  mit-signiert: keine Übertragung auf andere Endpunkte, altes Schema wird
  abgelehnt. `X-Timestamp` ±5 Minuten, einmalige `X-Nonce` pro Rolle
  (Replay-Schutz, Nonce wird erst nach gültiger Signatur verbraucht).
  Verbrauchte Nonces werden persistent in einer kleinen JSONL-Datei im
  Queue-Volume gespeichert (nur SHA-256-Hash aus Rolle+Nonce, `0600`,
  fsync vor Antwort, Ablauf nach dem Replay-Fenster, Kompaktierung),
  damit ein Neustart innerhalb des Fensters keinen Replay erlaubt.
  Schlägt das Schreiben fehl, wird der Request fail-closed abgelehnt.
  Annahme: genau eine Bridge-Instanz pro Volume.
- **Muse-Bearer-Token:** `Authorization: Bearer <token>` exakt (ein
  Leerzeichen, Token A-Za-z0-9_- , mind. 43 Zeichen = >=32 Byte Zufall),
  zusätzlich `X-Timestamp` (Unix-Sekunden, ±5 Min) und einmalige
  `X-Nonce` (16-128 Zeichen) – Nonce wird wie bei HMAC persistent
  verbraucht (Replay-Schutz, fail-closed). `X-Signature` ist mit Bearer
  verboten; ist `Authorization` gesetzt, wird niemals auf HMAC
  zurückgefallen (kein Downgrade, keine gemischte Auth). Tokenvergleich
  über SHA-256-Hashes in konstanter Zeit, Token nie in Logs/Fehlern.
  Gültiges Token auf OpenCode-Route = 403, sonst 401. Nur Muse-Routen.
- **Secrets:** je Rolle mind. 32 Zeichen, müssen verschieden sein (Start
  verweigert sonst), nur in `.env` auf dem Host (Dateirechte 600), nie im
  Repo. Muse-Secret kennt nur die Muse-Seite, OpenCode-Secret nur die
  OpenCode-Seite; der Bridge-Server kennt beide zum Verifizieren.
- **Strikte Payloads:** nur erlaubte JSON-Felder (unbekannte = 400, kein
  Einschmuggeln von `tools`/`direction`/…), nur ein JSON-Objekt,
  `Content-Type: application/json`, keine Query-Parameter auf geschützten
  Routen, Body-Limit 256 KiB, Rate-Limit pro IP, Queue-Obergrenze.
  `kind` ist pro Route fixiert (`prompt` bzw. `event`/`result`);
  `opencode_result` ist intern und extern nicht fälschbar.
- **Sessions/Routing:** Ohne `session_id` bekommt jeder unabhängige
  Muse-Auftrag deterministisch (aus der Queue-ID) eine eigene
  OpenCode-Session; unabhängige Aufträge teilen nie eine Session.
  Mit expliziter `session_id` darf Muse nur Sessions fortsetzen, die
  der Bridge bekannt sind (selbst zugestellt oder von einer
  Orchestrator-Session gemeldet) – keine fremden/erratenen IDs.
  **OpenCode → Muse → OpenCode:** Die Orchestrator-Session sendet
  `POST /webhook/opencode` mit `kind=result` und `session_id`
  (für `result` Pflicht, fehlend/ungültig = 400; `kind=event` darf
  ohne Session bleiben, ist dann aber nicht beantwortbar); sie wird
  im Queue-Item persistiert und per Claim an Muse gegeben. Muse
  antwortet mit `POST /webhook/orb` mit `prompt`, derselben
  `session_id` und `reply_to` = ID des Auftrags. Eine Rückantwort
  ist nur für einen bereits **geclaimten** Auftrag zulässig
  (`pending`/unbekannt/falsche Session = Ablehnung); bei `done`
  nur noch als idempotente Duplikaterkennung einer bereits
  existierenden Rückantwort. Die Bridge prüft die
  Übereinstimmung, leitet den Idempotenz-Schlüssel immer aus
  `reply_to` ab (nicht vom Aufrufer überschreibbar)
  (dieselbe Rückantwort wird nie doppelt eingereiht/ausgeführt) und
  der Worker stellt sie als **synthetische** Nachricht in genau diese
  Session zu (`POST /api/session/{id}/synthetic`), nicht als User-Prompt.
  Text ist `<background-result kind="muse" queue="<reply_to>"
  state="completed">…</background-result>`, Beschreibung
  `Muse-Antwort (Queue-ID <reply_to>)`, Metadaten
  `{"source":"orb-muse","queueID":"<reply_to>"}`; die Message-ID ist
  deterministisch aus der Queue-ID abgeleitet. Damit erscheint die
  Antwort als Muse-Hintergrundmeldung statt als Nutzereingabe.
  Standardmäßig startet sie mit `resume=true` einen Agent-Turn und
  liefert wie bisher `opencode_result`-Feedback (inkl.
  `reply_to`). Mit `reply_resume=false` am ursprünglichen
  OpenCode-Auftrag (`kind=result`) wird die Einstellung auf die
  Rückantwort vererbt: synthetische Zustellung mit `resume=false`
  (nur Inbox, kein Agent-Turn, kein Feedback). `reply_resume` wird
  nur auf `/webhook/opencode` bei `kind=result` akzeptiert, nicht auf
  `/webhook/orb`. `reply_to` auf `opencode_result`-Feedback ist
  verboten (keine Antwort-Schleife).
- **OpenCode-Anbindung:** nur `http://127.0.0.1:4096` (Loopback, Port 4096,
  kein Pfad/Query/Userinfo – sonst Startverweigerung), nur definierte
  HTTP-API (OpenCode 2.7.0 V2: `POST /api/session` mit
  `location.directory=/srv/opencode/workspace`,
  `POST /api/session/{id}/prompt` mit `{"id","text"}` plus nur bei
  einer **neu erzeugten** Muse-Session `metadata`:
  `{"agent":…,"model":{"providerID":…,"modelID":…}}` (wie die
  OpenCode-Weboberfläche, Werte aus `OPENCODE_DEFAULT_AGENT` /
  `OPENCODE_DEFAULT_PROVIDER_ID` / `OPENCODE_DEFAULT_MODEL_ID`,
  Standard `build` / `opencode` / `muse-ember-1.1-free`, nie aus dem
  Webhook-Payload). Bei expliziter bestehender Session und bei
  Orchestrator-Rückantworten wird `metadata` komplett weggelassen,
  damit vorhandene Session-Einstellungen (Modell/Agent) nicht durch
  Defaults überschrieben werden – nur Annahme,
  danach Polling `GET /api/session/{id}/message` bis zum idle-Marker
  des Turns, `GET /api/info`), keine Redirects auf fremde Hosts.
  Die Prompt-ID (und die synthetische Reply-ID) ist deterministisch aus
  der Queue-ID abgeleitet (Idempotenz), POSTs werden trotzdem nie blind
  wiederholt; Timeout oder Fehler nach Annahme = `unknown`, manuelle
  Klärung. Für `reply_to`-Rückantworten wird `POST
  /api/session/{id}/synthetic` genutzt (`id`, `text`, `description`,
  `metadata`, `resume`); bei `resume=false` wird die Annahme nur
  validiert und sofort zurückgekehrt, bei `resume=true` pollt der
  Worker den Assistant-Turn wie bei einem Prompt. `metadata` mit
  Agent/Modell wird bei bestehenden Sessions und Rückantworten nie
  gesetzt.
  Auch die Session-ID beim Anlegen ist deterministisch aus Queue-ID
  und Queue-`CreatedAt` abgeleitet (`ses_` + 12 Hex für den
  invertierten Millisekunden-Zeitstempel + 14 Base62, wird als `id`
  mitgesendet). Der native Zeitstempel ist nötig, weil der
  OpenCode-Free-Tier-Gateway Session-IDs mit unplausiblem
  Zeitstempel-Präfix als `FreeUsageLimitError` ablehnt. Eine bereits
  vorhandene Session mit dieser ID gibt OpenCode unverändert zurück,
  ein unklarer Create-Ausgang wird `unknown` statt blind eine zweite
  Session zu erzeugen.
  Fertig ist ein Turn nur mit Idle-Marker nach unserer
  User-Nachricht und `outcome=succeeded`; `failed`/`interrupted`
  sind Fehler ohne erneuten Prompt-POST, jeder andere Outcome-Wert
  und ein Turn ohne Idle-Abschluss werden `unknown`, Teilantworten
  werden nie zurückgegeben. Fehlt unsere User-Nachricht in den
  neuesten 100 Nachrichten, lädt die Bridge begrenzt ältere Seiten
  über `cursor.next` nach (max. 10 Seiten pro Poll, ohne `order`);
  wird sie nicht gefunden, wird kein Ergebnis geraten, sondern bis
  zum Poll-Timeout gewartet und dann `unknown` gemeldet.
  Passwort nur über `OPENCODE_SERVER_PASSWORD`, nie in der URL.
  Ist `OPENCODE_URL` gesetzt, ist das Passwort Pflicht: fehlend/leer
  verweigert den Start, und der Client sendet niemals ohne Basic Auth.
- **Logging/Fehler:** keine Secrets, keine Prompts, keine OpenCode-
  Antwort-Bodies in Logs oder Fehlermeldungen; generische Fehlertexte
  (durch Test mit Markern für Prompt/Antwort/Secrets abgesichert).
- **Queue-Volume:** Kein beliebiger Host-Dateisystemzugriff über die
  HTTP-API – keine Route liest/schreibt Host-Pfade. Die Bridge selbst
  braucht aber Dateizugriff auf ihr dediziertes Queue-Volume `/data`
  (Queue-Datei `0600`). Das Image enthält `/data` mit `0700` und
  Eigentümer `65534:65534`; ein frisches benanntes Docker-Volume
  übernimmt Eigentum/Rechte beim ersten Start, sodass der Non-Root-
  Prozess (UID 65534) die Queue anlegen kann – ohne root und ohne
  offene Rechte.
- **Netzwerk:** Bridge lauscht erzwungen nur auf Loopback. Produktion
  fest `127.0.0.1:8787`; einzige Ausnahme ist der isolierte Docker-
  Integrationstest auf einem dynamischen Loopback-Port 20000–29999,
  damit er niemals mit der produktiven Bridge kollidiert (anderer
  Host/Port = Startverweigerung). Container: `scratch`-Image ohne
  Shell, Non-Root (65534), read-only Root-FS, alle Capabilities entfernt,
  `no-new-privileges`, nur das Queue-Volume `/data` gemountet. Compose
  nutzt Host-Netzwerk, damit Loopback 8787/4096 auf dem Host gilt; kein
  Port-Publishing ins LAN.

### Tailscale Serve (externer Port: 443)

```sh
tailscale serve --bg --https=443 8787
tailscale serve status
```

`--bg` schreibt die Freigabe persistent (überlebt Neustart). Die `8787`
ist der **lokale** Ziel-Port (`http://127.0.0.1:8787`); nach außen, also
innerhalb des Tailnets, ist die Bridge unter
`https://<maschine>.<tailnet>.ts.net` auf **Port 443** (HTTPS-Standard,
kein Port-Suffix in der URL) erreichbar. Voraussetzung: MagicDNS und
HTTPS-Zertifikate im Tailnet aktiviert, Tailnet-Policy erlaubt dem
Claude-Gerät TCP 443 auf diese Maschine. **Niemals `tailscale funnel`** –
das wäre öffentlich. Deaktivieren: `tailscale serve --https=443 off`.

## Ehrliche Grenze: Prompt ≠ Sandbox

Die Rollentrennung verhindert zuverlässig, dass Muse über die Bridge
etwas anderes tut als Aufgaben senden und `to_orb` abholen – kein Shell-,
Datei- oder Verwaltungszugriff über die Bridge-API, keine fremden
Sessions, keine Richtungs-Umgehung. Was sie **nicht** verhindern kann:
Der Prompt selbst ist eine Anweisung an den OpenCode-Agenten. Wenn
OpenCode auf dem Host mit Shell-/Datei-Tools und weitreichenden Rechten
läuft, kann eine Aufgabe (gewollt oder per Prompt-Injection in
Aufgabentexten) OpenCode zu Aktionen außerhalb der Bridge veranlassen.
Die eigentliche Grenze muss deshalb in OpenCode selbst liegen:
Tool-/Permission-Konfiguration restriktiv (z. B. Bash/Edit nur im
Arbeitsverzeichnis oder ganz aus), eigener unprivilegierter User,
abgegrenztes Workspace, keine Secrets im OpenCode-Umfeld, die Muse
nicht sehen darf. Die Bridge ist die Tür mit zwei Schlüsseln – was
OpenCode im Raum darf, entscheidet seine eigene Konfiguration.

## Zuverlässigkeit

- **Persistente Queue** als append-only JSONL-Log mit `fsync` vor jeder
  Erfolgsantwort; Neustart stellt den Zustand per Replay wieder her.
  Nur eine abgerissene, nicht mit Newline abgeschlossene letzte Zeile
  (Absturz mitten im Schreiben) wird toleriert; eine fehlerhafte Zeile
  innerhalb des Logs ist ein klarer Startfehler (Zeilennummer, kein
  Inhalt), statt stillschweigend übersprungen zu werden.
- **Fail-closed-Persistenz:** In-Memory nur bei explizit leerem Pfad
  oder `:memory:`. Bei persistenten Pfaden führt jeder Schreib-,
  Partial-Write-, fsync-, Rename- oder Wiederöffnungsfehler (Queue
  und Nonce-Store) in einen dauerhaften Fehlerzustand: alle weiteren
  Schreib-/Nonce-Operationen schlagen fehl, keine Erfolgsantwort
  ohne gesicherte Persistenz, kein Weiterbetrieb ohne Replay-Schutz.
  Bereits bestätigte Daten bleiben im Log und sind nach Neustart da.
- **Zustellsemantik (keine blinden Prompt-Retries):** Nur idempotente
  GETs werden wiederholt, POSTs (Session/Prompt) nie. Eindeutig nicht
  zugestellt (Verbindungsaufbau fehlgeschlagen, HTTP 4xx außer 408)
  wird per Nack erneut versucht bzw. dead-lettered. Unbekanntes
  Ergebnis (Timeout/Verbindungsabbruch nach Senden, 408/5xx, verlorene
  oder kaputte Antwort) heißt: Prompt wurde evtl. bereits ausgeführt,
  Status `unknown`, **kein** automatischer Retry durch Client oder
  Worker, manuelle Klärung nötig. Vor jedem Prompt-POST wird der
  Zustand `sending` persistent geschrieben und fsync-gesichert; erst
  danach darf gesendet werden, Erfolg wird `delivered`, unklares
  Ergebnis `unknown`. Kann `delivered`/`unknown` wegen eines
  Persistenzfehlers nicht gespeichert werden oder stürzt die Bridge
  in `sending` ab, macht die Recovery beim Neustart daraus dauerhaft
  `unknown` – auch nach Lease-Ablauf wird nie erneut zugestellt, ganz
  ohne RAM-Guard. Schlägt schon das Persistieren von `sending` fehl,
  erfolgt kein POST. Claim mit Lease, Ack/Nack,
  Dead-Letter nach `BRIDGE_MAX_ATTEMPTS` eindeutigen Fehlversuchen.
- **Ressourcenbegrenzung:** `BRIDGE_MAX_QUEUE_ITEMS` zählt aktive
  (pending+claimed+sending) Items, `BRIDGE_MAX_STORED_QUEUE_ITEMS` (Standard
  20000) alle gespeicherten inkl. done/delivered/dead, und
  `BRIDGE_MAX_QUEUE_LOG_BYTES` (Standard 64 MiB) die Log-Dateigröße.
  An einer Grenze wird erst kompaktiert; entfernt werden dabei nur
  abgelaufene Einträge (`BRIDGE_DONE_RETENTION_DAYS`, Standard 7 Tage;
  `BRIDGE_DEAD_LETTER_RETENTION_DAYS`, Standard 30 Tage), pending/
  claimed nie. Reicht das nicht, wird die neue Nachricht mit 503
  abgelehnt – keine stillschweigende Löschung, keine verlorene
  Nachricht. Status-Events an der Log-Grenze lösen ebenfalls erst
  eine Kompaktierung der Historie aus.
- **Idempotenz:** `idempotency_key` pro Richtung genamespaced, verhindert
  Doppelzustellung und ID-Leaks zwischen den Richtungen.
- Worker stellt `to_opencode`-Prompts im Hintergrund zu; optional
  synchron mit `BRIDGE_OPENCODE_WAIT=1`. Tägliche Log-Kompaktierung.

## Start auf dem Debian-Host

1. OpenCode nur lokal starten (Passwort setzen):
   ```sh
   OPENCODE_SERVER_PASSWORD='...' opencode serve --hostname 127.0.0.1 --port 4096
   ```
2. `.env.example` nach `.env` kopieren (`chmod 600 .env`), **drei**
   verschiedene Secrets erzeugen (HMAC je `openssl rand -hex 32`, Bearer
   `openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'`) und eintragen:
   `BRIDGE_MUSE_HMAC_SECRET`, `BRIDGE_OPENCODE_HMAC_SECRET`,
   `BRIDGE_MUSE_BEARER_TOKEN` (letzteres zusätzlich in Muses Secure Vault,
   nie im Chat).
3. `docker compose up -d --build`
4. Tailscale Serve wie oben (`--https=443`, Ziel 8787), **kein Funnel**.

Ohne Docker: `go build -o bridge . && ./bridge serve` (Go ≥ 1.24),
`BRIDGE_DB` dann auf einen lokalen Pfad setzen.

## Benutzen (CLI im selben Binary)

```sh
# Muse-Seite (nur Muse-Secret):
export BRIDGE_MUSE_HMAC_SECRET='...'
./bridge send-opencode "Baue Feature X und melde dich"
./bridge poll            # nächste to_orb-Nachricht claimen (nur to_orb)
./bridge ack <id>
# OpenCode-Seite (nur OpenCode-Secret):
export BRIDGE_OPENCODE_HMAC_SECRET='...'
./bridge send-orb "Build fertig, PR #12 offen"
# Nur lokal auf dem Host (Verwaltung, kein HTTP):
./bridge compact
```

`BRIDGE_URL` Standard `http://127.0.0.1:8787`, von der Muse-Seite die
Tailscale-Serve-URL `https://<maschine>.<tailnet>.ts.net` (Port 443).

## OpenCode-Plugin: OpenCode → Muse

Die Gegenrichtung (OpenCode beauftragt Muse und bekommt die Antwort als
synthetische Hintergrundmeldung in derselben Session bzw. synchron über
das `muse_run`-Transport-Tool) läuft als OpenCode-V2-Plugin **im
OpenCode-Prozess**, nicht im Bridge-Container. Das Bridge-Image bleibt
reines Go/scratch; das Plugin wird vom laufenden `opencode serve` aus dem
Workspace geladen.

Dateien im Repo:

- `opencode/plugins/orb-muse/index.ts` – V2-Plugin-Einstieg
  (`Plugin.define`, id `orb-muse`).
- `opencode/plugins/orb-muse/setup.ts` – Registrierung des Tools
  `muse_delegate`, des synchronen Tools `muse_run` und des explizit
  nutzbaren Subagenten `muse-developer` (Modus `subagent`, ohne
  automatische Fallback-Rolle); getrennt testbar mit gemocktem
  OpenCode-Kontext (`index.test.mjs`).
- `opencode/plugins/orb-muse/bridge.ts` – HMAC-v2-Signierung, Aufruf
  von `POST /webhook/opencode` und Korrelation der synthetischen
  `session.inbox.enqueued`-Antwort für `muse_run`.
- `opencode/AGENTS.md.example` – optionale Kurzregel für den Workspace.

Installation auf dem Debian-Host:

1. Plugin ins OpenCode-Workspace kopieren (nicht in den Bridge-Container):
   ```sh
   install -d /srv/opencode/workspace/.opencode/plugins
   cp -r opencode/plugins/orb-muse /srv/opencode/workspace/.opencode/plugins/
   ```
2. Secret der OpenCode-Rolle bereitstellen. Empfohlen ist eine
   Secret-Datei (Modus 0600, für den OpenCode-Service-User lesbar),
   damit das Secret nicht in `opencode.json` oder Workspace-Dateien
   steht (`opencode:opencode` durch den tatsächlichen Service-User
   ersetzen):
   ```sh
   install -d -m 0755 /etc/orb
   install -m 0600 -o opencode -g opencode /dev/null /etc/orb/opencode-hmac-secret
   # Wert von BRIDGE_OPENCODE_HMAC_SECRET aus .env in die Datei schreiben
   ```
   Der OpenCode-Service-User braucht zusätzlich:
   ```sh
   ORB_BRIDGE_URL=http://127.0.0.1:8787
   ORB_OPENCODE_SECRET_FILE=/etc/orb/opencode-hmac-secret
   ```
   Alternativ `ORB_OPENCODE_HMAC_SECRET` (oder das alte
   `BRIDGE_OPENCODE_HMAC_SECRET`) in der OpenCode-Umgebung setzen.
   Plugin-Optionen `bridgeURL`, `secretFile`, `secretEnv` gehen auch
   über einen `plugins`-Eintrag in `opencode.json(c)`; dann den
   Plugin-Pfad direkt konfigurieren statt zusätzlich im Workspace zu
   kopieren, zum Beispiel:
   ```jsonc
   {
     "plugins": [
       {
         "package": "/srv/opencode/workspace/.opencode/plugins/orb-muse",
         "options": {
           "bridgeURL": "http://127.0.0.1:8787",
           "secretFile": "/etc/orb/opencode-hmac-secret"
         }
       }
     ]
   }
   ```
3. Delegationsregeln in `/srv/opencode/workspace/AGENTS.md` übernehmen;
   Vorlage: `opencode/AGENTS.md.example`. Falls der Orchestrator
   `subagent` per Blanket-Deny (`resource: "*"`) sperrt, dort
   zusätzlich `muse-developer` als erlaubten Subagenten eintragen –
   die bestehenden Spezialisten und Modell-Fallback-Ketten bleiben
   unverändert. `muse-developer` wird vom Plugin registriert; keine
   lokale Agent-Datei nötig. Beispiel für einen Eintrag in der
   Server-Konfiguration (nicht in der lokalen Config):
   ```jsonc
   { "action": "subagent", "resource": "muse-developer", "effect": "allow" }
   ```
   Der Eintrag muss nach einem Blanket-Deny (`resource: "*"`) stehen;
   die Regeln gelten last-match-wins.
4. OpenCode lädt lokale Plugins automatisch (notfalls `/reload`). Test:
   - `muse_delegate` aus der Hauptkonversation reiht eine Aufgabe ein;
     die Bridge zeigt `kind=result` mit `session_id`, Muses Antwort
     erscheint als synthetische `<background-result kind="muse">`-Meldung
     in derselben Session (kein User-Prompt).
   - `muse_run` (bzw. expliziter `muse-developer`-Subagent) liefert
     Muses Antwort synchron zurück und räumt die Transport-Session
     danach wieder auf.
5. Nur `muse_delegate` aus der Hauptkonversation delegieren, nicht aus
   einem Subagent: `context.sessionID` wäre sonst die Child-Session und
   die Antwort käme nicht in der Session des Nutzers an. `muse_run` ist
   für den expliziten `muse-developer`-Workflow gedacht.

`muse_delegate` reiht nur ein und kehrt sofort zurück; es wartet/pollt
nicht. Die Antwort kommt über den `reply_to`-Pfad der Bridge als
synthetische Nachricht mit `resume=true` in dieselbe Session, ohne
Modell/Agent zu überschreiben. Die Idempotenz-ID wird deterministisch aus
Session-, Message- und Call-ID gebildet, sodass ein Retry desselben
Tool-Aufrufs keine zweite Muse-Aufgabe erzeugt.

`muse_run` ist der synchrone Patch-Mode-Transport: Es legt eine
temporäre Transport-Session mit deterministischer ID (aus aufrufender
Session, Message- und Call-ID) an, abonniert `session.inbox.enqueued` vor
dem Queueing, delegiert mit `reply_resume=false` (synthetische Inbox-
Zustellung ohne Agent-Turn und ohne `opencode_result`-Feedback), wartet
auf die per Session, `source:"orb-muse"` und Queue-ID korrelierte Antwort
und entfernt die Transport-Session anschließend wieder. Muse erhält
keinen Workspace-Zugriff; OpenCode liefert den relevanten Kontext, wendet
Patches/small-File-Inhalte an, testet und prüft selbst.

**Transport-Session-ID (`ses_muse_` + 32 Hex): Beleglage und offene
Punkte.** Die ID ist deterministisch aus aufrufender Session, Message-
und Call-ID abgeleitet (SHA-256, `transportSessionID` in `bridge.ts`),
damit ein Retry desselben Tool-Aufrufs dieselbe Transport-Session und
denselben Idempotenz-Schlüssel nutzt. Aus diesem Repository belegbar:
Die Bridge selbst akzeptiert das Format (ihre Session-ID-Prüfung ist
`^[A-Za-z0-9_-]{1,128}$`, `server.go`), und die V2-API gibt laut
Code-Kommentar in `opencode.go` eine bereits vorhandene Session mit
caller-supplied `id` unverändert zurück. **Nicht** belegt und
ausdrücklich **nicht** gegen eine laufende OpenCode-2.7.0-Installation
live verifiziert: ob `ctx.session.create` in 2.7.0 eine ID außerhalb
des nativen Formats (`ses_` + 12 Hex Zeitstempel + 14 Base62, siehe
`sessionIDForQueue`) akzeptiert. Für die Transport-Session läuft kein
Modell-Turn (nur synthetische Inbox-Zustellung mit `resume=false`),
sodass die Gateway-Zeitstempelprüfung für Modell-Calls hier nicht
greifen sollte; auch das ist eine Annahme, kein Live-Nachweis. Vor dem
produktiven Einsatz ist einmal auf dem Host zu prüfen, ob OpenCode
2.7.0 die `ses_muse_`-ID annimmt; falls nicht, muss die Ableitung auf
das native Format umgestellt werden. Der Watcher-Teardown ist
begrenzt (`close()` wartet höchstens 2 s, auch wenn der Event-Stream
das Abort-Signal ignoriert), damit Cleanup und Tool-Call nie hängen.

**Explizit-only und GitHub:** Muse wird für Coding, Review, Planung,
Patches oder kleine Dateien nur genutzt, wenn der Nutzer Muse ausdrücklich
angefragt; niemals als automatischer Fallback oder als OpenCode-Modell/
Provider. Muse-GitHub-Zugriffe brauchen manuelle Bestätigung und sind
für Automatisierung ungeeignet: keine Pushes, Commits oder PRs über
Muse.

**Sicherheitsgrenze:** OpenCode `shell` erbt `process.env`; wer das
Secret in die OpenCode-Umgebung legt oder für denselben Unix-User
lesbar ablegt, kann es mit Shell-Rechten lesen. Das Plugin verhindert
Prompt-/Config-Leaks, ist aber keine OS-Isolation. Für strikte Trennung
muss ein separater Signer/MCP-Prozess unter anderem User das Secret
halten.

## HTTP-API

Alle Endpunkte außer `/health` brauchen Auth der jeweiligen Rolle:
HMAC (drei Signatur-Header) oder – nur Muse-Routen – Bearer plus
`X-Timestamp`/`X-Nonce`. Antworten sind JSON.

| Methode | Pfad | Rolle | Zweck |
|---|---|---|---|
| GET | `/health` | – | Lebenszeichen |
| POST | `/webhook/orb` | Muse | `{"kind":"prompt","prompt":"...","session_id":"?","reply_to":"?","idempotency_key":"?"}` → `202` (`reply_to` wird synthetisch zugestellt; `reply_resume` hier verboten) |
| POST | `/webhook/opencode` | OpenCode | `{"kind":"event"\|"result","text":"...","session_id":"bei result Pflicht","idempotency_key":"?","reply_resume":false}` → `202` (`reply_resume` nur bei `kind=result`) |
| POST | `/queue/claim` | Muse | `{"direction":"to_orb","lease_seconds":300}` → älteste Nachricht oder `{"item":null}` |
| POST | `/queue/ack` | Muse | `{"id":"..."}` nur `to_orb` |
| POST | `/queue/nack` | Muse | `{"id":"...","error":"..."}` nur `to_orb` |

## Tests

```sh
go test ./... -count=1
go test ./... -race
go vet ./...
make docker-test   # echter Docker-Test mit frischem Volume
node --test opencode/plugins/orb-muse/bridge.test.mjs opencode/plugins/orb-muse/index.test.mjs  # Plugin-HMAC/Retry/Watcher + Setup-Integration (Mocks)
```

Einschränkung der Setup-Testabdeckung: `index.test.mjs` prüft
`setupOrbMuse()` mit gemocktem OpenCode-Kontext (Agent-/Tool-Registrierung,
Session-Erstellung, Cleanup, Fehlerpfade), nicht den eigentlichen
`Plugin.define`-Einstiegspunkt in `index.ts`, weil `@opencode/plugin` und
`effect` hier nicht installiert sind. Ein statischer Test verifiziert
zusätzlich die Verdrahtung in `index.ts` (`Plugin.define`, id `orb-muse`,
`setupOrbMuse(ctx, Schema)`); das Laden des Plugins in OpenCode 2.7.0 selbst
bleibt auf dem Host zu verifizieren.

Der Docker-Integrationstest (`scripts/docker-integration-test.sh`)
baut das Image, startet die Bridge mit komplett frischem benanntem
Volume (UID 65534, read-only, `cap_drop: ALL`), sendet signiert ein
Ergebnis, startet den Container neu und liest die Nachricht per Claim
wieder aus – Queue-Datei erstellen, beschreiben und nach Neustart
lesen, ohne root und ohne offene Dateirechte. Er verwendet niemals
den produktiven Port 8787, sondern einen dynamisch ermittelten freien
Loopback-Port aus 20000–29999 (`BRIDGE_PORT` am Testcontainer, alle
Requests/Healthchecks nur auf diese Adresse). Der Healthcheck
verifiziert Label, Running-Status, `BRIDGE_PORT`-Env und einen
`docker exec`-Healthcheck im Testcontainer selbst, damit ein bereits
laufender produktiver Dienst den Test nicht bestehen lassen kann.
Cleanup entfernt nur eigene, per Label verifizierte Testcontainer und
Testvolumes; die Produktion wird weder gestoppt noch verändert.

Abgedeckt u. a.: Queue-Gesamt-/Log-Grenzen und Retention/Kompaktierung
ohne Datenverlust, OpenCode-Response-Bodies nie in Fehlern und
Session-ID-Validierung, Nonce-Replay über Neustart (Unit + HTTP),
Rollen-Happy-Paths, Muse kann `to_opencode` nicht
claimen/ack/nacken und keine OpenCode-Ereignisse fälschen, OpenCode kann
keine Aufgaben einreichen und nichts claimen, falsche Secrets, alte
Timestamps, Replay/Cross-Route/Legacy-Signaturen, ungültige Richtungen/
Parameter/Felder, Config-Zwang (getrennte Secrets, Loopback, Produktion 8787 bzw. Test 20000–29999, OpenCode 4096),
Queue-Persistenz/Replay, Claim-Lease, Dead-Letter, Idempotenz,
Worker-Zustellung + Ergebnis-Feedback, synthetische Orchestrator-Antworten
(Wrapper/Metadaten/deterministische ID, `reply_resume=false` ohne Turn und
Feedback, Polling bei `resume=true`), Rate-/Body-Limits, Fuzz-Seeds,
Doppel-JSON-Ablehnung (zweiter Decode muss `io.EOF` liefern),
Log-Sauberkeit (keine Prompts/Antworten/Secrets).

## Konfiguration (Env)

Siehe `.env.example`. Pflicht: `BRIDGE_MUSE_HMAC_SECRET`,
`BRIDGE_OPENCODE_HMAC_SECRET` (verschieden, je ≥32 Zeichen) und
`BRIDGE_MUSE_BEARER_TOKEN` (≥43 Zeichen Base64url/Hex, verschieden von
beiden HMAC-Secrets und `OPENCODE_SERVER_PASSWORD`, fehlt/ungültig =
Startverweigerung). Optional:
`BRIDGE_HOST` (nur Loopback), `BRIDGE_PORT` (Produktion fest 8787;
20000–29999 nur isolierter Integrationstest), `BRIDGE_DB`,
`OPENCODE_URL` (nur `http://127.0.0.1:4096` oder leer; wenn gesetzt,
`OPENCODE_SERVER_PASSWORD` Pflicht), `OPENCODE_SERVER_USERNAME`,
`BRIDGE_MAX_BODY_BYTES` (≤256 KiB), `BRIDGE_MAX_QUEUE_ITEMS` (aktiv),
`BRIDGE_MAX_STORED_QUEUE_ITEMS` (gesamt, Standard 20000),
`BRIDGE_MAX_QUEUE_LOG_BYTES` (Standard 64 MiB),
`BRIDGE_DONE_RETENTION_DAYS` (7), `BRIDGE_DEAD_LETTER_RETENTION_DAYS`
(30), `BRIDGE_NONCE_DB` (Standard: `BRIDGE_DB` + `.nonces.jsonl`),
`BRIDGE_MAX_ATTEMPTS`, `BRIDGE_RATE_PER_MINUTE`, `BRIDGE_OPENCODE_WAIT=1`.
Das alte gemeinsame `BRIDGE_HMAC_SECRET` wird nicht mehr gelesen.
