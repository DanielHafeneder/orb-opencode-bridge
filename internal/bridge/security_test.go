package bridge

// Role separation Muse vs. OpenCode: each role may use only its own
// routes/directions. These tests are the security specification.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
		t.Fatalf("%s: HTTP %d, expected %d", what, got, want)
	}
}

// Muse can send tasks, OpenCode results; Muse claims and acks/nacks.
func TestRoleHappyPaths(t *testing.T) {
	ts, q, muse := newTestServer(t, testConfig(), nil)
	oc := ocClient(ts)
	ctx := context.Background()

	code, _, err := muse.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "Task"})
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, code, http.StatusAccepted, "Muse send task")

	code, _, err = oc.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Result", "session_id": "ses-security-test"})
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, code, http.StatusAccepted, "OpenCode send result")

	code, raw, err := muse.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToMuse})
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, code, http.StatusOK, "Muse claim to_muse")
	var claim struct {
		Item *Item `json:"item"`
	}
	if err := json.Unmarshal(raw, &claim); err != nil || claim.Item == nil {
		t.Fatalf("claim response: %v %s", err, raw)
	}
	// Nack requeues; a fresh claim plus ack completes it.
	code, _, _ = muse.Do(ctx, http.MethodPost, "/queue/nack",
		map[string]any{"id": claim.Item.ID, "error": "later"})
	mustCode(t, code, http.StatusOK, "Muse nack to_muse")
	code, _, _ = muse.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToMuse})
	mustCode(t, code, http.StatusOK, "Muse re-claim to_muse")
	code, _, _ = muse.Do(ctx, http.MethodPost, "/queue/ack",
		map[string]any{"id": claim.Item.ID})
	mustCode(t, code, http.StatusOK, "Muse ack to_muse")
	if got := q.List(DirToMuse, StatusPending, 10); len(got) != 0 {
		t.Fatalf("to_muse not empty: %+v", got)
	}
}

// Muse can neither claim nor ack/nack to_opencode, nor forge
// OpenCode events.
func TestMuseCannotTouchToOpenCodeOrForgeEvents(t *testing.T) {
	ts, q, muse := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	code, raw, _ := muse.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "secret"})
	mustCode(t, code, http.StatusAccepted, "create task")
	var queued struct {
		Queued string `json:"queued"`
	}
	if err := json.Unmarshal(raw, &queued); err != nil || queued.Queued == "" {
		t.Fatalf("queued ID missing: %s", raw)
	}

	code, _, _ = muse.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToOpenCode})
	mustCode(t, code, http.StatusForbidden, "Muse claim to_opencode")

	code, _, _ = muse.Do(ctx, http.MethodPost, "/queue/ack",
		map[string]any{"id": queued.Queued})
	mustCode(t, code, http.StatusForbidden, "Muse ack to_opencode ID")

	code, _, _ = muse.Do(ctx, http.MethodPost, "/queue/nack",
		map[string]any{"id": queued.Queued, "error": "x"})
	mustCode(t, code, http.StatusForbidden, "Muse nack to_opencode ID")

	// Message unchanged and still pending.
	it, err := q.Get(queued.Queued)
	if err != nil || it.Status != StatusPending || it.Attempts != 0 {
		t.Fatalf("to_opencode was tampered with: %+v err=%v", it, err)
	}

	// Forge an event: Muse secret on the OpenCode route -> 403.
	code, _, _ = muse.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "forged"})
	mustCode(t, code, http.StatusForbidden, "Muse forges OpenCode event")
	if got := q.List(DirToMuse, StatusPending, 10); len(got) != 0 {
		t.Fatalf("forged event in queue: %+v", got)
	}
	_ = ts
}

// OpenCode cannot submit tasks on behalf of Muse and cannot
// claim or confirm anything.
func TestOpenCodeCannotSubmitTasksOrClaim(t *testing.T) {
	ts, q, _ := newTestServer(t, testConfig(), nil)
	oc := ocClient(ts)
	ctx := context.Background()

	code, _, _ := oc.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "on behalf of Muse"})
	mustCode(t, code, http.StatusForbidden, "OpenCode submit task")
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 0 {
		t.Fatalf("OpenCode task in queue: %+v", got)
	}
	for _, path := range []string{"/queue/claim", "/queue/ack", "/queue/nack"} {
		body := map[string]any{"direction": DirToMuse, "id": "x"}
		code, _, _ = oc.Do(ctx, http.MethodPost, path, body)
		mustCode(t, code, http.StatusForbidden, "OpenCode "+path)
	}
}

// Wrong secrets, stale timestamps, and reused nonces.
func TestWrongSecretStaleAndReplayOverHTTP(t *testing.T) {
	ts, _, _ := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	bad := NewClient(ts.URL, "completely-wrong-secret-with-32-chars!!")
	code, _, _ := bad.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "x"})
	mustCode(t, code, http.StatusUnauthorized, "wrong secret")

	// Manually signed request: accepted once, replay rejected,
	// stale timestamp rejected, signature for another route rejected.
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
	sig := SignRequest(testSecret, "POST", "/webhook/muse", now, "nonce-http-replay-1", body)
	mustCode(t, send(now, "nonce-http-replay-1", "/webhook/muse", sig), http.StatusAccepted, "first request")
	mustCode(t, send(now, "nonce-http-replay-1", "/webhook/muse", sig), http.StatusUnauthorized, "replay with same nonce")

	old := time.Now().Add(-10 * time.Minute).Unix()
	sigOld := SignRequest(testSecret, "POST", "/webhook/muse", old, "nonce-http-old-12345", body)
	mustCode(t, send(old, "nonce-http-old-12345", "/webhook/muse", sigOld), http.StatusUnauthorized, "stale timestamp")

	// Replaying a signature for /webhook/muse on /queue/claim -> 401
	// (method and target are part of the signed data).
	sigCross := SignRequest(testSecret, "POST", "/webhook/muse", now, "nonce-http-cross-123", body)
	mustCode(t, send(now, "nonce-http-cross-123", "/queue/claim", sigCross), http.StatusUnauthorized, "cross-route replay")

	// Legacy signature schema without method/target -> 401.
	mac := hmac.New(sha256.New, []byte(testSecret))
	fmt.Fprintf(mac, "%d.%s.", now, "nonce-http-legacy-12")
	mac.Write(body)
	sigLegacy := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	mustCode(t, send(now, "nonce-http-legacy-12", "/webhook/muse", sigLegacy), http.StatusUnauthorized, "legacy signature")
}

// Invalid directions, parameters, fields, and query strings.
func TestInvalidDirectionsParamsAndPayloads(t *testing.T) {
	ts, _, muse := newTestServer(t, testConfig(), nil)
	oc := ocClient(ts)
	ctx := context.Background()

	for _, dir := range []string{"", "garbage", "TO_MUSE", "to_muse ", "../to_muse"} {
		code, _, _ := muse.Do(ctx, http.MethodPost, "/queue/claim",
			map[string]any{"direction": dir})
		mustCode(t, code, http.StatusBadRequest, "claim direction="+dir)
	}
	// Query parameters are not allowed on a protected route.
	code, _, _ := muse.Do(ctx, http.MethodPost, "/queue/claim?direction=to_opencode",
		map[string]any{"direction": DirToMuse})
	mustCode(t, code, http.StatusBadRequest, "query parameter")
	// Unknown fields (smuggling) are not allowed.
	code, _, _ = muse.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "x", "tools": []string{"bash"}})
	mustCode(t, code, http.StatusBadRequest, "unknown field tools")
	code, _, _ = muse.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToMuse, "admin": true})
	mustCode(t, code, http.StatusBadRequest, "unknown field admin")
	// Wrong kinds / internal kinds cannot be forged.
	code, _, _ = oc.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "opencode_result", "text": "x"})
	mustCode(t, code, http.StatusBadRequest, "external kind opencode_result")
	code, _, _ = muse.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "event", "prompt": "x"})
	mustCode(t, code, http.StatusBadRequest, "kind event on Muse route")
	// Foreign session ID is not allowed.
	code, _, _ = muse.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "x", "session_id": "foreign-session"})
	mustCode(t, code, http.StatusForbidden, "foreign session_id")
	// Lease outside the allowed bounds.
	code, _, _ = muse.Do(ctx, http.MethodPost, "/queue/claim",
		map[string]any{"direction": DirToMuse, "lease_seconds": 99999})
	mustCode(t, code, http.StatusBadRequest, "lease too large")
}

// Config: separate secrets are required, OpenCode loopback:4096 only,
// bridge loopback only; production 8787, integration tests 20000-29999.
func TestConfigRoleSecretsAndLoopbackOnly(t *testing.T) {
	base := func() *Config {
		cfg := testConfig()
		cfg.MaxBodyBytes = 1024
		cfg.MaxQueueItems = 100
		cfg.MaxAttempts = 3
		cfg.RatePerMinute = 120
		return cfg
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	c := base()
	c.OpenCodeSecret = c.MuseSecret
	if err := c.Validate(); err == nil {
		t.Fatal("identical role secrets accepted")
	}
	c = base()
	c.OpenCodeSecret = ""
	if err := c.Validate(); err == nil {
		t.Fatal("missing OpenCode secret accepted")
	}
	for _, u := range []string{
		"http://192.168.1.10:4096", "http://127.0.0.1:8080",
		"https://127.0.0.1:4096", "http://host.docker.internal:4096",
		"http://127.0.0.1:4096/admin", "http://127.0.0.1:4096?x=1",
	} {
		c = base()
		c.OpenCodeURL = u
		if err := c.Validate(); err == nil {
			t.Fatalf("OPENCODE_URL %q accepted", u)
		}
	}
	c = base()
	c.OpenCodeURL = "http://127.0.0.1:4096"
	if err := c.Validate(); err == nil {
		t.Fatal("OPENCODE_URL without password accepted")
	}
	c.OpenCodePass = "test-password"
	if err := c.Validate(); err != nil {
		t.Fatalf("valid OPENCODE_URL with password rejected: %v", err)
	}
	for _, port := range []int{4096, 9999, 19999, 30000, 0, -1} {
		c = base()
		c.Port = port
		if err := c.Validate(); err == nil {
			t.Fatalf("invalid bridge port %d accepted", port)
		}
	}
	for _, port := range []int{20000, 23456, 29999} {
		c = base()
		c.Port = port
		if err := c.Validate(); err != nil {
			t.Fatalf("integration test port %d rejected: %v", port, err)
		}
	}
	c = base()
	c.Host = "0.0.0.0"
	if err := c.Validate(); err == nil {
		t.Fatal("0.0.0.0 bind accepted")
	}
}

// Two consecutive JSON objects in the same request are
// rejected (the second decode must return io.EOF, not dec.More()).
func TestTwoJSONObjectsRejected(t *testing.T) {
	ts, q, muse := newTestServer(t, testConfig(), nil)
	_ = muse
	for i, body := range []string{
		`{"kind":"prompt","prompt":"one"}{"kind":"prompt","prompt":"two"}`,
		`{"kind":"prompt","prompt":"one"} {"x":1}`,
		`{"kind":"prompt","prompt":"one"} trailing`,
		`{"kind":"prompt","prompt":"one"}123`,
	} {
		now := time.Now().Unix()
		nonce := "nonce-double-json-" + strconv.Itoa(i) + "-abcdefghij"
		sig := SignRequest(testSecret, "POST", "/webhook/muse", now, nonce, []byte(body))
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/webhook/muse", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderTimestamp, strconv.FormatInt(now, 10))
		req.Header.Set(HeaderNonce, nonce)
		req.Header.Set(HeaderSignature, sig)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		mustCode(t, resp.StatusCode, http.StatusBadRequest, "two JSON objects: "+body)
	}
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 0 {
		t.Fatalf("rejected double JSON queued anyway: %+v", got)
	}
	// Directly at the decodeStrict level, including a valid single object.
	var p payload
	if err := decodeStrict([]byte(`{"kind":"prompt","prompt":"x"}`), &p); err != nil {
		t.Fatalf("valid single object rejected: %v", err)
	}
	if err := decodeStrict([]byte(`{"kind":"prompt"}{"kind":"prompt"}`), &p); err == nil {
		t.Fatal("decodeStrict accepts two objects")
	}
}

// Logs contain neither prompts, replies/texts, nor secrets.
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
	muse := NewClient(ts.URL, testSecret)
	oc := ocClient(ts)
	ctx := context.Background()
	const promptMark = "PROMPT-MARKER-SECRET-12345"
	const answerMark = "ANSWER-MARKER-SECRET-67890"
	if code, _, _ := muse.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": promptMark}); code != http.StatusAccepted {
		t.Fatalf("task: HTTP %d", code)
	}
	if code, _, _ := oc.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": answerMark, "session_id": "ses-security-test"}); code != http.StatusAccepted {
		t.Fatalf("result: HTTP %d", code)
	}
	// Log error paths too: wrong role plus wrong secret.
	muse.Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": answerMark, "session_id": "ses-security-test"})
	bad := NewClient(ts.URL, "wrong-secret-with-32-character-length!")
	bad.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": promptMark})
	logs := buf.String()
	for _, banned := range []string{promptMark, answerMark, testSecret, testOpenCodeSecret} {
		if strings.Contains(logs, banned) {
			t.Fatalf("log contains banned content %q:\n%s", banned, logs)
		}
	}
}
