package bridge

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenCodePromptCreatesSessionAndAuth(t *testing.T) {
	var authHeader, msgPath string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /session", func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		w.Write([]byte(`{"id":"sess-9"}`))
	})
	mux.HandleFunc("POST /session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		msgPath = r.URL.Path
		w.Write([]byte(`{"parts":[]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	c := NewOpenCodeClient(ts.URL, "opencode", "geheim")
	res, err := c.Prompt(context.Background(), "Hallo", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != "sess-9" || msgPath != "/session/sess-9/message" {
		t.Fatalf("Session/Pfad falsch: %s %s", res.SessionID, msgPath)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:geheim"))
	if authHeader != want {
		t.Fatalf("Basic-Auth falsch: %q", authHeader)
	}
}

func TestOpenCodePromptExistingSession(t *testing.T) {
	var sessionCreated atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /session", func(w http.ResponseWriter, r *http.Request) {
		sessionCreated.Store(true)
		w.Write([]byte(`{"id":"neu"}`))
	})
	mux.HandleFunc("POST /session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "bestehend" {
			t.Errorf("falsche Session: %s", r.PathValue("id"))
		}
		w.Write([]byte(`{}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	if _, err := c.Prompt(context.Background(), "weiter", "bestehend"); err != nil {
		t.Fatal(err)
	}
	if sessionCreated.Load() {
		t.Fatal("unnötig neue Session angelegt")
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
	if _, err := c.Prompt(context.Background(), "   ", ""); err == nil {
		t.Fatal("leerer Prompt akzeptiert")
	}
}

func TestOpenCodeSessionWithoutID(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"keine":"id"}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.MaxRetries = 0
	_, err := c.Prompt(context.Background(), "hi", "")
	if err == nil || !strings.Contains(err.Error(), "ohne ID") {
		t.Fatalf("erwartet ID-Fehler, bekam %v", err)
	}
}

// Session-Antwort ohne ID: Fehlermeldung darf den rohen Response-Body
// nicht enthalten (Marker darf nirgends auftauchen).
func TestOpenCodeSessionWithoutIDDoesNotLeakBody(t *testing.T) {
	const marker = "GEHEIMER-RESPONSE-MARKER-12345"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"fehler":"` + marker + `"}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.MaxRetries = 0
	_, err := c.Prompt(context.Background(), "hi", "")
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
		mux.HandleFunc("POST /session", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"id":"` + badID + `"}`))
		})
		mux.HandleFunc("POST /session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
			msgCalls.Add(1)
			w.Write([]byte(`{}`))
		})
		ts := httptest.NewServer(mux)
		c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
		c.MaxRetries = 0
		_, err := c.Prompt(context.Background(), "hi", "")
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
