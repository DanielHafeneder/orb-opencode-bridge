package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestQueueAddListAck(t *testing.T) {
	q, err := NewQueue(":memory:", 100)
	if err != nil {
		t.Fatal(err)
	}
	it, dup, err := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"hi"}`), "")
	if err != nil || dup {
		t.Fatalf("Add: %v dup=%v", err, dup)
	}
	items := q.List(DirToMuse, StatusPending, 10)
	if len(items) != 1 || items[0].ID != it.ID {
		t.Fatalf("List: %+v", items)
	}
	if err := q.Ack(it.ID); err != nil {
		t.Fatal(err)
	}
	if got := q.List(DirToMuse, StatusPending, 10); len(got) != 0 {
		t.Fatalf("still pending after ack: %+v", got)
	}
	// Ack is idempotent; unknown ID is an error.
	if err := q.Ack(it.ID); err != nil {
		t.Fatalf("second ack: %v", err)
	}
	if err := q.Ack("does-not-exist"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ack unknown: %v", err)
	}
}

func TestQueueIdempotency(t *testing.T) {
	q, _ := NewQueue(":memory:", 100)
	a, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"x"}`), "job-1")
	b, dup, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"x"}`), "job-1")
	if !dup || a.ID != b.ID {
		t.Fatalf("idempotency violated: a=%s b=%s dup=%v", a.ID, b.ID, dup)
	}
	if got := q.List("", StatusPending, 10); len(got) != 1 {
		t.Fatalf("duplicated in queue: %d", len(got))
	}
}

func TestQueueClaimLeaseExpiry(t *testing.T) {
	q, _ := NewQueue(":memory:", 100)
	now := time.Now()
	q.now = func() time.Time { return now }
	it, _, _ := q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	claimed, err := q.Claim(DirToMuse, time.Minute)
	if err != nil || claimed == nil || claimed.ID != it.ID {
		t.Fatalf("Claim: %v %+v", err, claimed)
	}
	// A second claim gets nothing (lease is active).
	again, _ := q.Claim(DirToMuse, time.Minute)
	if again != nil {
		t.Fatalf("claimed twice: %+v", again)
	}
	// Visible again after lease expiry (at-least-once).
	now = now.Add(2 * time.Minute)
	again, _ = q.Claim(DirToMuse, time.Minute)
	if again == nil || again.ID != it.ID {
		t.Fatalf("not back after lease expiry: %+v", again)
	}
}

func TestQueueNackDeadLetter(t *testing.T) {
	q, _ := NewQueue(":memory:", 100)
	it, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"x"}`), "")
	for i := 1; i <= 3; i++ {
		dead, err := q.Nack(it.ID, "boom", 3)
		if err != nil {
			t.Fatal(err)
		}
		if i < 3 && dead {
			t.Fatalf("dead too early on attempt %d", i)
		}
		if i == 3 && !dead {
			t.Fatal("not dead after 3 attempts")
		}
	}
	got, _ := q.Get(it.ID)
	if got.Status != StatusDead || got.Attempts != 3 || got.LastError != "boom" {
		t.Fatalf("dead-letter state wrong: %+v", got)
	}
}

func TestQueuePersistenceReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	a, _, _ := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"a"}`), "idem-a")
	b, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"b"}`), "")
	if _, err := q.Claim(DirToMuse, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := q.MarkSending(b.ID); err != nil {
		t.Fatal(err)
	}
	if err := q.MarkDelivered(b.ID, "session-42"); err != nil {
		t.Fatal(err)
	}
	q.Close()

	// Restart: state must be restored from the log.
	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	gotA, err := q2.Get(a.ID)
	if err != nil || gotA.Status != StatusClaimed {
		t.Fatalf("a after replay: %v %+v", err, gotA)
	}
	gotB, _ := q2.Get(b.ID)
	if gotB.Status != StatusDelivered || gotB.SessionID != "session-42" {
		t.Fatalf("b after replay: %+v", gotB)
	}
	// Idempotency survives a restart.
	_, dup, _ := q2.Add(DirToMuse, "event", json.RawMessage(`{"text":"a"}`), "idem-a")
	if !dup {
		t.Fatal("idempotency lost after restart")
	}
}

func TestQueueTornLastLineTolerated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	it, _, _ := q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	q.Close()
	// Torn line, as after a crash in the middle of writing.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"type":"add","item":{"id":"half`)
	f.Close()
	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatalf("start with torn line: %v", err)
	}
	if _, err := q2.Get(it.ID); err != nil {
		t.Fatalf("confirmed message lost: %v", err)
	}
	// Regression: the crash remnant must have been truncated before
	// the append-open. Otherwise the new event is appended to the damaged
	// bytes and the next restart can no longer read the log.
	it2, _, err := q2.Add(DirToMuse, "event", json.RawMessage(`{"text":"after-crash"}`), "")
	if err != nil {
		t.Fatalf("add after recovery: %v", err)
	}
	q2.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"id":"half`) {
		t.Fatalf("crash remnant still in log: %s", raw)
	}
	q3, err := NewQueue(path, 100)
	if err != nil {
		t.Fatalf("second restart after recovery+add: %v", err)
	}
	defer q3.Close()
	if _, err := q3.Get(it.ID); err != nil {
		t.Fatalf("first message lost after second restart: %v", err)
	}
	if _, err := q3.Get(it2.ID); err != nil {
		t.Fatalf("new message lost after second restart: %v", err)
	}
}

// A complete event without a trailing newline is kept, gets the
// newline appended, and a following append lands on its own line
// (restart afterwards succeeds).
func TestQueueValidLastLineWithoutNewlineRepaired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	it, _, _ := q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	q.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.TrimSuffix(raw, []byte("\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatalf("start with valid line without newline: %v", err)
	}
	it2, _, err := q2.Add(DirToMuse, "event", json.RawMessage(`{"text":"afterwards"}`), "")
	if err != nil {
		t.Fatalf("add after repair: %v", err)
	}
	q2.Close()
	q3, err := NewQueue(path, 100)
	if err != nil {
		t.Fatalf("restart after repair+add: %v", err)
	}
	defer q3.Close()
	if _, err := q3.Get(it.ID); err != nil {
		t.Fatalf("event without newline lost: %v", err)
	}
	if _, err := q3.Get(it2.ID); err != nil {
		t.Fatalf("following event lost: %v", err)
	}
}

// A damaged line inside the log (terminated with a newline, with
// further valid lines after it) must be a clear startup error, not
// silently ignored. Error message without line content.
func TestQueueCorruptMiddleLineFailsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	if _, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"a"}`), ""); err != nil {
		t.Fatal(err)
	}
	q.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{\"type\":\"add\",\"item\":{\"id\":\"broken-secret-marker\"\n") // broken, but with newline
	f.WriteString("{\"type\":\"ack\",\"id\":\"whatever\"}\n")
	f.Close()
	_, err := NewQueue(path, 100)
	if err == nil {
		t.Fatal("damaged middle line silently ignored")
	}
	if got := err.Error(); strings.Contains(got, "broken-secret-marker") {
		t.Fatalf("error message contains log content: %s", got)
	}
	if got := err.Error(); !strings.Contains(got, "line 2") {
		t.Fatalf("error message without line number: %s", got)
	}
}

// A syntactically valid but semantically damaged line (unknown
// event type) inside the log is also a startup error.
func TestQueueUnknownEventMiddleLineFailsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	q.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{\"type\":\"completely-unknown\"}\n")
	f.WriteString("{\"type\":\"ack\",\"id\":\"whatever\"}\n")
	f.Close()
	if _, err := NewQueue(path, 100); err == nil {
		t.Fatal("unknown event type silently ignored")
	}
}

// A damaged last line WITH a newline is not a crash remnant but
// damage: startup error. Only without a newline may it be missing
// (TestQueueTornLastLineTolerated).
func TestQueueCorruptLastLineWithNewlineFailsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	q.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("this is not json\n")
	f.Close()
	if _, err := NewQueue(path, 100); err == nil {
		t.Fatal("damaged last line with newline silently ignored")
	}
}

func TestQueueFullAndInvalidDirection(t *testing.T) {
	q, _ := NewQueue(":memory:", 2)
	q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	if _, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{}`), ""); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull: %v", err)
	}
	if _, _, err := q.Add("somewhere", "event", json.RawMessage(`{}`), ""); !errors.Is(err, ErrInvalidDir) {
		t.Fatalf("expected ErrInvalidDir: %v", err)
	}
}

func TestQueueConcurrentAdds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 10000)
	defer q.Close()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{}`), fmt.Sprintf("g%d-%d", g, i))
				if err != nil {
					t.Error(err)
				}
			}
		}(g)
	}
	wg.Wait()
	if got := q.List(DirToMuse, StatusPending, 1000); len(got) != 400 {
		t.Fatalf("expected 400, got %d", len(got))
	}
}

func TestQueueCompact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	it, _, _ := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"x"}`), "idem-x")
	for i := 0; i < 20; i++ {
		q.Nack(it.ID, "error", 1000)
	}
	if err := q.Compact(); err != nil {
		t.Fatal(err)
	}
	got, err := q.Get(it.ID)
	if err != nil || got.Attempts != 20 {
		t.Fatalf("after compact: %v %+v", err, got)
	}
	// Keep writing after compact + restart.
	it2, _, _ := q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	q.Close()
	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	if _, err := q2.Get(it.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := q2.Get(it2.ID); err != nil {
		t.Fatal(err)
	}
}

// Overall limit: done/delivered/dead count towards it. Once it is
// reached, the new message is rejected (no silent deletion); only
// after retention expiry does auto-compaction free up space.
func TestQueueStoredLimitCountsDoneAndDead(t *testing.T) {
	q, err := NewQueueWithOptions(":memory:", QueueOptions{
		MaxActiveItems: 10, MaxStoredItems: 3, MaxLogBytes: 1 << 20,
		DoneRetention: time.Hour, DeadLetterRetention: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	q.now = func() time.Time { return now }
	var ids []string
	for i := 0; i < 3; i++ {
		it, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, it.ID)
	}
	// All done/dead: active=0, but stored=3 = limit.
	if err := q.Ack(ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := q.Ack(ids[1]); err != nil {
		t.Fatal(err)
	}
	if dead, err := q.Nack(ids[2], "boom", 1); err != nil || !dead {
		t.Fatalf("dead: %v %v", dead, err)
	}
	if _, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{}`), ""); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("overall limit not enforced: %v", err)
	}
	if q.StoredCount() != 3 {
		t.Fatalf("silently deleted: stored=%d", q.StoredCount())
	}
	for _, id := range ids {
		if _, err := q.Get(id); err != nil {
			t.Fatalf("message at limit lost: %v", err)
		}
	}
	// After retention expiry, auto-compaction cleans up.
	now = now.Add(2 * time.Hour)
	if _, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{}`), ""); err != nil {
		t.Fatalf("add after retention expiry: %v", err)
	}
	if q.StoredCount() != 1 {
		t.Fatalf("expired entries not removed: stored=%d", q.StoredCount())
	}
}

// Dead-letter retention: before expiry, dead is kept; afterwards
// compact removes it; pending is never removed, however old.
func TestQueueCompactDeadLetterRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueueWithOptions(path, QueueOptions{
		MaxActiveItems: 10, MaxStoredItems: 100, MaxLogBytes: 1 << 20,
		DoneRetention: time.Hour, DeadLetterRetention: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	q.now = func() time.Time { return now }
	deadIt, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"x"}`), "")
	if dead, err := q.Nack(deadIt.ID, "boom", 1); err != nil || !dead {
		t.Fatalf("dead: %v %v", dead, err)
	}
	pendingIt, _, _ := q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	doneIt, _, _ := q.Add(DirToMuse, "event", json.RawMessage(`{}`), "")
	if err := q.Ack(doneIt.ID); err != nil {
		t.Fatal(err)
	}
	// 2h later: done (1h) drops out, dead (24h) and pending stay.
	now = now.Add(2 * time.Hour)
	if err := q.Compact(); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Get(doneIt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired done still present: %v", err)
	}
	if got, err := q.Get(deadIt.ID); err != nil || got.Status != StatusDead {
		t.Fatalf("dead removed before retention: %v %+v", err, got)
	}
	if _, err := q.Get(pendingIt.ID); err != nil {
		t.Fatalf("pending removed: %v", err)
	}
	// 25h later: dead drops out, pending always stays.
	now = now.Add(25 * time.Hour)
	if err := q.Compact(); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Get(deadIt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired dead still present: %v", err)
	}
	if _, err := q.Get(pendingIt.ID); err != nil {
		t.Fatalf("old pending removed: %v", err)
	}
	q.Close()
	// Restart after compaction: pending survives.
	q2, err := NewQueueWithOptions(path, QueueOptions{MaxActiveItems: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	if _, err := q2.Get(pendingIt.ID); err != nil {
		t.Fatalf("pending lost after restart: %v", err)
	}
}

// Log limit: the file never grows beyond MaxLogBytes; at the limit,
// writes are rejected instead of deleted, and the state remains
// readable after a restart.
func TestQueueLogBytesLimitRejectsWithoutLoss(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	opts := QueueOptions{MaxActiveItems: 1000, MaxStoredItems: 1000, MaxLogBytes: 4096}
	q, err := NewQueueWithOptions(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	payload := json.RawMessage(`{"text":"` + strings.Repeat("x", 300) + `"}`)
	var ids []string
	for {
		it, _, err := q.Add(DirToMuse, "event", payload, "")
		if err != nil {
			if !errors.Is(err, ErrQueueFull) {
				t.Fatalf("expected ErrQueueFull at log limit: %v", err)
			}
			break
		}
		ids = append(ids, it.ID)
		if len(ids) > 100 {
			t.Fatal("log limit never reached")
		}
	}
	if len(ids) == 0 {
		t.Fatal("no message accepted")
	}
	if q.LogBytes() > opts.MaxLogBytes {
		t.Fatalf("log larger than limit: %d > %d", q.LogBytes(), opts.MaxLogBytes)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > opts.MaxLogBytes {
		t.Fatalf("file larger than limit: %d > %d", st.Size(), opts.MaxLogBytes)
	}
	q.Close()
	q2, err := NewQueueWithOptions(path, opts)
	if err != nil {
		t.Fatalf("restart at log limit: %v", err)
	}
	defer q2.Close()
	if q2.StoredCount() != len(ids) {
		t.Fatalf("messages lost: %d instead of %d", q2.StoredCount(), len(ids))
	}
	for _, id := range ids {
		if _, err := q2.Get(id); err != nil {
			t.Fatalf("message lost: %v", err)
		}
	}
}

// Many status events must not bloat the log without limit:
// auto-compaction at the limit shrinks the history, while the
// state (attempts) is preserved.
func TestQueueLogLimitAutoCompactsHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	opts := QueueOptions{MaxActiveItems: 10, MaxStoredItems: 100, MaxLogBytes: 2048}
	q, err := NewQueueWithOptions(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	it, _, err := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"x"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if _, err := q.Nack(it.ID, "error", 10000); err != nil {
			t.Fatalf("nack %d at log limit: %v", i, err)
		}
		if q.LogBytes() > opts.MaxLogBytes {
			t.Fatalf("log grew beyond limit: %d", q.LogBytes())
		}
	}
	got, err := q.Get(it.ID)
	if err != nil || got.Attempts != 100 || got.Status != StatusPending {
		t.Fatalf("state after auto-compaction wrong: %v %+v", err, got)
	}
}

// MaxLogBytes also applies to the compaction snapshot: just below
// or exactly at the limit it succeeds; above it, a clean error with
// no change at all to the log, items, open log file, or in-memory
// state; afterwards the queue remains usable.
func TestQueueCompactSnapshotLogLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueueWithOptions(path, QueueOptions{
		MaxActiveItems: 100, MaxStoredItems: 100, MaxLogBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Fixed time so the snapshot size is deterministic.
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	q.now = func() time.Time { return now }
	var ids []string
	for i := 0; i < 3; i++ {
		it, _, err := q.Add(DirToMuse, "event",
			json.RawMessage(`{"text":"`+strings.Repeat("x", 100)+`"}`), "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, it.ID)
	}
	// Bloat the history, then measure the snapshot size via compact.
	for i := 0; i < 20; i++ {
		if _, err := q.Nack(ids[0], "error", 1000); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Compact(); err != nil {
		t.Fatal(err)
	}
	snapshotBytes := q.LogBytes()
	if snapshotBytes <= 0 {
		t.Fatal("snapshot size not measured")
	}
	// Append history again (attempts stays two-digit, so the snapshot
	// size is unchanged).
	for i := 0; i < 5; i++ {
		if _, err := q.Nack(ids[0], "error", 1000); err != nil {
			t.Fatal(err)
		}
	}
	if q.LogBytes() <= snapshotBytes {
		t.Fatal("log after nacks not larger than snapshot")
	}

	// Right at the limit: snapshot == MaxLogBytes is allowed.
	q.opts.MaxLogBytes = snapshotBytes
	if err := q.Compact(); err != nil {
		t.Fatalf("compact at the limit: %v", err)
	}
	if q.LogBytes() != snapshotBytes {
		t.Fatalf("logBytes after compact: %d instead of %d", q.LogBytes(), snapshotBytes)
	}
	if st, err := os.Stat(path); err != nil || st.Size() != snapshotBytes {
		t.Fatalf("file size after compact: %v %v", st, err)
	}
	for _, id := range ids {
		if _, err := q.Get(id); err != nil {
			t.Fatalf("item lost after compact at limit: %v", err)
		}
	}

	// Above the limit: one byte less is no longer enough.
	// Record the state first: log content, items, file handle.
	logBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fileBefore := q.file
	if fileBefore == nil {
		t.Fatal("log file not open")
	}
	storedBefore := q.StoredCount()
	gotBefore, err := q.Get(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	q.opts.MaxLogBytes = snapshotBytes - 1
	if err := q.Compact(); !errors.Is(err, ErrQueueLogFull) {
		t.Fatalf("compact above limit: expected ErrQueueLogFull, got %v", err)
	}
	// No temp file, old log byte-identical, handle unchanged (not
	// closed), in-memory state unchanged.
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temp file present despite abort: %v", err)
	}
	logAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(logBefore, logAfter) {
		t.Fatal("log changed by failed compaction")
	}
	if q.file != fileBefore {
		t.Fatal("open log file closed/replaced by failure")
	}
	if q.StoredCount() != storedBefore || q.LogBytes() != snapshotBytes {
		t.Fatalf("in-memory state changed: stored=%d logBytes=%d",
			q.StoredCount(), q.LogBytes())
	}
	gotAfter, err := q.Get(ids[0])
	if err != nil || gotAfter.Attempts != gotBefore.Attempts ||
		gotAfter.Status != gotBefore.Status {
		t.Fatalf("item changed by failure: %v %+v", err, gotAfter)
	}
	for _, id := range ids {
		if _, err := q.Get(id); err != nil {
			t.Fatalf("item lost after failure: %v", err)
		}
	}

	// The queue remains usable: raise the limit again (operator),
	// append a new event, restart reads everything.
	q.opts.MaxLogBytes = 1 << 20
	itNew, _, err := q.Add(DirToMuse, "event", json.RawMessage(`{"text":"new"}`), "")
	if err != nil {
		t.Fatalf("add after failed compaction: %v", err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	q2, err := NewQueueWithOptions(path, QueueOptions{MaxActiveItems: 100})
	if err != nil {
		t.Fatalf("restart after failure: %v", err)
	}
	defer q2.Close()
	if q2.StoredCount() != storedBefore+1 {
		t.Fatalf("items after restart: %d instead of %d", q2.StoredCount(), storedBefore+1)
	}
	for _, id := range append(ids, itNew.ID) {
		if _, err := q2.Get(id); err != nil {
			t.Fatalf("item lost after restart: %v", err)
		}
	}
}
