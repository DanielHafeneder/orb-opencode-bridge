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
	code, _ := bearerReq(t, ts, "POST", "/webhook/orb", auth, `{"kind":"prompt","prompt":"Aufgabe"}`, nil)
	mustCode(t, code, 202, "bearer orb")
	// OpenCode-Ergebnis per HMAC, dann bearer claim/ack
	oc := ocClient(ts)
	code2, _, _ := oc.Do(t.Context(), "POST", "/webhook/opencode", map[string]any{"kind": "result", "text": "fertig", "session_id": "ses-bearer-test"})
	mustCode(t, code2, 202, "opencode hmac weiter")
	code, raw := bearerReq(t, ts, "POST", "/queue/claim", auth, `{"direction":"to_orb"}`, nil)
	mustCode(t, code, 200, "bearer claim")
	if !strings.Contains(raw, "fertig") {
		t.Fatalf("claim ohne Ergebnis: %s", raw)
	}
	// Verboten: to_opencode claim, opencode route, admin
	code, _ = bearerReq(t, ts, "POST", "/queue/claim", auth, `{"direction":"to_opencode"}`, nil)
	mustCode(t, code, 403, "bearer claim to_opencode")
	code, _ = bearerReq(t, ts, "POST", "/webhook/opencode", auth, `{"kind":"result","text":"x"}`, nil)
	mustCode(t, code, 403, "bearer opencode route")
	code, _ = bearerReq(t, ts, "GET", "/queue", auth, `{}`, nil)
	mustCode(t, code, 404, "bearer admin queue list")
	code, _ = bearerReq(t, ts, "GET", "/webhook/orb", auth, `{}`, nil)
	mustCode(t, code, 405, "bearer falsche Methode")
	if len(q.List(DirToOrb, StatusPending, 10)) != 0 {
		t.Fatal("unerwartete to_orb pending")
	}
}

func TestBearerRejectedAndNoDowngrade(t *testing.T) {
	ts, _, _ := newTestServer(t, testConfig(), nil)
	body := `{"kind":"prompt","prompt":"x"}`
	cases := []struct {
		name, auth string
		extra      map[string]string
	}{
		{"fehlend", "", nil},
		{"falsch", "Bearer falsches-token-0123456789abcdef-XYZ_abc", nil},
		{"opencode-secret-als-bearer", "Bearer " + testOpenCodeSecret, nil},
		{"muse-hmac-als-bearer", "Bearer " + testSecret, nil},
		{"basic", "Basic " + testMuseBearerToken, nil},
		{"ohne-nonce", "Bearer " + testMuseBearerToken, map[string]string{HeaderNonce: ""}},
		{"ohne-ts", "Bearer " + testMuseBearerToken, map[string]string{HeaderTimestamp: ""}},
		{"alt-ts", "Bearer " + testMuseBearerToken, map[string]string{HeaderTimestamp: "1000000000"}},
	}
	for _, c := range cases {
		code, raw := bearerReq(t, ts, "POST", "/webhook/orb", c.auth, body, c.extra)
		mustCode(t, code, 401, c.name)
		if strings.Contains(raw, testMuseBearerToken) {
			t.Fatalf("%s: Token in Antwort", c.name)
		}
	}
	// Kein Downgrade: falscher Bearer + gueltige HMAC-Signatur => 401.
	nonce := "downgrade-nonce-12345678"
	tsUnix := time.Now().Unix()
	sig := SignRequest(testSecret, "POST", "/webhook/orb", tsUnix, nonce, []byte(body))
	code, _ := bearerReq(t, ts, "POST", "/webhook/orb", "Bearer falsches-token-0123456789abcdef-XYZ_abc", body,
		map[string]string{HeaderNonce: nonce, HeaderTimestamp: strconv.FormatInt(tsUnix, 10), HeaderSignature: sig})
	mustCode(t, code, 401, "kein Downgrade falscher Bearer + HMAC")
	// Gemischt: gueltiger Bearer + Signatur-Header => 401.
	code, _ = bearerReq(t, ts, "POST", "/webhook/orb", "Bearer "+testMuseBearerToken, body,
		map[string]string{HeaderSignature: sig})
	mustCode(t, code, 401, "gemischte Auth")
	// Replay: gleiche Nonce zweimal => zweites 401.
	extra := map[string]string{HeaderNonce: "replay-nonce-1234567890"}
	code, _ = bearerReq(t, ts, "POST", "/webhook/orb", "Bearer "+testMuseBearerToken, body, extra)
	mustCode(t, code, 202, "bearer erste")
	code, _ = bearerReq(t, ts, "POST", "/webhook/orb", "Bearer "+testMuseBearerToken, body, extra)
	mustCode(t, code, 401, "bearer replay")
}

func TestBearerConfigValidation(t *testing.T) {
	base := func() *Config { return testConfig() }
	for _, tok := range []string{"", "kurz", strings.Repeat("a", 42), strings.Repeat("a", 43) + "!", " " + strings.Repeat("a", 50)} {
		c := base()
		c.MuseBearerToken = tok
		if err := c.Validate(); err == nil {
			t.Fatalf("Token %q akzeptiert", tok)
		} else if len(tok) > 20 && strings.Contains(err.Error(), tok) {
			t.Fatal("Token in Fehlermeldung")
		}
	}
	c2 := base()
	c2.ClaudeSecret = testMuseBearerToken
	if err := c2.Validate(); err == nil {
		t.Fatal("Token == Muse-HMAC akzeptiert")
	}
	c2 = base()
	c2.OpenCodeSecret = testMuseBearerToken
	if err := c2.Validate(); err == nil {
		t.Fatal("Token == OpenCode-HMAC akzeptiert")
	}
	c := base()
	c.OpenCodeURL = "http://127.0.0.1:4096"
	c.OpenCodePass = testMuseBearerToken
	if err := c.Validate(); err == nil {
		t.Fatal("Token == OpenCode-Passwort akzeptiert")
	}
	if err := CheckBearerToken(testMuseBearerToken, "Bearer "+testMuseBearerToken); err != nil {
		t.Fatal(err)
	}
	if err := CheckBearerToken("", "Bearer x"); err == nil {
		t.Fatal("leeres konfiguriertes Token akzeptiert")
	}
}

func TestBearerNotInLogs(t *testing.T) {
	var buf bytes.Buffer
	cfg := testConfig()
	q, _ := NewQueue(":memory:", cfg.MaxQueueItems)
	srv := NewServer(cfg, q, nil, slog.New(slog.NewTextHandler(&buf, nil)))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	bearerReq(t, ts, "POST", "/webhook/orb", "Bearer "+testMuseBearerToken, `{"kind":"prompt","prompt":"geheim-marker"}`, nil)
	bearerReq(t, ts, "POST", "/webhook/orb", "Bearer falsch-"+testMuseBearerToken, `{"kind":"prompt","prompt":"geheim-marker"}`, nil)
	if strings.Contains(buf.String(), testMuseBearerToken) || strings.Contains(buf.String(), "geheim-marker") {
		t.Fatalf("Token/Prompt im Log: %s", buf.String())
	}
}

// Persistenter Nonce-Store-Fehler: Bearer-Request wird fail-closed
// abgelehnt (401), nichts wird gequeued, auch nachfolgende Requests
// bleiben abgelehnt (kein Weiterbetrieb ohne Replay-Schutz).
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
	body := `{"kind":"prompt","prompt":"darf-nicht-ankommen"}`
	code, _ := bearerReq(t, ts, "POST", "/webhook/orb", auth, body, nil)
	mustCode(t, code, 401, "bearer bei Nonce-Store-Fehler")
	// Dauerhaft fail-closed, auch wenn das Handle wieder gut waere.
	store.file = real
	code, _ = bearerReq(t, ts, "POST", "/webhook/orb", auth, body, nil)
	mustCode(t, code, 401, "bearer nach Nonce-Store-Fehler")
	if n := len(q.List(DirToOpenCode, StatusPending, 10)); n != 0 {
		t.Fatalf("%d Nachrichten trotz Nonce-Store-Fehler gequeued", n)
	}
}
