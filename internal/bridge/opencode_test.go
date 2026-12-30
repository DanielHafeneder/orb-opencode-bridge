package bridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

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
		w.Write([]byte(`{"data":{"id":"` + sessionID + `"}}`))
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
		w.Write([]byte(`{"data":[{"id":"idle-1","type":"idle","outcome":"completed"},` +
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
	res, err := c.Prompt(context.Background(), "Hallo", "", "queue-123")
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != "sess-9" || res.Text != "MUSE_BEARER_AUTH_OK" {
		t.Fatalf("Session/Text falsch: %+v", res)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:geheim"))
	if *auth != want {
		t.Fatalf("Basic-Auth falsch: %q", *auth)
	}
	if !strings.Contains(*sessionBody, `"/srv/opencode/workspace"`) || !strings.Contains(*sessionBody, `"location"`) {
		t.Fatalf("Session-Body ohne Workspace-Location: %s", *sessionBody)
	}
	var pb map[string]any
	if json.Unmarshal([]byte(*promptBody), &pb) != nil || pb["text"] != "Hallo" {
		t.Fatalf("Prompt-Body falsch: %s", *promptBody)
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
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"ok"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "weiter", "bestehend", "q1")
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
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"completed"},{"id":"a1","type":"assistant","content":[{"type":"reasoning","text":"denk"},{"type":"text","text":"fertig"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q2")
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
	_, err := c.Prompt(context.Background(), "hi", "sess-1", "q3")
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
	_, err := c.Prompt(context.Background(), "hi", "sess-1", "q4")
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
	if _, err := c.Prompt(context.Background(), "   ", "", "test-queue-id"); err == nil {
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
	_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id")
	if err == nil || !strings.Contains(err.Error(), "ohne ID") {
		t.Fatalf("erwartet ID-Fehler, bekam %v", err)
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
	_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id")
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
		_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id")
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
