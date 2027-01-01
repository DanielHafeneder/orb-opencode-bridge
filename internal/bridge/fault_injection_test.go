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
	failContains string // only let writes with this content fail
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
		return n, f.writeErr // can be nil -> short write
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

var errInjected = errors.New("injected error")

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
			good, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"good"}`), "")
			if err != nil {
				t.Fatal(err)
			}
			real := q.file
			tc.f.inner = real
			q.file = tc.f
			if _, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"x"}`), ""); !errors.Is(err, ErrStorage) {
				t.Fatalf("add on storage error: %v", err)
			}
			// Permanent: no write ops even with a good handle again.
			q.file = real
			if _, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"y"}`), ""); !errors.Is(err, ErrStorage) {
				t.Fatalf("add after storage error not fail-closed: %v", err)
			}
			if err := q.Ack(good.ID); !errors.Is(err, ErrStorage) {
				t.Fatalf("ack after storage error: %v", err)
			}
			if err := q.Compact(); !errors.Is(err, ErrStorage) {
				t.Fatalf("compact after storage error: %v", err)
			}
			// A nil handle with a persistent path is never in-memory.
			q2, err := NewQueue(filepath.Join(t.TempDir(), "q2.jsonl"), 100)
			if err != nil {
				t.Fatal(err)
			}
			q2.file.Close()
			q2.file = nil
			if _, _, err := q2.Add(DirToMuse, "event", json.RawMessage(`{"text":"z"}`), ""); !errors.Is(err, ErrStorage) {
				t.Fatalf("nil handle treated as in-memory despite a persistent path: %v", err)
			}
			// Confirmed data survives a restart (crash remnant truncated if needed).
			real.Close()
			q3, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer q3.Close()
			if _, err := q3.Get(good.ID); err != nil {
				t.Fatalf("confirmed item lost: %v", err)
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
			it, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"good"}`), "")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "reopen" {
				q.openAppend = func(string) (logFile, error) { return nil, errInjected }
			} else {
				q.renameFile = func(string, string) error { return errInjected }
			}
			if err := q.Compact(); !errors.Is(err, ErrStorage) {
				t.Fatalf("compact error: %v", err)
			}
			if _, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"x"}`), ""); !errors.Is(err, ErrStorage) {
				t.Fatalf("not fail-closed after compact error: %v", err)
			}
			// Restart: confirmed data present (old log or snapshot).
			q4, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer q4.Close()
			if _, err := q4.Get(it.ID); err != nil {
				t.Fatalf("item lost after restart: %v", err)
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
			if seen, err := s.Consume(RoleMuse, "nonce-good-123456789", now.Add(5*time.Minute), now); err != nil || seen {
				t.Fatalf("consume good: %v %v", seen, err)
			}
			real := s.file
			tc.f.inner = real
			s.file = tc.f
			if _, err := s.Consume(RoleMuse, "nonce-error-123456", now.Add(5*time.Minute), now); err == nil {
				t.Fatal("consume succeeded on storage error")
			}
			s.file = real
			if _, err := s.Consume(RoleMuse, "nonce-after-123456", now.Add(5*time.Minute), now); err == nil {
				t.Fatal("consume after storage error not fail-closed")
			}
			real.Close()
			s2, err := NewNonceStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()
			if seen, err := s2.Consume(RoleMuse, "nonce-good-123456789", now.Add(5*time.Minute), now); err != nil || !seen {
				t.Fatalf("confirmed nonce lost after restart: seen=%v err=%v", seen, err)
			}
		})
	}
	// Reopen after compaction + nil handle.
	path := filepath.Join(t.TempDir(), "n.jsonl")
	s, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, _ = s.Consume(RoleMuse, "nonce-compact-12345", now.Add(5*time.Minute), now)
	s.openAppend = func(string) (logFile, error) { return nil, errInjected }
	s.mu.Lock()
	err = s.compactLocked()
	s.mu.Unlock()
	if err == nil {
		t.Fatal("compact reopen error ignored")
	}
	if _, err := s.Consume(RoleMuse, "nonce-new-123456789", now.Add(5*time.Minute), now); err == nil {
		t.Fatal("consume after reopen error succeeded (in-memory?)")
	}
	s2, err := NewNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if seen, _ := s2.Consume(RoleMuse, "nonce-compact-12345", now.Add(5*time.Minute), now); !seen {
		t.Fatal("nonce lost after compact+restart")
	}
}

// Processed prompt, response lost: no retry, unknown.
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
		msgCalls.Add(1) // prompt processed...
		hj := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close() // ...but the response is lost
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
	c.BackoffBase = time.Millisecond // MaxRetries stays 3
	_, err := c.Prompt(context.Background(), "important", "", "test-queue-id", testCreatedAt)
	if !IsDeliveryUnknown(err) {
		t.Fatalf("expected DeliveryUnknown, got %v", err)
	}
	if msgCalls.Load() != 1 {
		t.Fatalf("prompt executed %d times instead of 1", msgCalls.Load())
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
		c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
		c.BackoffBase = time.Millisecond
		_, err := c.Prompt(context.Background(), "x", "sess-1", "test-queue-id", testCreatedAt)
		ts.Close()
		if IsDeliveryUnknown(err) != tc.unknown {
			t.Fatalf("Status %d: unknown=%v err=%v", tc.status, IsDeliveryUnknown(err), err)
		}
		if calls.Load() != 1 {
			t.Fatalf("status %d: %d attempts instead of 1", tc.status, calls.Load())
		}
	}
}

// Worker: unknown -> status unknown, a second tick does not send again.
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
	client := NewOpenCodeClient(oc.URL, "opencode", "test-password")
	client.BackoffBase = time.Millisecond
	_, q, c := newTestServer(t, cfg, client)
	if code, _, err := c.Do(context.Background(), http.MethodPost, "/webhook/muse", map[string]any{"kind": "prompt", "prompt": "once only"}); err != nil || code != 202 {
		t.Fatalf("webhook: %d %v", code, err)
	}
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.workerTick(context.Background())
	srv.workerTick(context.Background())
	if msgCalls.Load() != 1 {
		t.Fatalf("prompt executed %d times", msgCalls.Load())
	}
	if got := q.List(DirToOpenCode, StatusUnknown, 10); len(got) != 1 {
		t.Fatalf("expected 1 unknown, queue: %+v", q.List("", "", 10))
	}
}

// --- sending recovery (review 9615b7e): no prompt twice after a restart ---

func sendingTestServer(t *testing.T, q *Queue, ocURL string) *Server {
	t.Helper()
	client := NewOpenCodeClient(ocURL, "opencode", "test-password")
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
		w.Write([]byte(`{"data":[{"id":"i1","type":"idle","outcome":"succeeded"},{"id":"a1","type":"assistant","content":[{"type":"text","text":"done"}]},{"id":"` + id + `","type":"user"}]}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, &calls
}

// Crash after persisted sending but before the POST: recovery makes it
// permanently unknown, lease expiry never delivers again, no POST.
func TestSendingCrashBeforePostRecoveryUnknownNoDelivery(t *testing.T) {
	oc, calls := countingOpenCode(t, false)
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	it, _, err := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"kind":"prompt","prompt":"once only"}`), "")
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
	q.Close()                        // crash before the POST
	time.Sleep(5 * time.Millisecond) // lease long expired

	for restart := 0; restart < 2; restart++ {
		q2, err := NewQueue(path, 100)
		if err != nil {
			t.Fatal(err)
		}
		got, err := q2.Get(it.ID)
		if err != nil || got.Status != StatusUnknown {
			t.Fatalf("restart %d: status=%v err=%v, expected unknown", restart, got, err)
		}
		if c, err := q2.Claim(DirToOpenCode, time.Minute); err != nil || c != nil {
			t.Fatalf("restart %d: unknown claimed again: %v %+v", restart, err, c)
		}
		sendingTestServer(t, q2, oc.URL).workerTick(context.Background())
		q2.Close()
	}
	if calls.Load() != 0 {
		t.Fatalf("prompt executed %d times, expected 0 (crash before POST)", calls.Load())
	}
}

// Crash after successful processing, delivered not persistable:
// sending stays in the log, restart -> unknown, no second POST.
func TestSendingCrashAfterProcessingBeforeDeliveredNoDouble(t *testing.T) {
	oc, calls := countingOpenCode(t, false)
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	it, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"kind":"prompt","prompt":"once only"}`), "")
	real := q.file
	q.file = &faultyFile{inner: real, failContains: `"type":"delivered"`}
	srv := sendingTestServer(t, q, oc.URL)
	if err := srv.deliver(context.Background(), it); !IsDeliveryUnknown(err) {
		t.Fatalf("deliver: %v, expected DeliveryUnknown", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("prompt executed %d times, expected 1", calls.Load())
	}
	if got, _ := q.Get(it.ID); got.Status != StatusSending {
		t.Fatalf("status in process %q, expected sending (delivered not persisted)", got.Status)
	}
	real.Close() // crash; a RAM guard (if present) would be gone
	time.Sleep(5 * time.Millisecond)

	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	if got, _ := q2.Get(it.ID); got.Status != StatusUnknown {
		t.Fatalf("after restart %q, expected unknown", got.Status)
	}
	sendingTestServer(t, q2, oc.URL).workerTick(context.Background())
	if calls.Load() != 1 {
		t.Fatalf("prompt executed again after restart: %d times", calls.Load())
	}
}

// Error persisting unknown (response lost): sending
// protects across a restart, no second POST despite an expired lease.
func TestSendingUnknownPersistFailureRecoveryNoDouble(t *testing.T) {
	oc, calls := countingOpenCode(t, true)
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	it, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"kind":"prompt","prompt":"once only"}`), "")
	if _, err := q.Claim(DirToOpenCode, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	real := q.file
	q.file = &faultyFile{inner: real, failContains: `"type":"unknown"`}
	srv := sendingTestServer(t, q, oc.URL)
	if err := srv.deliver(context.Background(), it); !IsDeliveryUnknown(err) {
		t.Fatalf("deliver: %v, expected DeliveryUnknown", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("prompt executed %d times, expected 1", calls.Load())
	}
	if got, _ := q.Get(it.ID); got.Status != StatusSending {
		t.Fatalf("status in process %q, expected sending (unknown not persisted)", got.Status)
	}
	real.Close()
	time.Sleep(5 * time.Millisecond) // lease expired

	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	if got, _ := q2.Get(it.ID); got.Status != StatusUnknown {
		t.Fatalf("after restart %q, expected unknown", got.Status)
	}
	sendingTestServer(t, q2, oc.URL).workerTick(context.Background())
	if calls.Load() != 1 {
		t.Fatalf("prompt executed again after restart: %d times", calls.Load())
	}
}

// sending not persistable (write or fsync error): no POST.
func TestSendingPersistFailureNoPost(t *testing.T) {
	for _, tc := range []struct {
		name       string
		f          *faultyFile
		afterStart string
	}{
		// Write failed: no sending in the log, the item stays pending.
		{"write", &faultyFile{failContains: `"type":"sending"`}, StatusPending},
		// fsync failed but the bytes are in the log: recovery sees
		// sending and, to be safe, makes it unknown (no POST had
		// happened; manual clarification instead of double execution).
		{"sync", &faultyFile{syncErr: errInjected}, StatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oc, calls := countingOpenCode(t, false)
			path := filepath.Join(t.TempDir(), "q.jsonl")
			q, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			it, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"kind":"prompt","prompt":"once only"}`), "")
			real := q.file
			tc.f.inner = real
			q.file = tc.f
			srv := sendingTestServer(t, q, oc.URL)
			if err := srv.deliver(context.Background(), it); err == nil {
				t.Fatal("deliver succeeded without persisted sending")
			}
			if calls.Load() != 0 {
				t.Fatalf("POST despite failed sending: %d times", calls.Load())
			}
			real.Close()
			// Restart: no sending in the log, the item is not unknown/delivered.
			q2, err := NewQueue(path, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer q2.Close()
			got, _ := q2.Get(it.ID)
			if got.Status != tc.afterStart {
				t.Fatalf("status after restart %q, expected %q", got.Status, tc.afterStart)
			}
		})
	}
}
