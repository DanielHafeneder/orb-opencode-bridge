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
		t.Fatalf("session ID format wrong: %s", id)
	}
	prefix, err := strconv.ParseUint(id[4:16], 16, 64)
	if err != nil {
		t.Fatalf("session ID prefix not hex (%s): %v", id, err)
	}
	return int64((^prefix & 0xffffffffffff) >> 12)
}

// v2Mock: session + prompt acceptance + message list with a finished turn.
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
	c := NewOpenCodeClient(ts.URL, "opencode", "secret")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "hello", "", "queue-123", testCreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != sessionIDForQueue("queue-123", testCreatedAt) || res.Text != "MUSE_BEARER_AUTH_OK" {
		t.Fatalf("session/text wrong: %+v", res)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:secret"))
	if *auth != want {
		t.Fatalf("basic auth wrong: %q", *auth)
	}
	if !strings.Contains(*sessionBody, `"/srv/opencode/workspace"`) || !strings.Contains(*sessionBody, `"location"`) {
		t.Fatalf("session body without workspace location: %s", *sessionBody)
	}
	var sbody map[string]any
	if json.Unmarshal([]byte(*sessionBody), &sbody) != nil || sbody["id"] != sessionIDForQueue("queue-123", testCreatedAt) {
		t.Fatalf("session ID not deterministic from queue ID: %s", *sessionBody)
	}
	if sbody["agent"] != "build" {
		t.Fatalf("agent must be set at session create: %s", *sessionBody)
	}
	model, ok := sbody["model"].(map[string]any)
	if !ok || model["providerID"] != "opencode" || model["id"] != "muse-ember-1.1-free" {
		t.Fatalf("model must be set at session create with API-conforming fields: %s", *sessionBody)
	}
	var pb map[string]any
	if json.Unmarshal([]byte(*promptBody), &pb) != nil || pb["text"] != "hello" {
		t.Fatalf("prompt body wrong: %s", *promptBody)
	}
	if _, exists := pb["metadata"]; exists {
		t.Fatalf("prompt must not pass agent/model as metadata: %s", *promptBody)
	}
	if pb["id"] != promptMessageID("queue-123") {
		t.Fatalf("idempotency ID not deterministic from queue ID: %v", pb["id"])
	}
}

func TestOpenCodeV2PromptExistingSession(t *testing.T) {
	var sessionCreated atomic.Bool
	var lastMsgID atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		sessionCreated.Store(true)
		w.Write([]byte(`{"data":{"id":"new"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "existing" {
			t.Errorf("wrong session: %s", r.PathValue("id"))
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
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "continue", "existing", "q1", testCreatedAt)
	if err != nil || res.Text != "ok" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if sessionCreated.Load() {
		t.Fatal("unnecessarily created a new session")
	}
}

// Acceptance is not the reply: without an idle marker it keeps
// polling, and only the finished turn is returned.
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
			// The agent is still running: only the user message, no idle.
			w.Write([]byte(`{"data":[{"id":"` + id + `","type":"user"}]}`))
			return
		}
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},{"id":"a1","type":"assistant","content":[{"type":"reasoning","text":"thinking"},{"type":"text","text":"done"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q2", testCreatedAt)
	if err != nil || res.Text != "done" || polls.Load() < 3 {
		t.Fatalf("res=%+v err=%v polls=%d", res, err, polls.Load())
	}
}

// No idle until timeout: DeliveryUnknown, prompt sent exactly once.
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
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	c.PollTimeout = 20 * time.Millisecond
	_, err := c.Prompt(context.Background(), "hi", "sess-1", "q3", testCreatedAt)
	if !IsDeliveryUnknown(err) || promptCalls.Load() != 1 {
		t.Fatalf("err=%v calls=%d", err, promptCalls.Load())
	}
}

// Invalid acceptance response (no data envelope): unknown, no retry.
func TestOpenCodeV2InvalidAcceptanceUnknown(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"missing":"envelope"}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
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
			w.Write([]byte("still booting"))
			return
		}
		w.Write([]byte(`{"healthy":true}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.BackoffBase = time.Millisecond
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatalf("health after retries: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 attempts, got %d", calls.Load())
	}

	var calls4xx atomic.Int32
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls4xx.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte("wrong password"))
	}))
	defer ts2.Close()
	c2 := NewOpenCodeClient(ts2.URL, "opencode", "wrong")
	c2.BackoffBase = time.Millisecond
	_, err := c2.Health(context.Background())
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 401 {
		t.Fatalf("expected HTTPError 401, got %v", err)
	}
	if calls4xx.Load() != 1 {
		t.Fatalf("4xx must not be repeated, attempts: %d", calls4xx.Load())
	}
}

// The client never talks without basic auth: without a password,
// no request goes out at all.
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
			t.Fatalf("health without password (%q) accepted", pass)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("request sent without password: %d calls", calls.Load())
	}
}

func TestOpenCodeEmptyPromptRejected(t *testing.T) {
	c := NewOpenCodeClient("http://127.0.0.1:1", "opencode", "test-password")
	if _, err := c.Prompt(context.Background(), "   ", "", "test-queue-id", testCreatedAt); err == nil {
		t.Fatal("empty prompt accepted")
	}
}

func TestOpenCodeSessionWithoutID(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"missing":"id"}}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.MaxRetries = 0
	_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id", testCreatedAt)
	if !IsDeliveryUnknown(err) {
		t.Fatalf("session without ID must be unknown, got %v", err)
	}
}

// Session response without an ID: the error message must not contain the raw response body
// (the marker must not appear anywhere).
func TestOpenCodeSessionWithoutIDDoesNotLeakBody(t *testing.T) {
	const marker = "SECRET-RESPONSE-MARKER-12345"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"error":"` + marker + `"}}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.MaxRetries = 0
	_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id", testCreatedAt)
	if err == nil {
		t.Fatal("session without ID accepted")
	}
	if strings.Contains(err.Error(), marker) {
		t.Fatalf("response body in error message: %v", err)
	}
}

// A session ID delivered by OpenCode is validated with sessionPattern
// before it is used in a URL/queue/return value.
func TestOpenCodeInvalidSessionIDRejected(t *testing.T) {
	for _, badID := range []string{"../etc/passwd", "id with spaces", "id/slash", strings.Repeat("a", 129), "id?query=1"} {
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
		c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
		c.MaxRetries = 0
		_, err := c.Prompt(context.Background(), "hi", "", "test-queue-id", testCreatedAt)
		ts.Close()
		if err == nil {
			t.Fatalf("invalid session ID %q accepted", badID)
		}
		if strings.Contains(err.Error(), badID) {
			t.Fatalf("session ID in error message: %v", err)
		}
		if msgCalls.Load() != 0 {
			t.Fatalf("message sent despite invalid session ID (%q)", badID)
		}
	}
}

// Idle outcome strict: only succeeded is success. failed/interrupted
// and invalid values (e.g. completed, empty) = error/unknown,
// prompt exactly once, no partial reply.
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
			w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"` + outcome + `"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"partial"}]},{"id":"` + id + `","type":"user"}]}`))
		})
		ts := httptest.NewServer(mux)
		c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
		c.PollInterval = time.Millisecond
		res, err := c.Prompt(context.Background(), "hi", "sess-1", "q-outcome", testCreatedAt)
		ts.Close()
		if err == nil || res != nil || !IsDeliveryUnknown(err) {
			t.Fatalf("outcome %q: res=%+v err=%v, expected unknown without a reply", outcome, res, err)
		}
		if promptCalls.Load() != 1 {
			t.Fatalf("outcome %q: prompt %d times instead of 1", outcome, promptCalls.Load())
		}
	}
}

// Next user turn without an idle close: no success, no
// partial reply, unknown.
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
		// desc: next user, assistant (our turn), our user. No idle.
		w.Write([]byte(`{"data":[{"id":"u2","type":"user"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"partial"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q-noidle", testCreatedAt)
	if res != nil || !IsDeliveryUnknown(err) {
		t.Fatalf("res=%+v err=%v, expected unknown without a partial reply", res, err)
	}
}

// Session create: deterministic valid ID, lost response
// = unknown, exactly one create attempt, no prompt.
func TestOpenCodeV2SessionCreateLostResponseUnknown(t *testing.T) {
	var createCalls, promptCalls atomic.Int32
	var createBody atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		createCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		createBody.Store(string(raw))
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close() // session possibly created, response lost
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		promptCalls.Add(1)
		w.Write([]byte(`{"data":{"id":"x"}}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.BackoffBase = time.Millisecond
	_, err := c.Prompt(context.Background(), "hi", "", "queue-xyz", testCreatedAt)
	if !IsDeliveryUnknown(err) || createCalls.Load() != 1 || promptCalls.Load() != 0 {
		t.Fatalf("err=%v create=%d prompt=%d", err, createCalls.Load(), promptCalls.Load())
	}
	var b map[string]any
	body, _ := createBody.Load().(string)
	if json.Unmarshal([]byte(body), &b) != nil || b["id"] != sessionIDForQueue("queue-xyz", testCreatedAt) {
		t.Fatalf("create body without deterministic ID: %s", body)
	}
	id := sessionIDForQueue("queue-xyz", testCreatedAt)
	if len(id) != 30 || !strings.HasPrefix(id, "ses_") {
		t.Fatalf("session ID format wrong: %s", id)
	}
	for _, ch := range id[4:16] {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			t.Fatalf("first 12 characters must be hex: %s", id)
		}
	}
	for _, ch := range id[16:] {
		if !(ch >= '0' && ch <= '9' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z') {
			t.Fatalf("remaining 14 characters must be base62: %s", id)
		}
	}
	if got, want := sessionIDMillis(t, id), testCreatedAt.UnixMilli()&(1<<36-1); got != want {
		t.Fatalf("session ID timestamp wrong: %d != %d", got, want)
	}
	if sessionIDForQueue("queue-xyz", testCreatedAt) != id || sessionIDForQueue("other", testCreatedAt) == id {
		t.Fatal("session ID not deterministic/unique")
	}
	if sessionIDForQueue("queue-xyz", testCreatedAt.Add(time.Millisecond)) == id {
		t.Fatal("different CreatedAt must yield a different ID")
	}
}

// Pagination: the user message only on an older page (cursor.next,
// without order). The outcome is recognised correctly; without a user message
// on any page, no false outcome (timeout = unknown).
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
			// Newest page: idle+assistant, user missing, older page present.
			w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"done"}]}],"cursor":{"next":"page-2"}}`))
			return
		}
		if r.URL.Query().Get("cursor") == "page-2" && r.URL.Query().Get("order") == "" {
			sawCursorNoOrder.Store(true)
		}
		w.Write([]byte(`{"data":[{"id":"` + id + `","type":"user"}],"cursor":{}}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q-page", testCreatedAt)
	if err != nil || res.Text != "done" || !sawCursorNoOrder.Load() {
		t.Fatalf("res=%+v err=%v cursorWithoutOrder=%v", res, err, sawCursorNoOrder.Load())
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
			`{"id":"a1","type":"assistant","content":[{"type":"text","text":"Muse reply"}]},` +
			`{"id":"` + id + `","type":"synthetic"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	res, err := c.SyntheticReply(context.Background(), "Muse reply", "ses_orch", "reply-queue-1", "orig-queue-1", true)
	if err != nil || res.SessionID != "ses_orch" || res.Text != "Muse reply" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if promptCalls.Load() != 0 {
		t.Fatalf("SyntheticReply must not call /prompt: %d", promptCalls.Load())
	}
	if syntheticPath != "/api/session/ses_orch/synthetic" {
		t.Fatalf("synthetic path wrong: %s", syntheticPath)
	}
	var pb map[string]any
	if json.Unmarshal([]byte(syntheticBody), &pb) != nil {
		t.Fatal(syntheticBody)
	}
	if pb["id"] != syntheticMessageID("reply-queue-1") {
		t.Fatalf("synthetic ID not deterministic: %s", syntheticBody)
	}
	if pb["text"] != "<background-result kind=\"muse\" queue=\"orig-queue-1\" state=\"completed\">\nMuse reply\n</background-result>" {
		t.Fatalf("synthetic text wrong: %s", syntheticBody)
	}
	if pb["description"] != "Muse reply (queue ID orig-queue-1)" {
		t.Fatalf("synthetic description wrong: %s", syntheticBody)
	}
	meta, ok := pb["metadata"].(map[string]any)
	if !ok || meta["source"] != "muse" || meta["queueID"] != "orig-queue-1" {
		t.Fatalf("synthetic metadata wrong: %s", syntheticBody)
	}
	if pb["resume"] != true {
		t.Fatalf("synthetic resume wrong: %s", syntheticBody)
	}
	if syntheticMessageID("reply-queue-1") == syntheticMessageID("reply-queue-2") {
		t.Fatal("synthetic ID collides")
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
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollTimeout = time.Second
	res, err := c.SyntheticReply(context.Background(), "transport reply", "ses_transport", "reply-queue-2", "orig-queue-2", false)
	if err != nil || res.SessionID != "ses_transport" || res.Text != "transport reply" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if messageCalls.Load() != 0 {
		t.Fatalf("resume=false must not wait for the assistant turn: %d", messageCalls.Load())
	}
	var pb map[string]any
	if json.Unmarshal([]byte(syntheticBody), &pb) != nil || pb["resume"] != false {
		t.Fatalf("synthetic resume=false missing: %s", syntheticBody)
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
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	c.PollTimeout = 20 * time.Millisecond
	res, err := c.SyntheticReply(context.Background(), "x", "ses_1", "q-timeout", "r", true)
	if res != nil || !IsDeliveryUnknown(err) {
		t.Fatalf("res=%+v err=%v, expected unknown", res, err)
	}
	if syntheticCalls.Load() != 1 {
		t.Fatalf("synthetic POST must happen exactly once: %d", syntheticCalls.Load())
	}
}

func TestOpenCodeSyntheticReplyRejectsInvalidInput(t *testing.T) {
	c := NewOpenCodeClient("http://127.0.0.1:1", "opencode", "test-password")
	cases := []struct {
		name, text, session, key, replyTo string
	}{
		{"empty text", "  ", "ses_1", "q", "r"},
		{"empty session", "x", "", "q", "r"},
		{"invalid session", "x", "../x", "q", "r"},
		{"without reply-to", "x", "ses_1", "q", ""},
		{"invalid reply-to", "x", "ses_1", "q", "../r"},
		{"without idempotency", "x", "ses_1", "", "r"},
	}
	for _, tc := range cases {
		if _, err := c.SyntheticReply(context.Background(), tc.text, tc.session, tc.key, tc.replyTo, true); err == nil {
			t.Fatalf("%s: accepted", tc.name)
		}
	}
}

func TestOpenCodeSyntheticReplyInvalidAcceptanceUnknown(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"id":"msg_wrong"}}`))
	}))
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	_, err := c.SyntheticReply(context.Background(), "x", "ses_1", "q", "r", true)
	if !IsDeliveryUnknown(err) {
		t.Fatalf("expected unknown, got %v", err)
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
		// desc: next synthetic note, assistant (our turn), our synthetic. No idle.
		w.Write([]byte(`{"data":[{"id":"s2","type":"synthetic"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"partial"}]},{"id":"` + id + `","type":"synthetic"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	res, err := c.SyntheticReply(context.Background(), "hi", "ses_1", "q-noidle-synth", "r", true)
	if res != nil || !IsDeliveryUnknown(err) {
		t.Fatalf("res=%+v err=%v, expected unknown without a partial reply", res, err)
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
		// A foreign finished turn, our user ID nowhere.
		w.Write([]byte(`{"data":[{"id":"i9","type":"idle","outcome":"succeeded"},{"id":"a9","type":"assistant","content":[{"type":"text","text":"foreign"}]},{"id":"u9","type":"user"}],"cursor":{}}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.PollInterval = time.Millisecond
	c.PollTimeout = 30 * time.Millisecond
	res, err := c.Prompt(context.Background(), "hi", "sess-1", "q-foreign", testCreatedAt)
	if res != nil || !IsDeliveryUnknown(err) {
		t.Fatalf("res=%+v err=%v, expected unknown instead of a foreign result", res, err)
	}
}
