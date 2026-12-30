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

// Persistenter Replay-Schutz (Review e05b94b): Verwendete Nonces werden
// in einer kleinen append-only JSONL-Datei im selben dedizierten Volume
// wie die Queue gespeichert, damit ein Bridge-Neustart innerhalb des
// Replay-Fensters (±5 Minuten) eine bereits verwendete Nonce weiterhin
// ablehnt. Bewusst keine Datenbank: eine Datei, fsync vor Erfolgsantwort,
// Eintraege laufen nach dem Replay-Fenster ab und werden kompaktiert.
//
// Gespeichert wird nur der SHA-256-Hash aus Rolle+Nonce, nie die Nonce
// selbst und nie ein Secret/Prompt. Eine Nonce wird erst nach gueltiger
// Signatur verbraucht (siehe Verifier.VerifyRequest), ein Angreifer
// ohne Secret kann also auch persistent keine Nonces verbrennen.
// Schlaegt das Schreiben fehl, wird der Request abgelehnt
// (fail-closed), statt ihn ohne Replay-Schutz durchzulassen.
//
// Annahme: genau eine Bridge-Instanz pro Volume (wie bei der Queue).
type NonceStore struct {
	mu         sync.Mutex
	path       string
	persistent bool
	storageErr error
	file       logFile
	openAppend func(string) (logFile, error)
	openTemp   func(string) (logFile, error)
	renameFile func(string, string) error
	entries    map[string]time.Time // hash -> Ablaufzeit
	lines      int                  // Zeilen in der Datei (Kompaktierung)
	now        func() time.Time
}

type nonceRecord struct {
	Hash    string `json:"h"`
	Expires int64  `json:"exp"` // Unix-Sekunden
}

func nonceHash(role Role, nonce string) string {
	sum := sha256.Sum256([]byte(string(role) + "\x00" + nonce))
	return hex.EncodeToString(sum[:])
}

// NewNonceStore oeffnet/lädt die Nonce-Datei. ":memory:"/leer = nur
// Prozessspeicher (Tests). Beschaedigte vollstaendige Zeilen sind ein
// Startfehler (kein Inhalt in der Meldung), eine abgerissene letzte
// Zeile ohne Newline wird wie bei der Queue als Crash-Rest gekuerzt:
// Sie wurde nie bestaetigt, der zugehoerige Request bekam keine
// Erfolgsantwort.
func NewNonceStore(path string) (*NonceStore, error) {
	s := &NonceStore{path: path, persistent: path != "" && path != ":memory:", entries: make(map[string]time.Time), now: time.Now, openAppend: openAppendLog, openTemp: openTempLog, renameFile: os.Rename}
	if !s.persistent {
		return s, nil
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("Nonce-Verzeichnis: %w", err)
		}
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	f, err := s.openAppend(path)
	if err != nil {
		return nil, fmt.Errorf("Nonce-Datei oeffnen: %w", err)
	}
	s.file = f
	// Abgelaufene Eintraege beim Start aus der Datei entfernen.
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
		return fmt.Errorf("Nonce-Datei lesen: %w", err)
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
					return fmt.Errorf("Nonce-Datei beschaedigt: Zeile %d", line)
				}
				if _, herr := hex.DecodeString(rec.Hash); herr != nil {
					if !complete && errors.Is(rerr, io.EOF) {
						return s.truncate(f, validEnd)
					}
					return fmt.Errorf("Nonce-Datei beschaedigt: Zeile %d", line)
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
						return fmt.Errorf("Nonce-Datei reparieren: %w", werr)
					}
					return f.Sync()
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			return fmt.Errorf("Nonce-Datei lesen: %w", rerr)
		}
	}
}

func (s *NonceStore) truncate(f *os.File, validEnd int64) error {
	if err := f.Truncate(validEnd); err != nil {
		return fmt.Errorf("Nonce-Crash-Rest kuerzen: %w", err)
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
		s.storageErr = fmt.Errorf("persistenter Nonce-Speicher im Fehlerzustand: %v", err)
	}
	return s.storageErr
}
func (s *NonceStore) storageCheckLocked() error {
	if s.storageErr != nil {
		return s.storageErr
	}
	if s.persistent && s.file == nil {
		return s.failStorage(errors.New("Nonce-Datei nicht offen"))
	}
	return nil
}

// Consume meldet seen=true, wenn die Nonce dieser Rolle bereits
// verbraucht wurde. Sonst wird sie persistent verbraucht (append +
// fsync), bevor der Request weiterlaeuft.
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
			return false, s.failStorage(fmt.Errorf("Nonce schreiben: %w", werr))
		}
		if serr := s.file.Sync(); serr != nil {
			return false, s.failStorage(fmt.Errorf("Nonce fsync: %w", serr))
		}
		s.lines++
	}
	s.entries[h] = expires
	// Datei klein halten: Eintraege leben max. ~10 Minuten, die
	// Rate-Limit begrenzt die Zahl. Kompaktieren, sobald die Datei
	// deutlich mehr Zeilen als gueltige Eintraege hat.
	if s.persistent && s.lines > 1024 && s.lines > 2*len(s.entries) {
		if cerr := s.compactLocked(); cerr != nil {
			return false, cerr
		}
	}
	return false, nil
}

// compactLocked schreibt nur gueltige Eintraege neu (Temp + fsync +
// atomares Rename). Caller haelt s.mu.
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
		return s.failStorage(fmt.Errorf("Nonce-Snapshot umbenennen: %w", err))
	}
	nf, err := s.openAppend(s.path)
	if err != nil {
		return s.failStorage(fmt.Errorf("Nonce-Datei nach Kompaktierung oeffnen: %w", err))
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
			s.storageErr = errors.New("persistenter Nonce-Speicher im Fehlerzustand: geschlossen")
		}
		return err
	}
	if s.persistent && s.storageErr == nil {
		s.storageErr = errors.New("persistenter Nonce-Speicher im Fehlerzustand: geschlossen")
	}
	return nil
}

// Count ist fuer Tests.
func (s *NonceStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now())
	return len(s.entries)
}
