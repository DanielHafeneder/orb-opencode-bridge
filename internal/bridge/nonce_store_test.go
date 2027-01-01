package bridge

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Replay across a restart: the same signed request is still
// rejected after closing/reopening the store.
func TestNonceReplaySurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonces.jsonl")
	body := []byte(`{"kind":"prompt","prompt":"hi"}`)
	ts := time.Now().Unix()
	nonce := "nonce-restart-123456"
	sig := SignRequest(testSecret, "POST", "/webhook/muse", ts, nonce, body)

	store1, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	v1 := NewVerifierWithStore(RoleMuse, testSecret, 5*time.Minute, store1)
	if err := v1.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), nonce, sig, body); err != nil {
		t.Fatal(err)
	}
	store1.Close()

	store2, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	v2 := NewVerifierWithStore(RoleMuse, testSecret, 5*time.Minute, store2)
	if err := v2.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), nonce, sig, body); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay after restart not rejected: %v", err)
	}
	// Another role, same nonce, own secret: allowed (separated).
	ocSig := SignRequest(testOpenCodeSecret, "POST", "/webhook/opencode", ts, nonce, body)
	vOC := NewVerifierWithStore(RoleOpenCode, testOpenCodeSecret, 5*time.Minute, store2)
	if err := vOC.VerifyRequest("POST", "/webhook/opencode", strconv.FormatInt(ts, 10), nonce, ocSig, body); err != nil {
		t.Fatalf("same nonce of another role rejected: %v", err)
	}
	// The file contains neither the nonce nor the secret in plaintext.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), nonce) || strings.Contains(string(raw), testSecret) {
		t.Fatalf("nonce/secret in plaintext in file: %s", raw)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file permissions wrong: %v %v", st.Mode(), err)
	}
}

// A wrong signature burns no nonce persistently either.
func TestNonceBadSignatureDoesNotBurnPersistentNonce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonces.jsonl")
	store, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	v := NewVerifierWithStore(RoleMuse, testSecret, 5*time.Minute, store)
	ts := time.Now().Unix()
	nonce := "nonce-victim-persist-1"
	if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), nonce, "sha256=wrong", []byte("x")); err == nil {
		t.Fatal("wrong signature accepted")
	}
	sig := SignRequest(testSecret, "POST", "/webhook/muse", ts, nonce, []byte("x"))
	if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), nonce, sig, []byte("x")); err != nil {
		t.Fatalf("real request after a failed attempt rejected: %v", err)
	}
}

// Expired entries are removed on load, and the nonce
// may be used again afterwards (with a new timestamp).
func TestNonceStorePrunesExpiredOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonces.jsonl")
	store, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	seen, err := store.Consume(RoleMuse, "nonce-old-123456789", now.Add(-time.Minute), now)
	if err != nil || seen {
		t.Fatalf("consume old: seen=%v err=%v", seen, err)
	}
	store.Close()
	store2, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if store2.Count() != 0 {
		t.Fatalf("expired entry not removed: %d", store2.Count())
	}
	seen, err = store2.Consume(RoleMuse, "nonce-old-123456789", now.Add(5*time.Minute), now)
	if err != nil || seen {
		t.Fatalf("nonce not free again after expiry: seen=%v err=%v", seen, err)
	}
}

// A corrupted complete line = startup error without content;
// a torn final line = crash remnant, gets truncated.
func TestNonceStoreCorruptAndTornLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nonces.jsonl")
	store, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := store.Consume(RoleMuse, "nonce-good-12345678", now.Add(5*time.Minute), now); err != nil {
		t.Fatal(err)
	}
	store.Close()
	// Torn final line without a newline.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"h":"half`)
	f.Close()
	store2, err := NewNonceStore(path)
	if err != nil {
		t.Fatalf("crash remnant not tolerated: %v", err)
	}
	if store2.Count() != 1 {
		t.Fatalf("valid entry lost: %d", store2.Count())
	}
	store2.Close()
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "half") {
		t.Fatalf("crash remnant not truncated: %s", raw)
	}
	// Complete corrupted line with a newline.
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("broken-marker-line\n")
	f.Close()
	if _, err := NewNonceStore(path); err == nil {
		t.Fatal("corrupted line silently ignored")
	} else if strings.Contains(err.Error(), "broken-marker") {
		t.Fatalf("error message contains file content: %v", err)
	}
}

// HTTP level: replay of the same signed request after a server
// restart (new server + new store, same file) gets 401.
func TestServerReplayRejectedAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonces.jsonl")
	cfg := testConfig()
	body := []byte(`{"kind":"event","text":"hi"}`)
	ts := time.Now().Unix()
	nonce := "nonce-http-restart-12"
	sig := SignRequest(testOpenCodeSecret, "POST", "/webhook/opencode", ts, nonce, body)
	do := func() int {
		store, err := NewNonceStore(path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		q, err := NewQueue(":memory:", 100)
		if err != nil {
			t.Fatal(err)
		}
		srv := NewServerWithNonceStore(cfg, q, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), store)
		hts := httptest.NewServer(srv.Handler())
		defer hts.Close()
		req, _ := http.NewRequest(http.MethodPost, hts.URL+"/webhook/opencode", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
		req.Header.Set(HeaderNonce, nonce)
		req.Header.Set(HeaderSignature, sig)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if code := do(); code != http.StatusAccepted {
		t.Fatalf("first request: HTTP %d", code)
	}
	if code := do(); code != http.StatusUnauthorized {
		t.Fatalf("replay after restart: HTTP %d instead of 401", code)
	}
}
