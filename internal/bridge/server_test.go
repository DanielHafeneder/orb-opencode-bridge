package bridge

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testConfig() *Config {
	return &Config{
		Host: "127.0.0.1", Port: 8787, ClaudeSecret: testSecret, OpenCodeSecret: testOpenCodeSecret, MuseBearerToken: testMuseBearerToken,
		DBPath: ":memory:", MaxBodyBytes: 256 * 1024, MaxQueueItems: 1000,
		MaxAttempts: 3, ReplayWindow: 5 * time.Minute, RatePerMinute: 10000,
		WorkerInterval: 10 * time.Millisecond,
	}
}

func newTestServer(t *testing.T, cfg *Config, client *OpenCodeClient) (*httptest.Server, *Queue, *Client) {
	t.Helper()
	q, err := NewQueue(":memory:", cfg.MaxQueueItems)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, q, NewClient(ts.URL, testSecret)
}

// mockOpenCode simuliert `opencode serve`.
func ocClient(ts *httptest.Server) *Client { return NewClient(ts.URL, testOpenCodeSecret) }

func mockOpenCode(t *testing.T) (*httptest.Server, *[]string, *[]string) {
	t.Helper()
	var prompts, sessions []string
	var lastID, lastType string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/info", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"healthy":true}`))
	})
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sessions = append(sessions, string(raw))
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		prompts = append(prompts, string(raw))
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastID, lastType = b.ID, "user"
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/synthetic", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		prompts = append(prompts, string(raw))
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastID, lastType = b.ID, "synthetic"
		w.Write([]byte(`{"data":{"id":"` + b.ID + `","type":"synthetic"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"fertig"}]},{"id":"` + lastID + `","type":"` + lastType + `"}]}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, &prompts, &sessions
}

func TestHealthOpen(t *testing.T) {
	ts, _, _ := newTestServer(t, testConfig(), nil)
	resp, err := http.Get(ts.URL + "/health")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("health: %v %v", err, resp)
	}
}

func TestWebhookRequiresAuth(t *testing.T) {
	ts, _, _ := newTestServer(t, testConfig(), nil)
	resp, err := http.Post(ts.URL+"/webhook/opencode", "application/json", strings.NewReader(`{"kind":"event","text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ohne Signatur: HTTP %d", resp.StatusCode)
	}
	// Falsches Secret.
	bad := NewClient(ts.URL, "falsches-secret-mit-32-zeichen-laenge!")
	code, _, err := bad.Do(context.Background(), http.MethodPost, "/webhook/opencode", map[string]any{"kind": "event", "text": "hi"})
	if err != nil || code != http.StatusUnauthorized {
		t.Fatalf("falsches Secret: code=%d err=%v", code, err)
	}
}

func TestOpenCodeToOrbFlow(t *testing.T) {
	ts, q, c := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	code, raw, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode", map[string]any{"kind": "event", "text": "Build fertig"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("webhook: code=%d err=%v raw=%s", code, err, raw)
	}
	// Orb claimt und ackt.
	code, raw, err = c.Do(ctx, http.MethodPost, "/queue/claim", map[string]any{"direction": DirToOrb})
	if err != nil || code != 200 {
		t.Fatalf("claim: code=%d err=%v", code, err)
	}
	var claimResp struct {
		Item *Item `json:"item"`
	}
	if err := json.Unmarshal(raw, &claimResp); err != nil || claimResp.Item == nil {
		t.Fatalf("claim-Antwort: %v %s", err, raw)
	}
	if !strings.Contains(string(claimResp.Item.Payload), "Build fertig") {
		t.Fatalf("Payload falsch: %s", claimResp.Item.Payload)
	}
	code, _, err = c.Do(ctx, http.MethodPost, "/queue/ack", map[string]any{"id": claimResp.Item.ID})
	if err != nil || code != 200 {
		t.Fatalf("ack: code=%d err=%v", code, err)
	}
	if got := q.List(DirToOrb, StatusPending, 10); len(got) != 0 {
		t.Fatalf("Queue nicht leer: %+v", got)
	}
}

func TestOrbToOpenCodeWorkerDelivery(t *testing.T) {
	oc, prompts, _ := mockOpenCode(t)
	cfg := testConfig()
	client := NewOpenCodeClient(oc.URL, "opencode", "test-passwort")
	_, q, c := newTestServer(t, cfg, client)

	code, raw, err := c.Do(context.Background(), http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "Baue Feature X", "idempotency_key": "job-1"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("webhook/orb: code=%d err=%v raw=%s", code, err, raw)
	}
	// Worker-Tick manuell (deterministisch statt Goroutine-Warten).
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.workerTick(context.Background())

	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "Baue Feature X") {
		t.Fatalf("Prompt kam nicht bei OpenCode an: %v", *prompts)
	}
	delivered := q.List(DirToOpenCode, StatusDelivered, 10)
	if len(delivered) != 1 || !strings.HasPrefix(delivered[0].SessionID, "ses_") || len(delivered[0].SessionID) != 30 {
		t.Fatalf("nicht als delivered markiert: %+v", delivered)
	}
	// Ergebnis-Feedback liegt fuer Orb bereit.
	feedback := q.List(DirToOrb, StatusPending, 10)
	if len(feedback) != 1 || feedback[0].Kind != "opencode_result" {
		t.Fatalf("kein Ergebnis-Feedback: %+v", feedback)
	}
}

func TestOrbWebhookValidation(t *testing.T) {
	ts, _, c := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	// Prompt fehlt.
	code, _, _ := c.Do(ctx, http.MethodPost, "/webhook/orb", map[string]any{"kind": "prompt"})
	if code != http.StatusBadRequest {
		t.Fatalf("leerer Prompt: HTTP %d", code)
	}
	// Ungueltiges kind.
	code, _, _ = ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode", map[string]any{"kind": "BÖSE!", "text": "x"})
	if code != http.StatusBadRequest {
		t.Fatalf("ungueltiges kind: HTTP %d", code)
	}
}

func TestBodyTooLarge(t *testing.T) {
	cfg := testConfig()
	cfg.MaxBodyBytes = 1024
	ts, _, c := newTestServer(t, cfg, nil)
	_ = c
	code, _, err := ocClient(ts).Do(context.Background(), http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "event", "text": strings.Repeat("x", 5000)})
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("zu grosser Body: HTTP %d", code)
	}
}

func TestQueueListAndMetricsDoNotExist(t *testing.T) {
	// Keine Verwaltungsrouten: weder mit Claude- noch OpenCode-Secret.
	ts, _, c := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	for _, client := range []*Client{c, ocClient(ts)} {
		for _, path := range []string{"/queue", "/queue?direction=to_orb", "/metrics"} {
			code, _, err := client.Do(ctx, http.MethodGet, path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if code != http.StatusNotFound {
				t.Fatalf("%s: HTTP %d, erwartet 404", path, code)
			}
		}
	}
}

func TestWorkerDeadLettersAfterMaxAttempts(t *testing.T) {
	// OpenCode tot: Verbindung wird abgelehnt.
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	cfg := testConfig()
	cfg.MaxAttempts = 2
	client := NewOpenCodeClient(deadURL, "opencode", "test-passwort")
	client.MaxRetries = 0
	client.BackoffBase = time.Millisecond
	_, q, c := newTestServer(t, cfg, client)
	c.Do(context.Background(), http.MethodPost, "/webhook/orb", map[string]any{"kind": "prompt", "prompt": "x"})
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.workerTick(context.Background()) // Versuch 1 -> nack
	srv.workerTick(context.Background()) // Versuch 2 -> dead
	if got := q.List(DirToOpenCode, StatusDead, 10); len(got) != 1 {
		t.Fatalf("erwartet 1 dead, Queue: %+v", q.List("", "", 10))
	}
}

func TestRateLimit(t *testing.T) {
	cfg := testConfig()
	cfg.RatePerMinute = 3
	ts, _, _ := newTestServer(t, cfg, nil)
	c := ocClient(ts)
	var last int
	for i := 0; i < 6; i++ {
		code, _, err := c.Do(context.Background(), http.MethodPost, "/webhook/opencode", map[string]any{"kind": "event", "text": "x"})
		if err != nil {
			t.Fatal(err)
		}
		last = code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("Rate-Limit greift nicht, letzter Code %d", last)
	}
}

func TestSyncWaitDelivery(t *testing.T) {
	oc, _, _ := mockOpenCode(t)
	cfg := testConfig()
	cfg.OpenCodeWait = true
	client := NewOpenCodeClient(oc.URL, "opencode", "test-passwort")
	_, _, c := newTestServer(t, cfg, client)
	code, raw, err := c.Do(context.Background(), http.MethodPost, "/webhook/orb", map[string]any{"kind": "prompt", "prompt": "hi"})
	if err != nil || code != http.StatusAccepted || !strings.Contains(string(raw), `"delivered":true`) {
		t.Fatalf("sync delivery: code=%d err=%v raw=%s", code, err, raw)
	}
}
