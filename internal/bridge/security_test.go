package bridge

// Rollentrennung Muse vs. OpenCode: Jede Rolle darf nur ihre eigenen
// Routen/Richtungen. Diese Tests sind die Sicherheits-Spezifikation.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func mustCode(t *testing.T, got, want int, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: HTTP %d, erwartet %d", what, got, want)
	}
}

// Muse kann Aufgaben senden, OpenCode Ergebnisse, Muse holt ab und ackt/nackt.
func TestRoleHappyPaths(t *testing.T) {
	ts, q, claude := newTestServer(t, testConfig(), nil)
	oc := ocClient(ts)
	ctx := context.Background()

	code, _, err := claude.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "Aufgabe"})
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, code, http.StatusAccepted, "Muse Aufgabe senden")

	code, _, err = oc.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Ergebnis", "session_id": "ses-security-test"})
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, code, http.StatusAccepted, "OpenCode Ergebnis senden")

	code, raw, err := claude.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToOrb})
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, code, http.StatusOK, "Muse claim to_orb")
	var claim struct {
		Item *Item `json:"item"`
	}
	if err := json.Unmarshal(raw, &claim); err != nil || claim.Item == nil {
		t.Fatalf("claim-Antwort: %v %s", err, raw)
	}
	// Nack stellt zurueck, erneuter Claim + Ack erledigt.
	code, _, _ = claude.Do(ctx, http.MethodPost, "/queue/nack",
		map[string]any{"id": claim.Item.ID, "error": "spaeter"})
	mustCode(t, code, http.StatusOK, "Muse nack to_orb")
	code, _, _ = claude.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToOrb})
	mustCode(t, code, http.StatusOK, "Muse re-claim to_orb")
	code, _, _ = claude.Do(ctx, http.MethodPost, "/queue/ack",
		map[string]any{"id": claim.Item.ID})
	mustCode(t, code, http.StatusOK, "Muse ack to_orb")
	if got := q.List(DirToOrb, StatusPending, 10); len(got) != 0 {
		t.Fatalf("to_orb nicht leer: %+v", got)
	}
}

// Muse kann to_opencode weder claimen noch ack/nacken, und keine
// OpenCode-Ereignisse faelschen.
func TestClaudeCannotTouchToOpenCodeOrForgeEvents(t *testing.T) {
	ts, q, claude := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	code, raw, _ := claude.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "geheim"})
	mustCode(t, code, http.StatusAccepted, "Aufgabe anlegen")
	var queued struct {
		Queued string `json:"queued"`
	}
	if err := json.Unmarshal(raw, &queued); err != nil || queued.Queued == "" {
		t.Fatalf("queued-ID fehlt: %s", raw)
	}

	code, _, _ = claude.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToOpenCode})
	mustCode(t, code, http.StatusForbidden, "Muse claim to_opencode")

	code, _, _ = claude.Do(ctx, http.MethodPost, "/queue/ack",
		map[string]any{"id": queued.Queued})
	mustCode(t, code, http.StatusForbidden, "Muse ack to_opencode-ID")

	code, _, _ = claude.Do(ctx, http.MethodPost, "/queue/nack",
		map[string]any{"id": queued.Queued, "error": "x"})
	mustCode(t, code, http.StatusForbidden, "Muse nack to_opencode-ID")

	// Nachricht unveraendert pending.
	it, err := q.Get(queued.Queued)
	if err != nil || it.Status != StatusPending || it.Attempts != 0 {
		t.Fatalf("to_opencode wurde manipuliert: %+v err=%v", it, err)
	}

	// Ereignis faelschen: Muse-Secret auf OpenCode-Route -> 403.
	code, _, _ = claude.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "gefaelscht"})
	mustCode(t, code, http.StatusForbidden, "Muse faelscht OpenCode-Ereignis")
	if got := q.List(DirToOrb, StatusPending, 10); len(got) != 0 {
		t.Fatalf("gefaelschtes Ereignis in Queue: %+v", got)
	}
	_ = ts
}

// OpenCode kann keine Aufgaben im Namen von Muse einreichen und nichts
// claimen/bestaetigen.
func TestOpenCodeCannotSubmitTasksOrClaim(t *testing.T) {
	ts, q, _ := newTestServer(t, testConfig(), nil)
	oc := ocClient(ts)
	ctx := context.Background()

	code, _, _ := oc.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "im Namen von Muse"})
	mustCode(t, code, http.StatusForbidden, "OpenCode Aufgabe einreichen")
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 0 {
		t.Fatalf("OpenCode-Aufgabe in Queue: %+v", got)
	}
	for _, path := range []string{"/queue/claim", "/queue/ack", "/queue/nack"} {
		body := map[string]any{"direction": DirToOrb, "id": "x"}
		code, _, _ = oc.Do(ctx, http.MethodPost, path, body)
		mustCode(t, code, http.StatusForbidden, "OpenCode "+path)
	}
}

// Falsche Secrets, alte Timestamps und wiederverwendete Nonces.
func TestWrongSecretStaleAndReplayOverHTTP(t *testing.T) {
	ts, _, _ := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	bad := NewClient(ts.URL, "komplett-falsches-secret-mit-32-zeichen!")
	code, _, _ := bad.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "x"})
	mustCode(t, code, http.StatusUnauthorized, "falsches Secret")

	// Manuell signierter Request: einmal ok, Replay abgelehnt,
	// alter Timestamp abgelehnt, Signatur fuer andere Route abgelehnt.
	body := []byte(`{"kind":"prompt","prompt":"x"}`)
	send := func(tsUnix int64, nonce, target, sig string) int {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+target, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderTimestamp, strconv.FormatInt(tsUnix, 10))
		req.Header.Set(HeaderNonce, nonce)
		req.Header.Set(HeaderSignature, sig)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	now := time.Now().Unix()
	sig := SignRequest(testSecret, "POST", "/webhook/orb", now, "nonce-http-replay-1", body)
	mustCode(t, send(now, "nonce-http-replay-1", "/webhook/orb", sig), http.StatusAccepted, "erster Request")
	mustCode(t, send(now, "nonce-http-replay-1", "/webhook/orb", sig), http.StatusUnauthorized, "Replay gleiche Nonce")

	old := time.Now().Add(-10 * time.Minute).Unix()
	sigOld := SignRequest(testSecret, "POST", "/webhook/orb", old, "nonce-http-alt-12345", body)
	mustCode(t, send(old, "nonce-http-alt-12345", "/webhook/orb", sigOld), http.StatusUnauthorized, "alter Timestamp")

	// Signatur fuer /webhook/orb auf /queue/claim einspielen -> 401
	// (Methode+Ziel sind mit-signiert).
	sigCross := SignRequest(testSecret, "POST", "/webhook/orb", now, "nonce-http-cross-123", body)
	mustCode(t, send(now, "nonce-http-cross-123", "/queue/claim", sigCross), http.StatusUnauthorized, "Cross-Route-Replay")

	// Altes Signaturschema ohne Methode/Ziel -> 401.
	sigLegacy := Sign(testSecret, now, "nonce-http-legacy-12", body)
	mustCode(t, send(now, "nonce-http-legacy-12", "/webhook/orb", sigLegacy), http.StatusUnauthorized, "Legacy-Signatur")
}

// Ungueltige Richtungen, Parameter, Felder und Query-Strings.
func TestInvalidDirectionsParamsAndPayloads(t *testing.T) {
	ts, _, claude := newTestServer(t, testConfig(), nil)
	oc := ocClient(ts)
	ctx := context.Background()

	for _, dir := range []string{"", "quatsch", "TO_ORB", "to_orb ", "../to_orb"} {
		code, _, _ := claude.Do(ctx, http.MethodPost, "/queue/claim",
			map[string]any{"direction": dir})
		mustCode(t, code, http.StatusBadRequest, "claim direction="+dir)
	}
	// Query-Parameter auf geschuetzter Route verboten.
	code, _, _ := claude.Do(ctx, http.MethodPost, "/queue/claim?direction=to_opencode",
		map[string]any{"direction": DirToOrb})
	mustCode(t, code, http.StatusBadRequest, "Query-Parameter")
	// Unbekannte Felder (Einschmuggeln) verboten.
	code, _, _ = claude.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "x", "tools": []string{"bash"}})
	mustCode(t, code, http.StatusBadRequest, "unbekanntes Feld tools")
	code, _, _ = claude.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToOrb, "admin": true})
	mustCode(t, code, http.StatusBadRequest, "unbekanntes Feld admin")
	// Falsche kinds / interne Kinds nicht faelschbar.
	code, _, _ = oc.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "opencode_result", "text": "x"})
	mustCode(t, code, http.StatusBadRequest, "kind opencode_result extern")
	code, _, _ = claude.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "event", "prompt": "x"})
	mustCode(t, code, http.StatusBadRequest, "kind event auf orb-Route")
	// Fremde Session-ID verboten.
	code, _, _ = claude.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "x", "session_id": "fremde-session"})
	mustCode(t, code, http.StatusForbidden, "fremde session_id")
	// Lease ausserhalb der Grenzen.
	code, _, _ = claude.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToOrb, "lease_seconds": 99999})
	mustCode(t, code, http.StatusBadRequest, "lease zu gross")
}

// Config: getrennte Secrets Pflicht, OpenCode nur Loopback:4096,
// Bridge nur Loopback; Produktion 8787, Integrationstest 20000-29999.
func TestConfigRoleSecretsAndLoopbackOnly(t *testing.T) {
	base := func() *Config {
		return &Config{Host: "127.0.0.1", Port: 8787, ClaudeSecret: testSecret,
			OpenCodeSecret: testOpenCodeSecret, MuseBearerToken: testMuseBearerToken, MaxBodyBytes: 1024,
			MaxQueueItems: 100, MaxAttempts: 3, RatePerMinute: 120}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	c := base()
	c.OpenCodeSecret = c.ClaudeSecret
	if err := c.Validate(); err == nil {
		t.Fatal("identische Rollen-Secrets akzeptiert")
	}
	c = base()
	c.OpenCodeSecret = ""
	if err := c.Validate(); err == nil {
		t.Fatal("fehlendes OpenCode-Secret akzeptiert")
	}
	for _, u := range []string{
		"http://192.168.1.10:4096", "http://127.0.0.1:8080",
		"https://127.0.0.1:4096", "http://host.docker.internal:4096",
		"http://127.0.0.1:4096/admin", "http://127.0.0.1:4096?x=1",
	} {
		c = base()
		c.OpenCodeURL = u
		if err := c.Validate(); err == nil {
			t.Fatalf("OPENCODE_URL %q akzeptiert", u)
		}
	}
	c = base()
	c.OpenCodeURL = "http://127.0.0.1:4096"
	if err := c.Validate(); err == nil {
		t.Fatal("OPENCODE_URL ohne Passwort akzeptiert")
	}
	c.OpenCodePass = "test-passwort"
	if err := c.Validate(); err != nil {
		t.Fatalf("gueltige OPENCODE_URL mit Passwort abgelehnt: %v", err)
	}
	for _, port := range []int{4096, 9999, 19999, 30000, 0, -1} {
		c = base()
		c.Port = port
		if err := c.Validate(); err == nil {
			t.Fatalf("unzulässiger Bridge-Port %d akzeptiert", port)
		}
	}
	for _, port := range []int{20000, 23456, 29999} {
		c = base()
		c.Port = port
		if err := c.Validate(); err != nil {
			t.Fatalf("Integrationstest-Port %d abgelehnt: %v", port, err)
		}
	}
	c = base()
	c.Host = "0.0.0.0"
	if err := c.Validate(); err == nil {
		t.Fatal("0.0.0.0-Bind akzeptiert")
	}
}

// Zwei aufeinanderfolgende JSON-Objekte im selben Request werden
// abgelehnt (zweiter Decode muss io.EOF liefern, nicht dec.More()).
func TestTwoJSONObjectsRejected(t *testing.T) {
	ts, q, claude := newTestServer(t, testConfig(), nil)
	_ = claude
	for i, body := range []string{
		`{"kind":"prompt","prompt":"eins"}{"kind":"prompt","prompt":"zwei"}`,
		`{"kind":"prompt","prompt":"eins"} {"x":1}`,
		`{"kind":"prompt","prompt":"eins"} trailing`,
		`{"kind":"prompt","prompt":"eins"}123`,
	} {
		now := time.Now().Unix()
		nonce := "nonce-double-json-" + strconv.Itoa(i) + "-abcdefghij"
		sig := SignRequest(testSecret, "POST", "/webhook/orb", now, nonce, []byte(body))
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhook/orb", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderTimestamp, strconv.FormatInt(now, 10))
		req.Header.Set(HeaderNonce, nonce)
		req.Header.Set(HeaderSignature, sig)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		mustCode(t, resp.StatusCode, http.StatusBadRequest, "zwei JSON-Objekte: "+body)
	}
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 0 {
		t.Fatalf("abgelehnte Doppel-JSON trotzdem gequeued: %+v", got)
	}
	// Direkt auf decodeStrict-Ebene, inkl. gueltigem Einzelobjekt.
	var p payload
	if err := decodeStrict([]byte(`{"kind":"prompt","prompt":"x"}`), &p); err != nil {
		t.Fatalf("gueltiges Einzelobjekt abgelehnt: %v", err)
	}
	if err := decodeStrict([]byte(`{"kind":"prompt"}{"kind":"prompt"}`), &p); err == nil {
		t.Fatal("decodeStrict akzeptiert zwei Objekte")
	}
}

// Logs enthalten weder Prompts, Antworten/Texte noch Secrets.
func TestLogsContainNoPromptsAnswersOrSecrets(t *testing.T) {
	cfg := testConfig()
	q, err := NewQueue(":memory:", cfg.MaxQueueItems)
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	srv := NewServer(cfg, q, nil, slog.New(slog.NewTextHandler(&buf, nil)))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	claude := NewClient(ts.URL, testSecret)
	oc := ocClient(ts)
	ctx := context.Background()
	const promptMark = "PROMPT-MARKER-GEHEIM-12345"
	const answerMark = "ANTWORT-MARKER-GEHEIM-67890"
	if code, _, _ := claude.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": promptMark}); code != http.StatusAccepted {
		t.Fatalf("Aufgabe: HTTP %d", code)
	}
	if code, _, _ := oc.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": answerMark, "session_id": "ses-security-test"}); code != http.StatusAccepted {
		t.Fatalf("Ergebnis: HTTP %d", code)
	}
	// Auch Fehlerpfade loggen: falsche Rolle + falsches Secret.
	claude.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": answerMark, "session_id": "ses-security-test"})
	bad := NewClient(ts.URL, "falsches-secret-mit-32-zeichen-laenge!")
	bad.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": promptMark})
	logs := buf.String()
	for _, forbidden := range []string{promptMark, answerMark, testSecret, testOpenCodeSecret} {
		if strings.Contains(logs, forbidden) {
			t.Fatalf("Log enthaelt verbotenen Inhalt %q:\n%s", forbidden, logs)
		}
	}
}
