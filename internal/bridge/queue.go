package bridge

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Directions of the bridge.
const (
	DirToOpenCode = "to_opencode" // Muse -> OpenCode
	DirToMuse     = "to_muse"     // OpenCode -> Muse
)

// Status of a message.
const (
	StatusPending   = "pending"
	StatusClaimed   = "claimed"
	StatusSending   = "sending" // prompt POST is imminent/running; recovery -> unknown
	StatusDone      = "done"
	StatusDelivered = "delivered" // delivered to OpenCode
	StatusDead      = "dead"      // too many failed attempts
	StatusUnknown   = "unknown"   // delivery outcome unknown, manual clarification, no auto-retry
)

var (
	ErrNotFound    = errors.New("message not found")
	ErrAlreadyDone = errors.New("message already done")
	ErrInvalidDir  = errors.New("invalid direction")
	ErrQueueFull   = errors.New("queue full")
	// ErrQueueLogFull is an ErrQueueFull (503): log limit reached,
	// the message was NOT accepted and nothing was silently deleted.
	ErrQueueLogFull = fmt.Errorf("%w: log file limit reached", ErrQueueFull)
	ErrDuplicate    = errors.New("idempotency key already present")
	ErrForbidden    = errors.New("access to this queue direction forbidden")
	// ErrReplyForbidden: reply_to belongs to no answerable
	// OpenCode task, or the session does not match (403).
	ErrReplyForbidden = errors.New("reply_to does not belong to an OpenCode task")
	// ErrReplyConflict: the task is not claimed at enqueue time
	// (or done without an existing reply) (409).
	ErrReplyConflict = errors.New("reply_to task is not claimed")
	ErrStorage       = errors.New("persistent queue storage in error state")
)

// Default values of the resource limits (review e05b94b).
const (
	DefaultMaxStoredItems      = 20000
	DefaultMaxQueueLogBytes    = 64 * 1024 * 1024
	DefaultDoneRetention       = 7 * 24 * time.Hour
	DefaultDeadLetterRetention = 30 * 24 * time.Hour
)

// QueueOptions bounds the queue resources. MaxActiveItems counts only
// pending+claimed+sending, MaxStoredItems by contrast ALL stored items
// (incl. done/delivered/dead), MaxLogBytes the log file size.
// Done/DeadLetterRetention control when finished or dead
// entries may be removed during compaction; pending/
// claimed are never removed. 0 fields = default values.
type QueueOptions struct {
	MaxActiveItems      int
	MaxStoredItems      int
	MaxLogBytes         int64
	DoneRetention       time.Duration
	DeadLetterRetention time.Duration
}

func (o QueueOptions) withDefaults() QueueOptions {
	if o.MaxActiveItems <= 0 {
		o.MaxActiveItems = 10000
	}
	if o.MaxStoredItems <= 0 {
		o.MaxStoredItems = DefaultMaxStoredItems
	}
	if o.MaxLogBytes <= 0 {
		o.MaxLogBytes = DefaultMaxQueueLogBytes
	}
	if o.DoneRetention <= 0 {
		o.DoneRetention = DefaultDoneRetention
	}
	if o.DeadLetterRetention <= 0 {
		o.DeadLetterRetention = DefaultDeadLetterRetention
	}
	return o
}

// Item is a message in the queue.
type Item struct {
	ID             string          `json:"id"`
	Direction      string          `json:"direction"`
	Kind           string          `json:"kind"`
	Payload        json.RawMessage `json:"payload"`
	Status         string          `json:"status"`
	Attempts       int             `json:"attempts"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	ClaimedUntil   *time.Time      `json:"claimed_until,omitempty"`
	LastError      string          `json:"last_error,omitempty"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	SessionID      string          `json:"session_id,omitempty"`
	// ReplyTo: for Muse replies, the ID of the to_muse task
	// whose orchestrator session is continued (correlation).
	ReplyTo string `json:"reply_to,omitempty"`
	// ReplyResume: taken over onto replies from the original to_muse task;
	// nil means the default true (start an agent turn).
	ReplyResume *bool `json:"reply_resume,omitempty"`
}

// event is an entry in the append-only log. The state is restored at startup
// by replay; that way a crash loses nothing
// that was confirmed (fsync before the response).
type event struct {
	Type string    `json:"type"` // add|claim|sending|ack|nack|delivered|unknown|dead
	At   time.Time `json:"at"`
	Item *Item     `json:"item,omitempty"`
	ID   string    `json:"id,omitempty"`
	Err  string    `json:"err,omitempty"`
	// For claim/nack:
	ClaimedUntil *time.Time `json:"claimed_until,omitempty"`
	Attempts     int        `json:"attempts,omitempty"`
	SessionID    string     `json:"session_id,omitempty"`
}

// Queue is a persistent, thread-safe message queue.
// Deliberately standard library only (no cgo/SQLite driver): append-only
// JSONL log with fsync + replay. For the expected load (one user,
// two agents) that is more than enough and clearly more robust
// than a single JSON file that would have to be replaced completely on every
// write.
// logFile abstracts the log file (fault injection in tests).
type logFile interface {
	Write([]byte) (int, error)
	Sync() error
	Close() error
}

func openAppendLog(path string) (logFile, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}
func openTempLog(path string) (logFile, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
}

type Queue struct {
	mu         sync.Mutex
	path       string
	persistent bool
	storageErr error // permanent error state (fail-closed)
	file       logFile
	// Fault-injection hooks (tests only; defaults in NewQueue).
	openAppend func(string) (logFile, error)
	openTemp   func(string) (logFile, error)
	renameFile func(string, string) error
	items      map[string]*Item
	byIdem     map[string]string // idempotency_key -> id
	opts       QueueOptions
	logBytes   int64 // current size of the queue log
	now        func() time.Time
}

func NewQueue(path string, maxItems int) (*Queue, error) {
	return NewQueueWithOptions(path, QueueOptions{MaxActiveItems: maxItems})
}

func NewQueueWithOptions(path string, opts QueueOptions) (*Queue, error) {
	q := &Queue{
		path:       path,
		persistent: path != "" && path != ":memory:",
		items:      make(map[string]*Item),
		byIdem:     make(map[string]string),
		opts:       opts.withDefaults(),
		now:        time.Now,
		openAppend: openAppendLog,
		openTemp:   openTempLog,
		renameFile: os.Rename,
	}
	if !q.persistent {
		return q, nil
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("queue directory: %w", err)
		}
	}
	if err := q.replay(); err != nil {
		return nil, err
	}
	f, err := q.openAppend(path)
	if err != nil {
		return nil, fmt.Errorf("open queue: %w", err)
	}
	q.file = f
	if st, err := os.Stat(path); err == nil {
		q.logBytes = st.Size()
	}
	// Recovery: a persisted sending means the non-
	// idempotent prompt POST may already have been executed
	// (or be about to happen). After a restart the outcome is
	// therefore unknown. Persist permanently as unknown (fsync),
	// never deliver again after lease expiry. If
	// persisting fails, the bridge does not start at all (fail-closed).
	var sending []string
	for id, it := range q.items {
		if it.Status == StatusSending {
			sending = append(sending, id)
		}
	}
	sort.Strings(sending)
	for _, id := range sending {
		if err := q.MarkUnknown(id, "recovery: delivery was in sending at restart, outcome unknown, manual clarification"); err != nil {
			f.Close()
			return nil, fmt.Errorf("queue recovery sending->unknown: %w", err)
		}
	}
	return q, nil
}

// LogBytes reports the current log size (tests/diagnostics).
func (q *Queue) LogBytes() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.logBytes
}

// StoredCount reports the total number of stored items.
func (q *Queue) StoredCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

func (q *Queue) replay() error {
	// O_RDWR, because a crash remnant at the end of the file must be removed before the append open
	// (see below). The queue needs write access anyway;
	// a read-only log could not be appended to.
	f, err := os.OpenFile(q.path, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read queue: %w", err)
	}
	defer f.Close()
	// Read line by line with newline detection (a scanner would not
	// reveal whether the final line was complete): only an
	// incomplete final line not terminated by a newline
	// may be ignored (crash mid-write, never
	// confirmed). Every faulty line inside the log is
	// by contrast a clear startup error instead of silent ignoring, so
	// corrupted entries do not get lost unnoticed. The
	// error message names only the line number, never the content
	// (could contain prompts).
	//
	// validEnd is the byte position directly after the final
	// fully validated, newline-terminated line.
	// A crash remnant beyond it is truncated to validEnd and
	// synced before NewQueue opens the file with O_APPEND.
	// Otherwise new events would be appended directly to the corrupted bytes
	// and the log would be unreadable at the next restart.
	// Complete (newline-terminated) corrupted lines
	// are by contrast never removed; they are a startup error.
	r := bufio.NewReaderSize(f, 64*1024)
	line := 0
	var validEnd, offset int64
	truncateCrashRest := func() error {
		if err := f.Truncate(validEnd); err != nil {
			return fmt.Errorf("truncate queue crash remnant: %w", err)
		}
		if err := f.Sync(); err != nil {
			return fmt.Errorf("queue crash remnant fsync: %w", err)
		}
		return nil
	}
	for {
		raw, err := readLogLine(r)
		complete := err == nil // line terminated by a newline
		if len(raw) > 0 {
			line++
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 {
				if complete {
					offset += int64(len(raw))
					validEnd = offset
				} else if errors.Is(err, io.EOF) {
					// Only whitespace without a newline at EOF: crash remnant.
					return truncateCrashRest()
				}
			} else {
				var ev event
				if jerr := json.Unmarshal(trimmed, &ev); jerr != nil {
					if !complete && errors.Is(err, io.EOF) {
						return truncateCrashRest() // torn final line
					}
					return fmt.Errorf("queue log corrupted: line %d is not valid JSON: %w", line, jerr)
				}
				if verr := validateEvent(ev); verr != nil {
					if !complete && errors.Is(err, io.EOF) {
						return truncateCrashRest() // torn final line
					}
					return fmt.Errorf("queue log corrupted: line %d: %w", line, verr)
				}
				q.apply(ev)
				if complete {
					offset += int64(len(raw))
					validEnd = offset
				} else if errors.Is(err, io.EOF) {
					// A content-complete event that only lacks the
					// terminating newline: keep it, but
					// add the newline and sync, so
					// the next append is not attached to the same
					// line.
					if _, werr := f.WriteAt([]byte{'\n'}, offset+int64(len(raw))); werr != nil {
						return fmt.Errorf("repair queue log: %w", werr)
					}
					if serr := f.Sync(); serr != nil {
						return fmt.Errorf("queue log fsync: %w", serr)
					}
					return nil
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read queue: %w", err)
		}
	}
}

// readLogLine reads one line incl. newline, capped at 4 MiB
// (as the scanner was before), so a corrupted file cannot
// occupy unbounded memory. io.EOF without a newline = torn
// final line.
func readLogLine(r *bufio.Reader) ([]byte, error) {
	const maxLine = 4 * 1024 * 1024
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		buf = append(buf, frag...)
		if len(buf) > maxLine {
			return nil, fmt.Errorf("queue log line longer than %d bytes", maxLine)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, err
	}
}

// validateEvent checks whether a replay entry is a known, complete
// event. Unknown types or missing required fields count as
// corrupted and must not be silently skipped.
func validateEvent(ev event) error {
	switch ev.Type {
	case "add":
		if ev.Item == nil || ev.Item.ID == "" {
			return errors.New("add event without item/ID")
		}
		if ev.Item.Direction != DirToOpenCode && ev.Item.Direction != DirToMuse {
			return errors.New("add event with invalid direction")
		}
	case "claim", "sending", "ack", "nack", "delivered", "dead", "unknown":
		if ev.ID == "" {
			return fmt.Errorf("%s event without ID", ev.Type)
		}
	default:
		return fmt.Errorf("unknown event type %q", ev.Type)
	}
	return nil
}

func (q *Queue) apply(ev event) {
	switch ev.Type {
	case "add":
		if ev.Item != nil {
			cp := *ev.Item
			q.items[cp.ID] = &cp
			if cp.IdempotencyKey != "" {
				q.byIdem[idemKey(cp.Direction, cp.IdempotencyKey)] = cp.ID
			}
		}
	case "claim":
		if it := q.items[ev.ID]; it != nil {
			it.Status = StatusClaimed
			it.ClaimedUntil = ev.ClaimedUntil
			it.UpdatedAt = ev.At
		}
	case "sending":
		if it := q.items[ev.ID]; it != nil {
			it.Status = StatusSending
			it.ClaimedUntil = nil
			it.UpdatedAt = ev.At
		}
	case "ack":
		if it := q.items[ev.ID]; it != nil {
			it.Status = StatusDone
			it.ClaimedUntil = nil
			it.UpdatedAt = ev.At
		}
	case "nack":
		if it := q.items[ev.ID]; it != nil {
			it.Status = StatusPending
			it.ClaimedUntil = nil
			it.Attempts = ev.Attempts
			it.LastError = ev.Err
			it.UpdatedAt = ev.At
		}
	case "delivered":
		if it := q.items[ev.ID]; it != nil {
			it.Status = StatusDelivered
			it.ClaimedUntil = nil
			it.SessionID = ev.SessionID
			it.UpdatedAt = ev.At
		}
	case "unknown":
		if it := q.items[ev.ID]; it != nil {
			it.Status = StatusUnknown
			it.ClaimedUntil = nil
			it.Attempts = ev.Attempts
			it.LastError = ev.Err
			it.UpdatedAt = ev.At
		}
	case "dead":
		if it := q.items[ev.ID]; it != nil {
			it.Status = StatusDead
			it.ClaimedUntil = nil
			it.Attempts = ev.Attempts
			it.LastError = ev.Err
			it.UpdatedAt = ev.At
		}
	}
}

// failStorage puts the persistent queue permanently into an error state.
// The caller holds q.mu. Confirmed data stays in the log; no in-memory
// continued operation, no success response without secured persistence.
func (q *Queue) failStorage(err error) error {
	if q.storageErr == nil {
		q.storageErr = fmt.Errorf("%w: %v", ErrStorage, err)
	}
	return q.storageErr
}
func (q *Queue) storageCheckLocked() error {
	if q.storageErr != nil {
		return q.storageErr
	}
	if q.persistent && q.file == nil {
		return q.failStorage(errors.New("log file not open"))
	}
	return nil
}

// appendEvent writes an event and fsyncs before the caller gets a
// success response. The caller holds q.mu.
func (q *Queue) appendEvent(ev event) error {
	if err := q.storageCheckLocked(); err != nil {
		return err
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	line := append(raw, '\n')
	// Log growth limit: if the event would breach the limit, compact
	// first (removes only expired done/dead past retention
	// and old event history). If that is not enough, the event is
	// rejected (ErrQueueLogFull) instead of silently deleting data or
	// letting the file grow unbounded. The caller receives
	// the error; the message is not lost, it was only
	// not accepted, or its state stays unchanged.
	if q.logBytes+int64(len(line)) > q.opts.MaxLogBytes {
		if cerr := q.compactLocked(); cerr != nil {
			return cerr
		}
		if q.logBytes+int64(len(line)) > q.opts.MaxLogBytes {
			return ErrQueueLogFull
		}
	}
	if !q.persistent {
		q.logBytes += int64(len(line))
		q.apply(ev)
		return nil
	}
	n, err := q.file.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return q.failStorage(fmt.Errorf("write queue: %w", err))
	}
	if err := q.file.Sync(); err != nil {
		return q.failStorage(fmt.Errorf("queue fsync: %w", err))
	}
	q.logBytes += int64(len(line))
	q.apply(ev)
	return nil
}

// idemKey namespaces idempotency keys per direction, so a
// key of one direction reveals no ID of the other direction
// or blocks its delivery.
func idemKey(direction, key string) string { return direction + "\x00" + key }

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand practically never fails; fallback with time.
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// Add creates a message. With an IdempotencyKey, resending
// the same task is safe: the existing ID comes back
// (duplicate=true) instead of delivering twice.
func (q *Queue) Add(direction, kind string, payload json.RawMessage, idempotencyKey string) (item *Item, duplicate bool, err error) {
	if direction != DirToOpenCode && direction != DirToMuse {
		return nil, false, ErrInvalidDir
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.addLocked(direction, kind, payload, idempotencyKey, nil)
}

// addLocked is like Add, the caller holds q.mu. That way composite
// operations (AddReply) can run the status check and enqueue atomically under
// the same lock. inheritedReplyResume takes over, for
// replies, the transport setting of the original task.
func (q *Queue) addLocked(direction, kind string, payload json.RawMessage, idempotencyKey string, inheritedReplyResume *bool) (item *Item, duplicate bool, err error) {
	if idempotencyKey != "" {
		if id, ok := q.byIdem[idemKey(direction, idempotencyKey)]; ok {
			cp := *q.items[id]
			return &cp, true, nil
		}
	}
	// Check limits: active (pending+claimed+sending), total stored
	// (incl. done/delivered/dead). On reaching them, compact first
	// (only expired entries past retention drop out), then
	// check again. If it stays full, the new message is
	// rejected with ErrQueueFull; nothing is silently deleted.
	for attempt := 0; ; attempt++ {
		active := 0
		for _, it := range q.items {
			if it.Status == StatusPending || it.Status == StatusClaimed || it.Status == StatusSending {
				active++
			}
		}
		if active < q.opts.MaxActiveItems && len(q.items) < q.opts.MaxStoredItems {
			break
		}
		if attempt > 0 {
			return nil, false, ErrQueueFull
		}
		if err := q.compactLocked(); err != nil {
			return nil, false, err
		}
	}
	// Take the session correlation from the payload, so it
	// stands persistently in the item (claim response, recovery, routing)
	// and is not only hidden in the raw payload. Invalid/
	// missing fields stay empty; the server validates.
	var corr struct {
		SessionID   string `json:"session_id"`
		ReplyTo     string `json:"reply_to"`
		ReplyResume *bool  `json:"reply_resume"`
	}
	_ = json.Unmarshal(payload, &corr)
	replyResume := corr.ReplyResume
	if inheritedReplyResume != nil {
		v := *inheritedReplyResume
		replyResume = &v
	}
	now := q.now().UTC()
	it := &Item{
		SessionID:      corr.SessionID,
		ReplyTo:        corr.ReplyTo,
		ReplyResume:    replyResume,
		ID:             newID(),
		Direction:      direction,
		Kind:           kind,
		Payload:        append(json.RawMessage(nil), payload...),
		Status:         StatusPending,
		CreatedAt:      now,
		UpdatedAt:      now,
		IdempotencyKey: idempotencyKey,
	}
	if err := q.appendEvent(event{Type: "add", At: now, Item: it}); err != nil {
		return nil, false, err
	}
	cp := *q.items[it.ID]
	return &cp, false, nil
}

// AddReply enqueues a Muse reply to a to_muse task
// atomically: status check, session check, duplicate detection and
// enqueue run under the same lock. A parallel ack or
// claim lease expiry therefore cannot change the status between check
// and enqueue.
//   - claimed: exactly one reply is enqueued; parallel
//     identical replies receive duplicate=true.
//   - done: only an already existing reply is confirmed as a
//     duplicate, otherwise ErrReplyConflict.
//   - pending/dead/unknown/sending/delivered: ErrReplyConflict.
//   - Unknown ID, wrong direction/kind or wrong session:
//     ErrReplyForbidden.
//
// The idempotency key is always derived from replyTo.
func (q *Queue) AddReply(replyTo, sessionID, kind string, payload json.RawMessage) (item *Item, duplicate bool, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	orig := q.items[replyTo]
	if orig == nil || orig.Direction != DirToMuse || (orig.Kind != "event" && orig.Kind != "result") {
		return nil, false, ErrReplyForbidden
	}
	origSession := orig.SessionID
	if origSession == "" {
		var op struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(orig.Payload, &op) == nil {
			origSession = op.SessionID
		}
	}
	if origSession == "" || sessionID != origSession {
		return nil, false, ErrReplyForbidden
	}
	// Recognise an existing reply via the derived
	// idempotency key and (for legacy stock without a key)
	// via ReplyTo.
	var existing *Item
	if id, ok := q.byIdem[idemKey(DirToOpenCode, "reply:"+replyTo)]; ok {
		existing = q.items[id]
	}
	if existing == nil {
		for _, it := range q.items {
			if it.Direction == DirToOpenCode && it.ReplyTo == replyTo {
				existing = it
				break
			}
		}
	}
	switch effectiveStatus(orig, q.now()) {
	case StatusClaimed:
		if existing != nil {
			cp := *existing
			return &cp, true, nil
		}
		return q.addLocked(DirToOpenCode, kind, payload, "reply:"+replyTo, orig.ReplyResume)
	case StatusDone:
		if existing != nil {
			cp := *existing
			return &cp, true, nil
		}
		return nil, false, ErrReplyConflict
	default:
		return nil, false, ErrReplyConflict
	}
}

// List returns messages filtered, oldest first.
// Expired claims count as pending again (visibility timeout).
func (q *Queue) List(direction, status string, limit int) []*Item {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.listLocked(direction, status, limit)
}

func (q *Queue) listLocked(direction, status string, limit int) []*Item {
	now := q.now()
	var out []*Item
	for _, it := range q.items {
		eff := effectiveStatus(it, now)
		if direction != "" && it.Direction != direction {
			continue
		}
		if status != "" && eff != status {
			continue
		}
		cp := *it
		cp.Status = eff
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func effectiveStatus(it *Item, now time.Time) string {
	if it.Status == StatusClaimed && it.ClaimedUntil != nil && now.After(*it.ClaimedUntil) {
		return StatusPending
	}
	return it.Status
}

// Claim reserves the oldest pending message of a direction for the
// lease duration. That way Muse/OpenCode workers can poll in parallel without
// processing the same message twice. Without an ack it becomes visible again after
// lease expiry (at-least-once).
func (q *Queue) Claim(direction string, lease time.Duration) (*Item, error) {
	if direction != DirToOpenCode && direction != DirToMuse {
		return nil, ErrInvalidDir
	}
	if lease <= 0 {
		lease = 2 * time.Minute
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	pending := q.listLocked(direction, StatusPending, 1)
	if len(pending) == 0 {
		return nil, nil
	}
	now := q.now().UTC()
	until := now.Add(lease)
	if err := q.appendEvent(event{Type: "claim", At: now, ID: pending[0].ID, ClaimedUntil: &until}); err != nil {
		return nil, err
	}
	cp := *q.items[pending[0].ID]
	return &cp, nil
}

// Ack marks a message as done. Idempotent: a second ack is ok,
// an unknown ID is an error.
func (q *Queue) Ack(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	it := q.items[id]
	if it == nil {
		return ErrNotFound
	}
	if it.Status == StatusDone || it.Status == StatusDelivered {
		return nil
	}
	if it.Status == StatusSending {
		return ErrAlreadyDone
	}
	return q.appendEvent(event{Type: "ack", At: q.now().UTC(), ID: id})
}

// Nack returns a message to the queue and counts the attempt.
// After maxAttempts it becomes dead (dead-letter) instead of circling forever.
func (q *Queue) Nack(id, errText string, maxAttempts int) (dead bool, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	it := q.items[id]
	if it == nil {
		return false, ErrNotFound
	}
	if it.Status == StatusDone || it.Status == StatusDelivered || it.Status == StatusDead || it.Status == StatusUnknown {
		return it.Status == StatusDead, ErrAlreadyDone
	}
	attempts := it.Attempts + 1
	now := q.now().UTC()
	if maxAttempts > 0 && attempts >= maxAttempts {
		return true, q.appendEvent(event{Type: "dead", At: now, ID: id, Attempts: attempts, Err: errText})
	}
	return false, q.appendEvent(event{Type: "nack", At: now, ID: id, Attempts: attempts, Err: errText})
}

// AckDirection is like Ack, but only for messages of the given direction.
// External roles (Muse) may only confirm to_muse; an ID from
// to_opencode yields ErrForbidden and stays unchanged.
func (q *Queue) AckDirection(id, direction string) error {
	q.mu.Lock()
	it := q.items[id]
	if it == nil {
		q.mu.Unlock()
		return ErrNotFound
	}
	if it.Direction != direction {
		q.mu.Unlock()
		return ErrForbidden
	}
	q.mu.Unlock()
	return q.Ack(id)
}

// NackDirection is like Nack, but only for the given direction.
func (q *Queue) NackDirection(id, direction, errText string, maxAttempts int) (bool, error) {
	q.mu.Lock()
	it := q.items[id]
	if it == nil {
		q.mu.Unlock()
		return false, ErrNotFound
	}
	if it.Direction != direction {
		q.mu.Unlock()
		return false, ErrForbidden
	}
	q.mu.Unlock()
	return q.Nack(id, errText, maxAttempts)
}

// HasKnownSession reports whether the session is known to the bridge:
// either delivered to OpenCode itself (Muse -> OpenCode) or reported by
// an OpenCode orchestrator session via webhook
// (OpenCode -> Muse, payload session_id). Only such sessions may
// Muse continue; foreign/guessed IDs stay forbidden. Older
// items without Item.SessionID are recognised via their payload.
func (q *Queue) HasKnownSession(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, it := range q.items {
		sid := it.SessionID
		if sid == "" {
			var corr struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(it.Payload, &corr)
			sid = corr.SessionID
		}
		if sid != sessionID {
			continue
		}
		if it.Direction == DirToMuse && (it.Kind == "event" || it.Kind == "result") {
			return true
		}
		if it.Direction == DirToOpenCode && it.Status == StatusDelivered {
			return true
		}
	}
	return false
}

// MarkSending persists (appendEvent fsyncs) the sending state.
// Only after a successful MarkSending may the non-idempotent
// prompt POST to OpenCode happen. If persisting fails,
// the previous state stays unchanged and nothing may be sent.
// After a restart, sending becomes permanently unknown in NewQueue.
func (q *Queue) MarkSending(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	it := q.items[id]
	if it == nil {
		return ErrNotFound
	}
	if it.Direction != DirToOpenCode {
		return ErrForbidden
	}
	if it.Status != StatusPending && it.Status != StatusClaimed {
		return ErrAlreadyDone
	}
	return q.appendEvent(event{Type: "sending", At: q.now().UTC(), ID: id})
}

// MarkDelivered: delivered to OpenCode (with session ID for follow-ups).
// Only from sending, so delivered can never arise without previously persisted
// sending (and thus without recovery protection).
func (q *Queue) MarkDelivered(id, sessionID string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	it := q.items[id]
	if it == nil {
		return ErrNotFound
	}
	if it.Status != StatusSending {
		return ErrAlreadyDone
	}
	return q.appendEvent(event{Type: "delivered", At: q.now().UTC(), ID: id, SessionID: sessionID})
}

// MarkUnknown: delivery outcome unknown (prompt possibly executed).
// Safe final state for manual clarification; the worker never delivers again.
func (q *Queue) MarkUnknown(id, errText string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	it := q.items[id]
	if it == nil {
		return ErrNotFound
	}
	if it.Status == StatusUnknown {
		return nil
	}
	if it.Status != StatusSending {
		return ErrAlreadyDone
	}
	return q.appendEvent(event{Type: "unknown", At: q.now().UTC(), ID: id, Attempts: it.Attempts + 1, Err: errText})
}

// Get returns a single message.
func (q *Queue) Get(id string) (*Item, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	it := q.items[id]
	if it == nil {
		return nil, ErrNotFound
	}
	cp := *it
	cp.Status = effectiveStatus(it, q.now())
	return &cp, nil
}

// Compact rewrites the log (only current states as add events with
// status). Prevents unbounded growth. Safe: temp file first,
// fsync, then atomic rename.
//
// Retention: done/delivered older than DoneRetention (default 7 days)
// and dead older than DeadLetterRetention (default 30 days) drop
// out. pending/claimed/sending/unknown and unexpired entries are never
// removed; compaction therefore silently deletes no still relevant
// message.
func (q *Queue) Compact() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.compactLocked()
}

// compactLocked: the caller holds q.mu.
func (q *Queue) compactLocked() error {
	if err := q.storageCheckLocked(); err != nil {
		return err
	}
	now := q.now().UTC()
	items := make([]*Item, 0, len(q.items))
	for _, it := range q.items {
		if (it.Status == StatusDone || it.Status == StatusDelivered) && now.Sub(it.UpdatedAt) > q.opts.DoneRetention {
			continue
		}
		if it.Status == StatusDead && now.Sub(it.UpdatedAt) > q.opts.DeadLetterRetention {
			continue
		}
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	// MaxLogBytes also applies to the snapshot, not only to
	// individual append events. Therefore first determine the snapshot size
	// bounded during serialisation: each item
	// is marshalled individually and discarded (no unboundedly
	// growing bytes.Buffer), and as soon as the sum exceeds the limit,
	// compaction aborts with an error --
	// before the temporary snapshot file is written, the open
	// log file is closed, or the in-memory state is changed.
	// The previous log and all items then stay
	// unchanged (no silent deletion).
	var snapshotBytes int64
	for _, it := range items {
		raw, err := json.Marshal(event{Type: "add", At: now, Item: it})
		if err != nil {
			return err
		}
		lineBytes := int64(len(raw)) + 1 // incl. newline
		if lineBytes > q.opts.MaxLogBytes-snapshotBytes {
			return fmt.Errorf("%w: snapshot exceeds the log file limit", ErrQueueLogFull)
		}
		snapshotBytes += lineBytes
	}
	if q.persistent {
		tmp := q.path + ".tmp"
		f, err := q.openTemp(tmp)
		if err != nil {
			return q.failStorage(err)
		}
		cleanup := func(err error) error {
			f.Close()
			os.Remove(tmp)
			return q.failStorage(err)
		}
		// Write the snapshot streaming into the temp file; the
		// size was already checked against MaxLogBytes above.
		w := bufio.NewWriter(f)
		for _, it := range items {
			raw, err := json.Marshal(event{Type: "add", At: now, Item: it})
			if err != nil {
				return cleanup(err)
			}
			if _, err := w.Write(raw); err != nil {
				return cleanup(err)
			}
			if err := w.WriteByte('\n'); err != nil {
				return cleanup(err)
			}
		}
		if err := w.Flush(); err != nil {
			return cleanup(err)
		}
		if err := f.Sync(); err != nil {
			return cleanup(err)
		}
		if err := f.Close(); err != nil {
			os.Remove(tmp)
			return q.failStorage(err)
		}
		if q.file != nil {
			q.file.Close()
			q.file = nil
		}
		if err := q.renameFile(tmp, q.path); err != nil {
			os.Remove(tmp)
			// Fail-closed: no continued operation, even if the old log
			// would still be readable. Confirmed data stays in the old log.
			return q.failStorage(fmt.Errorf("rename queue snapshot: %w", err))
		}
		nf, err := q.openAppend(q.path)
		if err != nil {
			// The snapshot is persistent; a nil handle must never be
			// interpreted as in-memory.
			return q.failStorage(fmt.Errorf("open queue after compaction: %w", err))
		}
		q.file = nf
	}
	q.logBytes = snapshotBytes
	// Align the in-memory state with the compacted set.
	q.items = make(map[string]*Item)
	q.byIdem = make(map[string]string)
	for _, it := range items {
		cp := *it
		q.items[cp.ID] = &cp
		if cp.IdempotencyKey != "" {
			q.byIdem[idemKey(cp.Direction, cp.IdempotencyKey)] = cp.ID
		}
	}
	return nil
}

func (q *Queue) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.file != nil {
		err := q.file.Close()
		q.file = nil
		if q.persistent && q.storageErr == nil {
			q.storageErr = fmt.Errorf("%w: closed", ErrStorage)
		}
		return err
	}
	if q.persistent && q.storageErr == nil {
		q.storageErr = fmt.Errorf("%w: closed", ErrStorage)
	}
	return nil
}
