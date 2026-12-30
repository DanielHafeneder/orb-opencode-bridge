package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type faultyFile struct {
	inner        logFile
	failContains string // nur Writes mit diesem Inhalt fehlschlagen lassen
	writeErr     error
	partial      bool
	syncErr      error
	closeErr     error
}

func (f *faultyFile) Write(p []byte) (int, error) {
	if f.failContains != "" && strings.Contains(string(p), f.failContains) {
		return 0, errInjected
	}
	if f.partial {
		n := len(p) / 2
		if f.inner != nil {
			_, _ = f.inner.Write(p[:n])
		}
		return n, f.writeErr // kann nil sein -> ShortWrite
	}
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	if f.inner != nil {
		return f.inner.Write(p)
	}
	return len(p), nil
}
func (f *faultyFile) Sync() error {
	if f.syncErr != nil {
		return f.syncErr
	}
	if f.inner != nil {
		return f.inner.Sync()
	}
	return nil
}
func (f *faultyFile) Close() error {
	if f.inner != nil {
		_ = f.inner.Close()
	}
	return f.closeErr
}

var errInjected = errors.New("injizierter Fehler")

func TestQueueStorageFailClosedWritePartialSync(t *testing.T) {
	for _, tc := range []struct {
		name string
		f    *faultyFile
	}{
		{"write", &faultyFile{writeErr: errInjected}},
		{"partial-nil-err", &faultyFile{partial: true}},
		{"partial-err", &faultyFile{partial: true, writeErr: errInjected}},
		{"sync", &faultyFile{syncErr: errInjected}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "q.jsonl")
			q, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			good, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"gut"}`), "")
			if err != nil {
				t.Fatal(err)
			}
			real := q.file
			tc.f.inner = real
			q.file = tc.f
			if _, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"x"}`), ""); !errors.Is(err, ErrStorage) {
				t.Fatalf("Add bei Speicherfehler: %v", err)
			}
			// Dauerhaft: auch mit wieder gutem Handle keine Schreibops.
			q.file = real
			if _, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"y"}`), ""); !errors.Is(err, ErrStorage) {
				t.Fatalf("Add nach Speicherfehler nicht fail-closed: %v", err)
			}
			if err := q.Ack(good.ID); !errors.Is(err, ErrStorage) {
				t.Fatalf("Ack nach Speicherfehler: %v", err)
			}
			if err := q.Compact(); !errors.Is(err, ErrStorage) {
				t.Fatalf("Compact nach Speicherfehler: %v", err)
			}
			// Nil-Handle bei persistentem Pfad nie In-Memory.
			q2, err := NewQueue(filepath.Join(t.TempDir(), "q2.jsonl"), 100)
			if err != nil {
				t.Fatal(err)
			}
			q2.file.Close()
			q2.file = nil
			if _, _, err := q2.Add(DirToOrb, "event", json.RawMessage(`{"text":"z"}`), ""); !errors.Is(err, ErrStorage) {
				t.Fatalf("nil-Handle persistent als In-Memory behandelt: %v", err)
			}
			// Bestaetigte Daten nach Neustart erhalten (Crash-Rest ggf. gekuerzt).
			real.Close()
			q3, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer q3.Close()
			if _, err := q3.Get(good.ID); err != nil {
				t.Fatalf("bestaetigtes Item verloren: %v", err)
			}
		})
	}
}

func TestQueueCompactReopenAndRenameFailClosed(t *testing.T) {
	for _, mode := range []string{"reopen", "rename"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "q.jsonl")
			q, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			it, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"gut"}`), "")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "reopen" {
				q.openAppend = func(string) (logFile, error) { return nil, errInjected }
			} else {
				q.renameFile = func(string, string) error { return errInjected }
			}
			if err := q.Compact(); !errors.Is(err, ErrStorage) {
				t.Fatalf("Compact-Fehler: %v", err)
			}
			if _, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"x"}`), ""); !errors.Is(err, ErrStorage) {
				t.Fatalf("nach Compact-Fehler nicht fail-closed: %v", err)
			}
			// Neustart: bestaetigte Daten da (altes Log bzw. Snapshot).
			q4, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer q4.Close()
			if _, err := q4.Get(it.ID); err != nil {
				t.Fatalf("Item nach Neustart verloren: %v", err)
			}
		})
	}
}

func TestNonceStorageFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		f    *faultyFile
	}{
		{"write", &faultyFile{writeErr: errInjected}},
		{"partial", &faultyFile{partial: true}},
		{"sync", &faultyFile{syncErr: errInjected}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "n.jsonl")
			s, err := NewNonceStore(path)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			if seen, err := s.Consume(RoleClaude, "nonce-gut-123456789", now.Add(5*time.Minute), now); err != nil || seen {
				t.Fatalf("Consume gut: %v %v", seen, err)
			}
			real := s.file
			tc.f.inner = real
			s.file = tc.f
			if _, err := s.Consume(RoleClaude, "nonce-fehler-123456", now.Add(5*time.Minute), now); err == nil {
				t.Fatal("Consume bei Speicherfehler erfolgreich")
			}
			s.file = real
			if _, err := s.Consume(RoleClaude, "nonce-danach-123456", now.Add(5*time.Minute), now); err == nil {
				t.Fatal("Consume nach Speicherfehler nicht fail-closed")
			}
			real.Close()
			s2, err := NewNonceStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()
			if seen, err := s2.Consume(RoleClaude, "nonce-gut-123456789", now.Add(5*time.Minute), now); err != nil || !seen {
				t.Fatalf("bestaetigte Nonce nach Neustart verloren: seen=%v err=%v", seen, err)
			}
		})
	}
	// Reopen nach Kompaktierung + nil-Handle.
	path := filepath.Join(t.TempDir(), "n.jsonl")
	s, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, _ = s.Consume(RoleClaude, "nonce-compact-12345", now.Add(5*time.Minute), now)
	s.openAppend = func(string) (logFile, error) { return nil, errInjected }
	s.mu.Lock()
	err = s.compactLocked()
	s.mu.Unlock()
	if err == nil {
		t.Fatal("Compact-Reopen-Fehler ignoriert")
	}
	if _, err := s.Consume(RoleClaude, "nonce-neu-123456789", now.Add(5*time.Minute), now); err == nil {
		t.Fatal("Consume nach Reopen-Fehler erfolgreich (In-Memory?)")
	}
	s2, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if seen, _ := s2.Consume(RoleClaude, "nonce-compact-12345", now.Add(5*time.Minute), now); !seen {
		t.Fatal("Nonce nach Compact+Neustart verloren")
	}
}

// Verarbeiteter Prompt, Response verloren: kein Retry, unbekannt.
func TestPromptLostResponseNotRetriedUnknown(t *testing.T) {
	var msgCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		msgCalls.Add(1) // Prompt verarbeitet...
		hj := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close() // ...aber Response verloren
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.BackoffBase = time.Millisecond // MaxRetries bleibt 3
	_, err := c.Prompt(context.Background(), "wichtig", "", "test-queue-id", testCreatedAt)
	if !IsDeliveryUnknown(err) {
		t.Fatalf("erwartet DeliveryUnknown, bekam %v", err)
	}
	if msgCalls.Load() != 1 {
		t.Fatalf("Prompt %d-mal ausgefuehrt statt 1", msgCalls.Load())
	}
}

func TestPrompt5xxNotRetriedUnknownAnd4xxDefinite(t *testing.T) {
	for _, tc := range []struct {
		status  int
		unknown bool
	}{{500, true}, {408, true}, {400, false}, {401, false}, {429, false}} {
		var calls atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(tc.status)
		}))
		c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
		c.BackoffBase = time.Millisecond
		_, err := c.Prompt(context.Background(), "x", "sess-1", "test-queue-id", testCreatedAt)
		ts.Close()
		if IsDeliveryUnknown(err) != tc.unknown {
			t.Fatalf("Status %d: unknown=%v err=%v", tc.status, IsDeliveryUnknown(err), err)
		}
		if calls.Load() != 1 {
			t.Fatalf("Status %d: %d Versuche statt 1", tc.status, calls.Load())
		}
	}
}

// Worker: unbekannt -> Status unknown, zweiter Tick sendet nicht erneut.
func TestWorkerUnknownNoRedelivery(t *testing.T) {
	var msgCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		msgCalls.Add(1)
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	oc := httptest.NewServer(mux)
	defer oc.Close()
	cfg := testConfig()
	client := NewOpenCodeClient(oc.URL, "opencode", "test-passwort")
	client.BackoffBase = time.Millisecond
	_, q, c := newTestServer(t, cfg, client)
	if code, _, err := c.Do(context.Background(), http.MethodPost, "/webhook/orb", map[string]any{"kind": "prompt", "prompt": "einmalig"}); err != nil || code != 202 {
		t.Fatalf("webhook: %d %v", code, err)
	}
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.workerTick(context.Background())
	srv.workerTick(context.Background())
	if msgCalls.Load() != 1 {
		t.Fatalf("Prompt %d-mal ausgefuehrt", msgCalls.Load())
	}
	if got := q.List(DirToOpenCode, StatusUnknown, 10); len(got) != 1 {
		t.Fatalf("erwartet 1 unknown, Queue: %+v", q.List("", "", 10))
	}
}

// --- sending-Recovery (Review 9615b7e): kein Prompt doppelt nach Neustart ---

func sendingTestServer(t *testing.T, q *Queue, ocURL string) *Server {
	t.Helper()
	client := NewOpenCodeClient(ocURL, "opencode", "test-passwort")
	client.BackoffBase = time.Millisecond
	return NewServer(testConfig(), q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func countingOpenCode(t *testing.T, loseResponse bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	var lastID atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if loseResponse {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &b)
		lastID.Store(b.ID)
		w.Write([]byte(`{"data":{"id":"` + b.ID + `"}}`))
	})
	mux.HandleFunc("GET /api/session/{id}/message", func(w http.ResponseWriter, r *http.Request) {
		id, _ := lastID.Load().(string)
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"fertig"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, &calls
}

// Absturz nach persistiertem sending, aber vor dem POST: Recovery macht
// dauerhaft unknown, Lease-Ablauf stellt nie erneut zu, kein POST.
func TestSendingCrashBeforePostRecoveryUnknownNoDelivery(t *testing.T) {
	oc, calls := countingOpenCode(t, false)
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	it, _, err := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"kind":"prompt","prompt":"einmalig"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := q.Claim(DirToOpenCode, time.Millisecond)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v %+v", err, claimed)
	}
	if err := q.MarkSending(it.ID); err != nil {
		t.Fatal(err)
	}
	q.Close()                        // Absturz vor POST
	time.Sleep(5 * time.Millisecond) // Lease laengst abgelaufen

	for restart := 0; restart < 2; restart++ {
		q2, err := NewQueue(path, 100)
		if err != nil {
			t.Fatal(err)
		}
		got, err := q2.Get(it.ID)
		if err != nil || got.Status != StatusUnknown {
			t.Fatalf("Neustart %d: status=%v err=%v, erwartet unknown", restart, got, err)
		}
		if c, err := q2.Claim(DirToOpenCode, time.Minute); err != nil || c != nil {
			t.Fatalf("Neustart %d: unknown erneut geclaimed: %v %+v", restart, err, c)
		}
		sendingTestServer(t, q2, oc.URL).workerTick(context.Background())
		q2.Close()
	}
	if calls.Load() != 0 {
		t.Fatalf("Prompt %d-mal ausgefuehrt, erwartet 0 (Absturz vor POST)", calls.Load())
	}
}

// Absturz nach erfolgreicher Verarbeitung, delivered nicht persistierbar:
// sending bleibt im Log, Neustart -> unknown, kein zweiter POST.
func TestSendingCrashAfterProcessingBeforeDeliveredNoDouble(t *testing.T) {
	oc, calls := countingOpenCode(t, false)
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	it, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"kind":"prompt","prompt":"einmalig"}`), "")
	real := q.file
	q.file = &faultyFile{inner: real, failContains: `"type":"delivered"`}
	srv := sendingTestServer(t, q, oc.URL)
	if err := srv.deliver(context.Background(), it); !IsDeliveryUnknown(err) {
		t.Fatalf("deliver: %v, erwartet DeliveryUnknown", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("Prompt %d-mal ausgefuehrt, erwartet 1", calls.Load())
	}
	if got, _ := q.Get(it.ID); got.Status != StatusSending {
		t.Fatalf("Status im Prozess %q, erwartet sending (delivered nicht persistiert)", got.Status)
	}
	real.Close() // Absturz, RAM-Guard (falls vorhanden) waere weg
	time.Sleep(5 * time.Millisecond)

	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	if got, _ := q2.Get(it.ID); got.Status != StatusUnknown {
		t.Fatalf("nach Neustart %q, erwartet unknown", got.Status)
	}
	sendingTestServer(t, q2, oc.URL).workerTick(context.Background())
	if calls.Load() != 1 {
		t.Fatalf("Prompt nach Neustart erneut ausgefuehrt: %d-mal", calls.Load())
	}
}

// Fehler beim Persistieren von unknown (Response verloren): sending
// schuetzt ueber Neustart, kein zweiter POST trotz abgelaufener Lease.
func TestSendingUnknownPersistFailureRecoveryNoDouble(t *testing.T) {
	oc, calls := countingOpenCode(t, true)
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	it, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"kind":"prompt","prompt":"einmalig"}`), "")
	if _, err := q.Claim(DirToOpenCode, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	real := q.file
	q.file = &faultyFile{inner: real, failContains: `"type":"unknown"`}
	srv := sendingTestServer(t, q, oc.URL)
	if err := srv.deliver(context.Background(), it); !IsDeliveryUnknown(err) {
		t.Fatalf("deliver: %v, erwartet DeliveryUnknown", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("Prompt %d-mal ausgefuehrt, erwartet 1", calls.Load())
	}
	if got, _ := q.Get(it.ID); got.Status != StatusSending {
		t.Fatalf("Status im Prozess %q, erwartet sending (unknown nicht persistiert)", got.Status)
	}
	real.Close()
	time.Sleep(5 * time.Millisecond) // Lease abgelaufen

	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	if got, _ := q2.Get(it.ID); got.Status != StatusUnknown {
		t.Fatalf("nach Neustart %q, erwartet unknown", got.Status)
	}
	sendingTestServer(t, q2, oc.URL).workerTick(context.Background())
	if calls.Load() != 1 {
		t.Fatalf("Prompt nach Neustart erneut ausgefuehrt: %d-mal", calls.Load())
	}
}

// sending nicht persistierbar (Write- oder fsync-Fehler): kein POST.
func TestSendingPersistFailureNoPost(t *testing.T) {
	for _, tc := range []struct {
		name       string
		f          *faultyFile
		afterStart string
	}{
		// Write fehlgeschlagen: kein sending im Log, Item bleibt pending.
		{"write", &faultyFile{failContains: `"type":"sending"`}, StatusPending},
		// fsync fehlgeschlagen, Bytes aber im Log: Recovery sieht
		// sending und macht sicherheitshalber unknown (kein POST war
		// erfolgt, manuelle Klaerung statt Doppel-Ausfuehrung).
		{"sync", &faultyFile{syncErr: errInjected}, StatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oc, calls := countingOpenCode(t, false)
			path := filepath.Join(t.TempDir(), "q.jsonl")
			q, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			it, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"kind":"prompt","prompt":"einmalig"}`), "")
			real := q.file
			tc.f.inner = real
			q.file = tc.f
			srv := sendingTestServer(t, q, oc.URL)
			if err := srv.deliver(context.Background(), it); err == nil {
				t.Fatal("deliver ohne persistiertes sending erfolgreich")
			}
			if calls.Load() != 0 {
				t.Fatalf("POST trotz fehlgeschlagenem sending: %d-mal", calls.Load())
			}
			real.Close()
			// Neustart: kein sending im Log, Item nicht unknown/delivered.
			q2, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer q2.Close()
			got, _ := q2.Get(it.ID)
			if got.Status != tc.afterStart {
				t.Fatalf("Status nach Neustart %q, erwartet %q", got.Status, tc.afterStart)
			}
		})
	}
}
