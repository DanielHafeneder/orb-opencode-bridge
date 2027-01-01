package bridge

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var bearerNonceCounter atomic.Int64

func bearerReq(t *testing.T, ts *httptest.Server, method, path, auth, body string, extra map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	n := bearerNonceCounter.Add(1)
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(time.Now().Unix(), 10))
	req.Header.Set(HeaderNonce, fmt.Sprintf("bearer-nonce-%08d-abcdefgh", n))
	for k, v := range extra {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func TestBearerHappyAndRoleLimits(t *testing.T) {
	ts, q, _ := newTestServer(t, testConfig(), nil)
	auth := "Bearer " + testMuseBearerToken
	code, _ := bearerReq(t, ts, "POST", "/webhook/muse", auth, `{"kind":"prompt","prompt":"task"}`, nil)
	mustCode(t, code, 202, "bearer token prompt")
	// OpenCode result via HMAC, then bearer claim
	oc := ocClient(ts)
	code2, _, _ := oc.Do(t.Context(), "POST", "/webhook/opencode", map[string]any{"kind": "result", "text": "done", "session_id": "ses-bearer-test"})
	mustCode(t, code2, 202, "opencode hmac still works")
	code, raw := bearerReq(t, ts, "POST", "/queue/claim", auth, `{"direction":"to_muse"}`, nil)
	mustCode(t, code, 200, "bearer token claim")
	if !strings.Contains(raw, "done") {
		t.Fatalf("claim without result: %s", raw)
	}
	// Forbidden: to_opencode claim, opencode route, admin
	code, _ = bearerReq(t, ts, "POST", "/queue/claim", auth, `{"direction":"to_opencode"}`, nil)
	mustCode(t, code, 403, "bearer token to_opencode")
	code, _ = bearerReq(t, ts, "POST", "/webhook/opencode", auth, `{"kind":"result","text":"x"}`, nil)
	mustCode(t, code, 403, "bearer token opencode route")
	code, _ = bearerReq(t, ts, "GET", "/queue", auth, `{}`, nil)
	mustCode(t, code, 404, "bearer token queue list")
	code, _ = bearerReq(t, ts, "GET", "/webhook/muse", auth, `{}`, nil)
	mustCode(t, code, 405, "bearer token wrong method")
	if len(q.List(DirToMuse, StatusPending, 10)) != 0 {
		t.Fatal("unexpected to_muse pending")
	}
}

func TestBearerRejectedAndNoDowngrade(t *testing.T) {
	ts, _, _ := newTestServer(t, testConfig(), nil)
	body := `{"kind":"prompt","prompt":"x"}`
	cases := []struct {
		name, auth string
		extra      map[string]string
	}{
		{"missing", "", nil},
		{"wrong", "Bearer wrong-bearer-token-0123456789abcdef-XYZ_xyz", nil},
		{"opencode-secret-as-bearer", "Bearer " + testOpenCodeSecret, nil},
		{"muse-hmac-as-bearer", "Bearer " + testSecret, nil},
		{"basic", "Basic " + testMuseBearerToken, nil},
		{"without-nonce", "Bearer " + testMuseBearerToken, map[string]string{HeaderNonce: ""}},
		{"without-ts", "Bearer " + testMuseBearerToken, map[string]string{HeaderTimestamp: ""}},
		{"old-ts", "Bearer " + testMuseBearerToken, map[string]string{HeaderTimestamp: "1000000000"}},
	}
	for _, c := range cases {
		code, raw := bearerReq(t, ts, "POST", "/webhook/muse", c.auth, body, c.extra)
		mustCode(t, code, 401, c.name)
		if strings.Contains(raw, testMuseBearerToken) {
			t.Fatalf("%s: token in response", c.name)
		}
	}
	// No downgrade: wrong bearer token plus a valid HMAC signature => 401.
	nonce := "downgrade-nonce-12345678"
	tsUnix := time.Now().Unix()
	sig := SignRequest(testSecret, "POST", "/webhook/muse", tsUnix, nonce, []byte(body))
	code, _ := bearerReq(t, ts, "POST", "/webhook/muse", "Bearer wrong-bearer-token-0123456789abcdef-XYZ_xyz", body,
		map[string]string{HeaderNonce: nonce, HeaderTimestamp: strconv.FormatInt(tsUnix, 10), HeaderSignature: sig})
	mustCode(t, code, 401, "no downgrade with wrong bearer token and HMAC")
	// Mixed: valid bearer token plus a signature header => 401.
	code, _ = bearerReq(t, ts, "POST", "/webhook/muse", "Bearer "+testMuseBearerToken, body,
		map[string]string{HeaderSignature: sig})
	mustCode(t, code, 401, "mixed auth")
	// Replay: the same nonce twice => the second one gets 401.
	extra := map[string]string{HeaderNonce: "replay-nonce-1234567890"}
	code, _ = bearerReq(t, ts, "POST", "/webhook/muse", "Bearer "+testMuseBearerToken, body, extra)
	mustCode(t, code, 202, "bearer token first use")
	code, _ = bearerReq(t, ts, "POST", "/webhook/muse", "Bearer "+testMuseBearerToken, body, extra)
	mustCode(t, code, 401, "bearer token replay")
}

func TestBearerConfigValidation(t *testing.T) {
	base := func() *Config { return testConfig() }
	for _, tok := range []string{"", "short", strings.Repeat("a", 42), strings.Repeat("a", 43) + "!", " " + strings.Repeat("a", 50)} {
		c := base()
		c.MuseBearerToken = tok
		if err := c.Validate(); err == nil {
			t.Fatalf("token %q accepted", tok)
		} else if len(tok) > 20 && strings.Contains(err.Error(), tok) {
			t.Fatal("token in error message")
		}
	}
	c2 := base()
	c2.MuseSecret = testMuseBearerToken
	if err := c2.Validate(); err == nil {
		t.Fatal("token == Muse HMAC accepted")
	}
	c2 = base()
	c2.OpenCodeSecret = testMuseBearerToken
	if err := c2.Validate(); err == nil {
		t.Fatal("token == OpenCode HMAC accepted")
	}
	c := base()
	c.OpenCodeURL = "http://127.0.0.1:4096"
	c.OpenCodePass = testMuseBearerToken
	if err := c.Validate(); err == nil {
		t.Fatal("token == OpenCode password accepted")
	}
	if err := CheckBearerToken(testMuseBearerToken, "Bearer "+testMuseBearerToken); err != nil {
		t.Fatal(err)
	}
	if err := CheckBearerToken("", "Bearer x"); err == nil {
		t.Fatal("empty configured token accepted")
	}
}

func TestBearerNotInLogs(t *testing.T) {
	var buf bytes.Buffer
	cfg := testConfig()
	q, _ := NewQueue(":memory:", cfg.MaxQueueItems)
	srv := NewServer(cfg, q, nil, slog.New(slog.NewTextHandler(&buf, nil)))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	bearerReq(t, ts, "POST", "/webhook/muse", "Bearer "+testMuseBearerToken, `{"kind":"prompt","prompt":"secret-marker"}`, nil)
	bearerReq(t, ts, "POST", "/webhook/muse", "Bearer wrong-"+testMuseBearerToken, `{"kind":"prompt","prompt":"secret-marker"}`, nil)
	if strings.Contains(buf.String(), testMuseBearerToken) || strings.Contains(buf.String(), "secret-marker") {
		t.Fatalf("token/prompt in log: %s", buf.String())
	}
}

// Persistent nonce store error: the bearer request is rejected
// fail-closed (401), nothing is queued, and subsequent requests
// stay rejected too (no continued operation without replay protection).
func TestBearerNonceStoreFailureFailClosed(t *testing.T) {
	cfg := testConfig()
	q, err := NewQueue(":memory:", cfg.MaxQueueItems)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewNonceStore(filepath.Join(t.TempDir(), "nonces.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	real := store.file
	store.file = &faultyFile{inner: real, syncErr: errInjected}
	srv := NewServerWithNonceStore(cfg, q, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), store)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	auth := "Bearer " + testMuseBearerToken
	body := `{"kind":"prompt","prompt":"must-not-arrive"}`
	code, _ := bearerReq(t, ts, "POST", "/webhook/muse", auth, body, nil)
	mustCode(t, code, 401, "bearer token nonce store error")
	// Permanently fail-closed, even if the handle were good again.
	store.file = real
	code, _ = bearerReq(t, ts, "POST", "/webhook/muse", auth, body, nil)
	mustCode(t, code, 401, "bearer token nonce store error")
	if n := len(q.List(DirToOpenCode, StatusPending, 10)); n != 0 {
		t.Fatalf("%d messages queued despite nonce store error", n)
	}
}
