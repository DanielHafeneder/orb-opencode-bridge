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

// Replay ueber Neustart: dieselbe signierte Anfrage wird nach
// Schliessen/Wiedereroeffnen des Stores weiterhin abgelehnt.
func TestNonceReplaySurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonces.jsonl")
	body := []byte(`{"kind":"prompt","prompt":"hi"}`)
	ts := time.Now().Unix()
	nonce := "nonce-restart-123456"
	sig := SignRequest(testSecret, "POST", "/webhook/orb", ts, nonce, body)

	store1, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	v1 := NewVerifierWithStore(RoleClaude, testSecret, 5*time.Minute, store1)
	if err := v1.VerifyRequest("POST", "/webhook/orb", strconv.FormatInt(ts, 10), nonce, sig, body); err != nil {
		t.Fatal(err)
	}
	store1.Close()

	store2, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	v2 := NewVerifierWithStore(RoleClaude, testSecret, 5*time.Minute, store2)
	if err := v2.VerifyRequest("POST", "/webhook/orb", strconv.FormatInt(ts, 10), nonce, sig, body); !errors.Is(err, ErrReplay) {
		t.Fatalf("Replay nach Neustart nicht abgelehnt: %v", err)
	}
	// Andere Rolle, gleiche Nonce, eigenes Secret: erlaubt (getrennt).
	ocSig := SignRequest(testOpenCodeSecret, "POST", "/webhook/opencode", ts, nonce, body)
	vOC := NewVerifierWithStore(RoleOpenCode, testOpenCodeSecret, 5*time.Minute, store2)
	if err := vOC.VerifyRequest("POST", "/webhook/opencode", strconv.FormatInt(ts, 10), nonce, ocSig, body); err != nil {
		t.Fatalf("gleiche Nonce anderer Rolle abgelehnt: %v", err)
	}
	// Datei enthaelt weder Nonce noch Secret im Klartext.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), nonce) || strings.Contains(string(raw), testSecret) {
		t.Fatalf("Nonce/Secret im Klartext in Datei: %s", raw)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("Dateirechte falsch: %v %v", st.Mode(), err)
	}
}

// Falsche Signatur verbrennt auch persistent keine Nonce.
func TestNonceBadSignatureDoesNotBurnPersistentNonce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonces.jsonl")
	store, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	v := NewVerifierWithStore(RoleClaude, testSecret, 5*time.Minute, store)
	ts := time.Now().Unix()
	nonce := "nonce-opfer-persist-1"
	if err := v.VerifyRequest("POST", "/webhook/orb", strconv.FormatInt(ts, 10), nonce, "sha256=falsch", []byte("x")); err == nil {
		t.Fatal("falsche Signatur akzeptiert")
	}
	sig := SignRequest(testSecret, "POST", "/webhook/orb", ts, nonce, []byte("x"))
	if err := v.VerifyRequest("POST", "/webhook/orb", strconv.FormatInt(ts, 10), nonce, sig, []byte("x")); err != nil {
		t.Fatalf("echter Request nach Fehlversuch abgelehnt: %v", err)
	}
}

// Abgelaufene Eintraege werden beim Laden entfernt und die Nonce
// darf danach (mit neuem Timestamp) wieder verwendet werden.
func TestNonceStorePrunesExpiredOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonces.jsonl")
	store, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	seen, err := store.Consume(RoleClaude, "nonce-alt-123456789", now.Add(-time.Minute), now)
	if err != nil || seen {
		t.Fatalf("Consume alt: seen=%v err=%v", seen, err)
	}
	store.Close()
	store2, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if store2.Count() != 0 {
		t.Fatalf("abgelaufener Eintrag nicht entfernt: %d", store2.Count())
	}
	seen, err = store2.Consume(RoleClaude, "nonce-alt-123456789", now.Add(5*time.Minute), now)
	if err != nil || seen {
		t.Fatalf("Nonce nach Ablauf nicht wieder frei: seen=%v err=%v", seen, err)
	}
}

// Beschaedigte vollstaendige Zeile = Startfehler ohne Inhalt;
// abgerissene letzte Zeile = Crash-Rest, wird gekuerzt.
func TestNonceStoreCorruptAndTornLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nonces.jsonl")
	store, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := store.Consume(RoleClaude, "nonce-gut-123456789", now.Add(5*time.Minute), now); err != nil {
		t.Fatal(err)
	}
	store.Close()
	// Abgerissene letzte Zeile ohne Newline.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"h":"halb`)
	f.Close()
	store2, err := NewNonceStore(path)
	if err != nil {
		t.Fatalf("Crash-Rest nicht toleriert: %v", err)
	}
	if store2.Count() != 1 {
		t.Fatalf("gueltiger Eintrag verloren: %d", store2.Count())
	}
	store2.Close()
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "halb") {
		t.Fatalf("Crash-Rest nicht gekuerzt: %s", raw)
	}
	// Vollstaendige beschaedigte Zeile mit Newline.
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("kaputt-marker-zeile\n")
	f.Close()
	if _, err := NewNonceStore(path); err == nil {
		t.Fatal("beschaedigte Zeile still ignoriert")
	} else if strings.Contains(err.Error(), "kaputt-marker") {
		t.Fatalf("Fehlermeldung enthaelt Dateiinhalt: %v", err)
	}
}

// HTTP-Ebene: Replay derselben signierten Anfrage nach Server-
// Neustart (neuer Server + neuer Store, gleiche Datei) wird 401.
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
		t.Fatalf("erster Request: HTTP %d", code)
	}
	if code := do(); code != http.StatusUnauthorized {
		t.Fatalf("Replay nach Neustart: HTTP %d statt 401", code)
	}
}
