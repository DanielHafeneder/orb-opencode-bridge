package bridge

import (
	"bufio"
	"bytes"
	"crypto/sha256"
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

// Persistent replay protection (review e05b94b): used nonces are stored
// in a small append-only JSONL file in the same dedicated volume
// as the queue, so a bridge restart inside the
// replay window (±5 minutes) still rejects an already used nonce.
// Deliberately no database: one file, fsync before the success response,
// entries expire after the replay window and get compacted.
//
// Only the SHA-256 hash of role+nonce is stored, never the nonce
// itself and never a secret/prompt. A nonce is consumed only after a valid
// signature (see Verifier.VerifyRequest), so an attacker
// without the secret cannot burn nonces persistently either.
// If writing fails, the request is rejected
// (fail-closed) instead of letting it through without replay protection.
//
// Assumption: exactly one bridge instance per volume (as with the queue).
type NonceStore struct {
	mu         sync.Mutex
	path       string
	persistent bool
	storageErr error
	file       logFile
	openAppend func(string) (logFile, error)
	openTemp   func(string) (logFile, error)
	renameFile func(string, string) error
	entries    map[string]time.Time // hash -> expiry time
	lines      int                  // lines in the file (compaction)
	now        func() time.Time
}

type nonceRecord struct {
	Hash    string `json:"h"`
	Expires int64  `json:"exp"` // Unix seconds
}

func nonceHash(role Role, nonce string) string {
	sum := sha256.Sum256([]byte(string(role) + "\x00" + nonce))
	return hex.EncodeToString(sum[:])
}

// NewNonceStore opens/loads the nonce file. ":memory:"/empty = process
// memory only (tests). Corrupted complete lines are a
// startup error (no content in the message); a torn final
// line without a newline is truncated as a crash remnant, as with the queue:
// it was never confirmed, and its request received no
// success response.
func NewNonceStore(path string) (*NonceStore, error) {
	s := &NonceStore{path: path, persistent: path != "" && path != ":memory:", entries: make(map[string]time.Time), now: time.Now, openAppend: openAppendLog, openTemp: openTempLog, renameFile: os.Rename}
	if !s.persistent {
		return s, nil
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("nonce directory: %w", err)
		}
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	f, err := s.openAppend(path)
	if err != nil {
		return nil, fmt.Errorf("open nonce file: %w", err)
	}
	s.file = f
	// Remove expired entries from the file at startup.
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now())
	if s.lines > len(s.entries) {
		if err := s.compactLocked(); err != nil {
			f.Close()
			return nil, err
		}
	}
	return s, nil
}

func (s *NonceStore) load() error {
	f, err := os.OpenFile(s.path, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read nonce file: %w", err)
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	line := 0
	var validEnd, offset int64
	for {
		raw, rerr := readLogLine(r)
		complete := rerr == nil
		if len(raw) > 0 {
			line++
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 {
				if complete {
					offset += int64(len(raw))
					validEnd = offset
				} else if errors.Is(rerr, io.EOF) {
					return s.truncate(f, validEnd)
				}
			} else {
				var rec nonceRecord
				if jerr := json.Unmarshal(trimmed, &rec); jerr != nil || len(rec.Hash) != 64 || rec.Expires <= 0 {
					if !complete && errors.Is(rerr, io.EOF) {
						return s.truncate(f, validEnd)
					}
					return fmt.Errorf("nonce file corrupted: line %d", line)
				}
				if _, herr := hex.DecodeString(rec.Hash); herr != nil {
					if !complete && errors.Is(rerr, io.EOF) {
						return s.truncate(f, validEnd)
					}
					return fmt.Errorf("nonce file corrupted: line %d", line)
				}
				exp := time.Unix(rec.Expires, 0)
				if prev, ok := s.entries[rec.Hash]; !ok || exp.After(prev) {
					s.entries[rec.Hash] = exp
				}
				s.lines++
				if complete {
					offset += int64(len(raw))
					validEnd = offset
				} else if errors.Is(rerr, io.EOF) {
					if _, werr := f.WriteAt([]byte{'\n'}, offset+int64(len(raw))); werr != nil {
						return fmt.Errorf("repair nonce file: %w", werr)
					}
					return f.Sync()
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			return fmt.Errorf("read nonce file: %w", rerr)
		}
	}
}

func (s *NonceStore) truncate(f *os.File, validEnd int64) error {
	if err := f.Truncate(validEnd); err != nil {
		return fmt.Errorf("truncate nonce crash remnant: %w", err)
	}
	return f.Sync()
}

func (s *NonceStore) pruneLocked(now time.Time) {
	for h, exp := range s.entries {
		if now.After(exp) {
			delete(s.entries, h)
		}
	}
}

func (s *NonceStore) failStorage(err error) error {
	if s.storageErr == nil {
		s.storageErr = fmt.Errorf("persistent nonce storage in error state: %v", err)
	}
	return s.storageErr
}
func (s *NonceStore) storageCheckLocked() error {
	if s.storageErr != nil {
		return s.storageErr
	}
	if s.persistent && s.file == nil {
		return s.failStorage(errors.New("nonce file not open"))
	}
	return nil
}

// Consume reports seen=true when the nonce of this role was already
// consumed. Otherwise it is consumed persistently (append +
// fsync) before the request proceeds.
func (s *NonceStore) Consume(role Role, nonce string, expires, now time.Time) (seen bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.storageCheckLocked(); err != nil {
		return false, err
	}
	s.pruneLocked(now)
	h := nonceHash(role, nonce)
	if _, ok := s.entries[h]; ok {
		return true, nil
	}
	if s.persistent {
		raw, merr := json.Marshal(nonceRecord{Hash: h, Expires: expires.Unix()})
		if merr != nil {
			return false, merr
		}
		line := append(raw, '\n')
		n, werr := s.file.Write(line)
		if werr == nil && n != len(line) {
			werr = io.ErrShortWrite
		}
		if werr != nil {
			return false, s.failStorage(fmt.Errorf("write nonce: %w", werr))
		}
		if serr := s.file.Sync(); serr != nil {
			return false, s.failStorage(fmt.Errorf("nonce fsync: %w", serr))
		}
		s.lines++
	}
	s.entries[h] = expires
	// Keep the file small: entries live at most ~10 minutes, and the
	// rate limit bounds their number. Compact as soon as the file
	// has clearly more lines than valid entries.
	if s.persistent && s.lines > 1024 && s.lines > 2*len(s.entries) {
		if cerr := s.compactLocked(); cerr != nil {
			return false, cerr
		}
	}
	return false, nil
}

// compactLocked rewrites only valid entries (temp file + fsync +
// atomic rename). The caller holds s.mu.
func (s *NonceStore) compactLocked() error {
	if err := s.storageCheckLocked(); err != nil {
		return err
	}
	if !s.persistent {
		return nil
	}
	hashes := make([]string, 0, len(s.entries))
	for h := range s.entries {
		hashes = append(hashes, h)
	}
	sort.Strings(hashes)
	var buf bytes.Buffer
	for _, h := range hashes {
		raw, err := json.Marshal(nonceRecord{Hash: h, Expires: s.entries[h].Unix()})
		if err != nil {
			return err
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	tmp := s.path + ".tmp"
	f, err := s.openTemp(tmp)
	if err != nil {
		return s.failStorage(err)
	}
	cleanup := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return s.failStorage(err)
	}
	if n, err := f.Write(buf.Bytes()); err != nil || n != buf.Len() {
		if err == nil {
			err = io.ErrShortWrite
		}
		return cleanup(err)
	}
	if err := f.Sync(); err != nil {
		return cleanup(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return s.failStorage(err)
	}
	s.file.Close()
	s.file = nil
	if err := s.renameFile(tmp, s.path); err != nil {
		os.Remove(tmp)
		return s.failStorage(fmt.Errorf("rename nonce snapshot: %w", err))
	}
	nf, err := s.openAppend(s.path)
	if err != nil {
		return s.failStorage(fmt.Errorf("open nonce file after compaction: %w", err))
	}
	s.file = nf
	s.lines = len(hashes)
	return nil
}

func (s *NonceStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != nil {
		err := s.file.Close()
		s.file = nil
		if s.persistent && s.storageErr == nil {
			s.storageErr = errors.New("persistent nonce storage in error state: closed")
		}
		return err
	}
	if s.persistent && s.storageErr == nil {
		s.storageErr = errors.New("persistent nonce storage in error state: closed")
	}
	return nil
}

// Count is for tests.
func (s *NonceStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now())
	return len(s.entries)
}
