package bridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var testCreatedAt = time.Date(2026, 12, 30, 15, 13, 30, 0, time.UTC)

func sessionIDMillis(t *testing.T, id string) int64 {
	t.Helper()
	if len(id) != 30 || !strings.HasPrefix(id, "ses_") {
		t.Fatalf("Session-ID-Format falsch: %s", id)
	}
	prefix, err := strconv.ParseUint(id[4:16], 16, 64)
	if err != nil {
		t.Fatalf("Session-ID-Prefix kein Hex (%s): %v", id, err)
	}
	return int64((^prefix & 0xffffffffffff) >> 12)
}

// v2Mock: Session + Prompt-Annahme + Nachrichtenliste mit fertigem Turn.
func v2Mock(t *testing.T, sessionID, answer string) (*httptest.Server, *string, *string, *string) {
	t.Helper()
	var authHeader, sessionBody, promptBody, promptPath string
	var lastMsgID atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		sessionBody = string(raw)
		var sb struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &sb)
		_ = sessionID
		w.Write([]byte(`{"data":{"id":"` + sb.ID + `"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		promptPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		promptBody = string(raw)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastMsgID.Store(b.ID)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `","type":"user"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		id, _ := lastMsgID.Load().(string)
		// desc: idle, assistant, user
		w.Write([]byte(`{"data":[{"id":"idle-1","type":"idle","outcome":"succeeded"},` +
			`{"id":"asst-1","type":"assistant","content":[{"type":"text","text":"` + answer + `"}]},` +
			`{"id":"` + id + `","type":"user"}],"cursor":{}}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	_ = promptPath
	return ts, &authHeader, &sessionBody, &promptBody
}

func TestOpenCodeV2PromptCreatesSessionAndAuth(t *testing.T) {
	ts, auth, sessionBody, promptBody := v2Mock(t, "sess-9", "MUSE_BEARER_AUTH_OK")
	c := NewOpenCodeClient(ts.URL, "opencode", "geheim")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "Hallo", "", "queue-123", testCreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != sessionIDForQueue("queue-123", testCreatedAt) || res.Text != "MUSE_BEARER_AUTH_OK" {
		t.Fatalf("Session/Text falsch: %+v", res)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:geheim"))
	if *auth != want {
		t.Fatalf("Basic-Auth falsch: %q", *auth)
	}
	if !strings.Contains(*sessionBody, `"/srv/opencode/workspace"`) || !strings.Contains(*sessionBody, `"location"`) {
		t.Fatalf("Session-Body ohne Workspace-Location: %s", *sessionBody)
	}
	var sbody map[string]any
	if json.Unmarshal([]byte(*sessionBody), &sbody) != nil || sbody["id"] != sessionIDForQueue("queue-123", testCreatedAt) {
		t.Fatalf("Session-ID nicht deterministisch aus Queue-ID: %s", *sessionBody)
	}
	if sbody["agent"] != "build" {
		t.Fatalf("Agent muss beim Session-Create gesetzt werden: %s", *sessionBody)
	}
	model, ok := sbody["model"].(map[string]any)
	if !ok || model["providerID"] != "opencode" || model["id"] != "muse-ember-1.1-free" {
		t.Fatalf("Modell muss beim Session-Create mit API-konformen Feldern gesetzt werden: %s", *sessionBody)
	}
	var pb map[string]any
	if json.Unmarshal([]byte(*promptBody), &pb) != nil || pb["text"] != "Hallo" {
		t.Fatalf("Prompt-Body falsch: %s", *promptBody)
	}
	if _, exists := pb["metadata"]; exists {
		t.Fatalf("Prompt darf Agent/Modell nicht als metadata uebergeben: %s", *promptBody)
	}
	if pb["id"] != promptMessageID("queue-123") {
		t.Fatalf("Idempotenz-ID nicht deterministisch aus Queue-ID: %v", pb["id"])
	}
}

func TestOpenCodeV2PromptExistingSession(t *testing.T) {
	var sessionCreated atomic.Bool
	var lastMsgID atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		sessionCreated.Store(true)
		w.Write([]byte(`{"data":{"id":"neu"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "bestehend" {
			t.Errorf("falsche Session: %s", r.PathValue("id"))
		}
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastMsgID.Store(b.ID)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		id, _ := lastMsgID.Load().(string)
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"ok"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "weiter", "bestehend", "q1", testCreatedAt)
	if err != nil || res.Text != "ok" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if sessionCreated.Load() {
		t.Fatal("unnötig neue Session angelegt")
	}
}

// Annahme ist nicht die Antwort: ohne idle-Marker wird weiter
// gepollt, erst der fertige Turn wird zurückgegeben.
func TestOpenCodeV2WaitsForIdleNotAcceptance(t *testing.T) {
	var polls atomic.Int32
	var lastMsgID atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastMsgID.Store(b.ID)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `","type":"user"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		id, _ := lastMsgID.Load().(string)
		if polls.Add(1) < 3 {
			// Agent läuft noch: nur User-Nachricht, kein idle.
			w.Write([]byte(`{"data":[{"id":"` + id + `","type":"user"}]}`))
			return
		}
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},{"id":"a1","type":"assistant","content":[{"type":"reasoning","text":"denk"},{"type":"text","text":"fertig"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q2", testCreatedAt)
	if err != nil || res.Text != "fertig" || polls.Load() < 3 {
		t.Fatalf("res=%+v err=%v polls=%d", res, err, polls.Load())
	}
}

// Kein idle bis Timeout: DeliveryUnknown, Prompt genau einmal gesendet.
func TestOpenCodeV2PollTimeoutUnknownNoResend(t *testing.T) {
	var promptCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		promptCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	c.PollTimeout = 20 * time.Millisecond
	_, err := c.Prompt(context.Background(), "hi", "sess-1", "q3", testCreatedAt)
	if !IsDeliveryUnknown(err) || promptCalls.Load() != 1 {
		t.Fatalf("err=%v calls=%d", err, promptCalls.Load())
	}
}

// Ungültige Annahme-Antwort (kein data-Envelope): unbekannt, kein Retry.
func TestOpenCodeV2InvalidAcceptanceUnknown(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"kein":"envelope"}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	_, err := c.Prompt(context.Background(), "hi", "sess-1", "q4", testCreatedAt)
	if !IsDeliveryUnknown(err) || calls.Load() != 1 {
		t.Fatalf("err=%v calls=%d", err, calls.Load())
	}
}

func TestOpenCodeRetriesOn5xxNotOn4xx(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte("bootet noch"))
			return
		}
		w.Write([]byte(`{"healthy":true}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.BackoffBase = time.Millisecond
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatalf("Health nach Retries: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("erwartet 3 Versuche, bekam %d", calls.Load())
	}

	var calls4xx atomic.Int32
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls4xx.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte("falsches Passwort"))
	}))
	defer ts2.Close()
	c2 := NewOpenCodeClient(ts2.URL, "opencode", "falsch")
	c2.BackoffBase = time.Millisecond
	_, err := c2.Health(context.Background())
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 401 {
		t.Fatalf("erwartet HTTPError 401, bekam %v", err)
	}
	if calls4xx.Load() != 1 {
		t.Fatalf("4xx darf nicht wiederholt werden, Versuche: %d", calls4xx.Load())
	}
}

// Client spricht niemals ohne Basic Auth: ohne Passwort geht gar
// kein Request raus.
func TestOpenCodeClientRefusesWithoutPassword(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"healthy":true}`))
	}))
	defer ts.Close()
	for _, pass := range []string{"", "   "} {
		c := NewOpenCodeClient(ts.URL, "opencode", pass)
		c.MaxRetries = 0
		if _, err := c.Health(context.Background()); err == nil {
			t.Fatalf("Health ohne Passwort (%q) akzeptiert", pass)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("Request ohne Passwort gesendet: %d Aufrufe", calls.Load())
	}
}

func TestOpenCodeEmptyPromptRejected(t *testing.T) {
	c := NewOpenCodeClient("http://127.0.0.1:1", "opencode", "test-passwort")
	if _, err := c.Prompt(context.Background(), "   ", "", "test-queue-id", testCreatedAt); err == nil {
		t.Fatal("leerer Prompt akzeptiert")
	}
}

func TestOpenCodeSessionWithoutID(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"keine":"id"}}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.MaxRetries = 0
	_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id", testCreatedAt)
	if !IsDeliveryUnknown(err) {
		t.Fatalf("Session ohne ID muss unknown sein, bekam %v", err)
	}
}

// Session-Antwort ohne ID: Fehlermeldung darf den rohen Response-Body
// nicht enthalten (Marker darf nirgends auftauchen).
func TestOpenCodeSessionWithoutIDDoesNotLeakBody(t *testing.T) {
	const marker = "GEHEIMER-RESPONSE-MARKER-12345"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"fehler":"` + marker + `"}}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.MaxRetries = 0
	_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id", testCreatedAt)
	if err == nil {
		t.Fatal("Session ohne ID akzeptiert")
	}
	if strings.Contains(err.Error(), marker) {
		t.Fatalf("Response-Body in Fehlermeldung: %v", err)
	}
}

// Von OpenCode gelieferte Session-ID wird mit sessionPattern
// validiert, bevor sie in URL/Queue/Rueckgabe verwendet wird.
func TestOpenCodeInvalidSessionIDRejected(t *testing.T) {
	for _, badID := range []string{"../etc/passwd", "id mit leerzeichen", "id/slash", strings.Repeat("a", 129), "id?query=1"} {
		var msgCalls atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"data":{"id":"` + badID + `"}}`))
		})
		mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
			msgCalls.Add(1)
			w.Write([]byte(`{"data":{"id":"msg-x"}}`))
		})
		ts := httptest.NewServer(mux)
		c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
		c.MaxRetries = 0
		_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id", testCreatedAt)
		ts.Close()
		if err == nil {
			t.Fatalf("ungueltige Session-ID %q akzeptiert", badID)
		}
		if strings.Contains(err.Error(), badID) {
			t.Fatalf("Session-ID in Fehlermeldung: %v", err)
		}
		if msgCalls.Load() != 0 {
			t.Fatalf("Message trotz ungueltiger Session-ID gesendet (%q)", badID)
		}
	}
}

// Idle-Outcome strikt: nur succeeded ist Erfolg. failed/interrupted
// und ungueltige Werte (z. B. completed, leer) = Fehler/unknown,
// Prompt genau einmal, keine Teilantwort.
func TestOpenCodeV2IdleOutcomeStrict(t *testing.T) {
	for _, outcome := range []string{"failed", "interrupted", "completed", "", "ok"} {
		var promptCalls atomic.Int32
		var lastMsgID atomic.Value
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
			promptCalls.Add(1)
			raw, _ := io.ReadAll(r.Body)
			var b struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(raw, &b)
			lastMsgID.Store(b.ID)
			w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
		})
		mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
			id, _ := lastMsgID.Load().(string)
			w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"` + outcome + `"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"teil"}]},{"id":"` + id + `","type":"user"}]}`))
		})
		ts := httptest.NewServer(mux)
		c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
		c.PollInterval = time.Millisecond
		res, err := c.Prompt(context.Background(), "hi", "sess-1", "q-outcome", testCreatedAt)
		ts.Close()
		if err == nil || res != nil || !IsDeliveryUnknown(err) {
			t.Fatalf("outcome %q: res=%+v err=%v, erwartet unknown ohne Antwort", outcome, res, err)
		}
		if promptCalls.Load() != 1 {
			t.Fatalf("outcome %q: Prompt %d-mal statt 1", outcome, promptCalls.Load())
		}
	}
}

// Naechster User-Turn ohne Idle-Abschluss: kein Erfolg, keine
// Teilantwort, unknown.
func TestOpenCodeV2NextUserWithoutIdleUnknown(t *testing.T) {
	var lastMsgID atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastMsgID.Store(b.ID)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		id, _ := lastMsgID.Load().(string)
		// desc: naechster user, assistant (unser Turn), unser user. Kein idle.
		w.Write([]byte(`{"data":[{"id":"u2","type":"user"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"teil"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q-noidle", testCreatedAt)
	if res != nil || !IsDeliveryUnknown(err) {
		t.Fatalf("res=%+v err=%v, erwartet unknown ohne Teilantwort", res, err)
	}
}

// Session-Create: deterministische gueltige ID, verlorene Antwort
// = unknown, genau ein Create-Versuch, kein Prompt.
func TestOpenCodeV2SessionCreateLostResponseUnknown(t *testing.T) {
	var createCalls, promptCalls atomic.Int32
	var createBody atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		createCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		createBody.Store(string(raw))
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close() // Session evtl. angelegt, Antwort verloren
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		promptCalls.Add(1)
		w.Write([]byte(`{"data":{"id":"x"}}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.BackoffBase = time.Millisecond
	_, err := c.Prompt(context.Background(), "hi", "", "queue-xyz", testCreatedAt)
	if !IsDeliveryUnknown(err) || createCalls.Load() != 1 || promptCalls.Load() != 0 {
		t.Fatalf("err=%v create=%d prompt=%d", err, createCalls.Load(), promptCalls.Load())
	}
	var b map[string]any
	body, _ := createBody.Load().(string)
	if json.Unmarshal([]byte(body), &b) != nil || b["id"] != sessionIDForQueue("queue-xyz", testCreatedAt) {
		t.Fatalf("Create-Body ohne deterministische ID: %s", body)
	}
	id := sessionIDForQueue("queue-xyz", testCreatedAt)
	if len(id) != 30 || !strings.HasPrefix(id, "ses_") {
		t.Fatalf("Session-ID-Format falsch: %s", id)
	}
	for _, ch := range id[4:16] {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			t.Fatalf("erste 12 Zeichen muessen Hex sein: %s", id)
		}
	}
	for _, ch := range id[16:] {
		if !(ch >= '0' && ch <= '9' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z') {
			t.Fatalf("restliche 14 Zeichen muessen Base62 sein: %s", id)
		}
	}
	if got, want := sessionIDMillis(t, id), testCreatedAt.UnixMilli()&(1<<36-1); got != want {
		t.Fatalf("Session-ID-Zeitstempel falsch: %d != %d", got, want)
	}
	if sessionIDForQueue("queue-xyz", testCreatedAt) != id || sessionIDForQueue("andere", testCreatedAt) == id {
		t.Fatal("Session-ID nicht deterministisch/eindeutig")
	}
	if sessionIDForQueue("queue-xyz", testCreatedAt.Add(time.Millisecond)) == id {
		t.Fatal("unterschiedlicher CreatedAt muss unterschiedliche ID ergeben")
	}
}

// Pagination: User-Nachricht erst auf aelterer Seite (cursor.next,
// ohne order). Ergebnis wird korrekt erkannt; ohne User-Nachricht
// in allen Seiten kein falsches Ergebnis (Timeout = unknown).
func TestOpenCodeV2PaginationOlderPage(t *testing.T) {
	var lastMsgID atomic.Value
	var sawCursorNoOrder atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastMsgID.Store(b.ID)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		id, _ := lastMsgID.Load().(string)
		if r.URL.Query().Get("cursor") == "" {
			// Neueste Seite: idle+assistant, User fehlt, aeltere Seite vorhanden.
			w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"fertig"}]}],"cursor":{"next":"seite-2"}}`))
			return
		}
		if r.URL.Query().Get("cursor") == "seite-2" && r.URL.Query().Get("order") == "" {
			sawCursorNoOrder.Store(true)
		}
		w.Write([]byte(`{"data":[{"id":"` + id + `","type":"user"}],"cursor":{}}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q-page", testCreatedAt)
	if err != nil || res.Text != "fertig" || !sawCursorNoOrder.Load() {
		t.Fatalf("res=%+v err=%v cursorOhneOrder=%v", res, err, sawCursorNoOrder.Load())
	}
}

func TestOpenCodeSyntheticReplyRequestAndPoll(t *testing.T) {
	var syntheticPath, syntheticBody string
	var promptCalls atomic.Int32
	var lastMsgID atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		promptCalls.Add(1)
		w.Write([]byte(`{"data":{"id":"unexpected"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/synthetic", func(w http.ResponseWriter, r *http.Request) {
		syntheticPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		syntheticBody = string(raw)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastMsgID.Store(b.ID)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `","type":"synthetic"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		id, _ := lastMsgID.Load().(string)
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},` +
			`{"id":"a1","type":"assistant","content":[{"type":"text","text":"Muse-Antwort"}]},` +
			`{"id":"` + id + `","type":"synthetic"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	res, err := c.SyntheticReply(context.Background(), "Muse-Antwort", "ses_orch", "reply-queue-1", "orig-queue-1", true)
	if err != nil || res.SessionID != "ses_orch" || res.Text != "Muse-Antwort" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if promptCalls.Load() != 0 {
		t.Fatalf("SyntheticReply darf /prompt nicht aufrufen: %d", promptCalls.Load())
	}
	if syntheticPath != "/api/session/ses_orch/synthetic" {
		t.Fatalf("Synthetic-Pfad falsch: %s", syntheticPath)
	}
	var pb map[string]any
	if json.Unmarshal([]byte(syntheticBody), &pb) != nil {
		t.Fatal(syntheticBody)
	}
	if pb["id"] != syntheticMessageID("reply-queue-1") {
		t.Fatalf("Synthetic-ID nicht deterministisch: %s", syntheticBody)
	}
	if pb["text"] != "<background-result kind=\"muse\" queue=\"orig-queue-1\" state=\"completed\">\nMuse-Antwort\n</background-result>" {
		t.Fatalf("Synthetic-Text falsch: %s", syntheticBody)
	}
	if pb["description"] != "Muse-Antwort (Queue-ID orig-queue-1)" {
		t.Fatalf("Synthetic-Beschreibung falsch: %s", syntheticBody)
	}
	meta, ok := pb["metadata"].(map[string]any)
	if !ok || meta["source"] != "orb-muse" || meta["queueID"] != "orig-queue-1" {
		t.Fatalf("Synthetic-Metadaten falsch: %s", syntheticBody)
	}
	if pb["resume"] != true {
		t.Fatalf("Synthetic-Resume falsch: %s", syntheticBody)
	}
	if syntheticMessageID("reply-queue-1") == syntheticMessageID("reply-queue-2") {
		t.Fatal("Synthetic-ID kollidiert")
	}
}

func TestOpenCodeSyntheticReplyNoResumeReturnsImmediately(t *testing.T) {
	var syntheticBody string
	var messageCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/synthetic", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		syntheticBody = string(raw)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `","type":"synthetic"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		messageCalls.Add(1)
		w.Write([]byte(`{"data":[]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollTimeout = time.Second
	res, err := c.SyntheticReply(context.Background(), "Transport-Antwort", "ses_transport", "reply-queue-2", "orig-queue-2", false)
	if err != nil || res.SessionID != "ses_transport" || res.Text != "Transport-Antwort" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if messageCalls.Load() != 0 {
		t.Fatalf("resume=false darf nicht auf Assistant-Turn warten: %d", messageCalls.Load())
	}
	var pb map[string]any
	if json.Unmarshal([]byte(syntheticBody), &pb) != nil || pb["resume"] != false {
		t.Fatalf("Synthetic-Resume=false fehlt: %s", syntheticBody)
	}
}

func TestOpenCodeSyntheticReplyPollTimeoutUnknown(t *testing.T) {
	var syntheticCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/synthetic", func(w http.ResponseWriter, r *http.Request) {
		syntheticCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `","type":"synthetic"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	c.PollTimeout = 20 * time.Millisecond
	res, err := c.SyntheticReply(context.Background(), "x", "ses_1", "q-timeout", "r", true)
	if res != nil || !IsDeliveryUnknown(err) {
		t.Fatalf("res=%+v err=%v, erwartet unknown", res, err)
	}
	if syntheticCalls.Load() != 1 {
		t.Fatalf("Synthetic-POST muss genau einmal erfolgen: %d", syntheticCalls.Load())
	}
}

func TestOpenCodeSyntheticReplyRejectsInvalidInput(t *testing.T) {
	c := NewOpenCodeClient("http://127.0.0.1:1", "opencode", "test-passwort")
	cases := []struct {
		name, text, session, key, replyTo string
	}{
		{"leerer Text", "  ", "ses_1", "q", "r"},
		{"leere Session", "x", "", "q", "r"},
		{"ungueltige Session", "x", "../x", "q", "r"},
		{"ohne Reply-To", "x", "ses_1", "q", ""},
		{"ungueltiges Reply-To", "x", "ses_1", "q", "../r"},
		{"ohne Idempotenz", "x", "ses_1", "", "r"},
	}
	for _, tc := range cases {
		if _, err := c.SyntheticReply(context.Background(), tc.text, tc.session, tc.key, tc.replyTo, true); err == nil {
			t.Fatalf("%s: akzeptiert", tc.name)
		}
	}
}

func TestOpenCodeSyntheticReplyInvalidAcceptanceUnknown(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"id":"msg_falsch"}}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	_, err := c.SyntheticReply(context.Background(), "x", "ses_1", "q", "r", true)
	if !IsDeliveryUnknown(err) {
		t.Fatalf("erwartet unknown, bekam %v", err)
	}
}

func TestOpenCodeV2NextSyntheticWithoutIdleUnknown(t *testing.T) {
	var lastMsgID atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/synthetic", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastMsgID.Store(b.ID)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		id, _ := lastMsgID.Load().(string)
		// desc: naechster synthetischer Hinweis, assistant (unser Turn), unser synthetic. Kein idle.
		w.Write([]byte(`{"data":[{"id":"s2","type":"synthetic"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"teil"}]},{"id":"` + id + `","type":"synthetic"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	res, err := c.SyntheticReply(context.Background(), "hi", "ses_1", "q-noidle-synth", "r", true)
	if res != nil || !IsDeliveryUnknown(err) {
		t.Fatalf("res=%+v err=%v, erwartet unknown ohne Teilantwort", res, err)
	}
}

func TestOpenCodeV2PaginationMissingUserNoFalseResult(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		// Fremder fertiger Turn, unsere User-ID nirgends.
		w.Write([]byte(`{"data":[{"id":"i9","type":"idle","outcome":"succeeded"},{"id":"a9","type":"assistant","content":[{"type":"text","text":"fremd"}]},{"id":"u9","type":"user"}],"cursor":{}}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	c.PollTimeout = 30 * time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q-fremd", testCreatedAt)
	if res != nil || !IsDeliveryUnknown(err) {
		t.Fatalf("res=%+v err=%v, erwartet unknown statt fremdem Ergebnis", res, err)
	}
}
