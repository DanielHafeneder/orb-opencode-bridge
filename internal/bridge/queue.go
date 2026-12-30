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

// Richtungen der Bridge.
const (
	DirToOpenCode = "to_opencode" // Orb -> OpenCode
	DirToOrb      = "to_orb"      // OpenCode -> Orb
)

// Status einer Nachricht.
const (
	StatusPending   = "pending"
	StatusClaimed   = "claimed"
	StatusDone      = "done"
	StatusDelivered = "delivered" // an OpenCode zugestellt
	StatusDead      = "dead"      // zu viele Fehlversuche
)

var (
	ErrNotFound    = errors.New("Nachricht nicht gefunden")
	ErrAlreadyDone = errors.New("Nachricht bereits erledigt")
	ErrInvalidDir  = errors.New("ungueltige Richtung")
	ErrQueueFull   = errors.New("Queue voll")
	ErrDuplicate   = errors.New("Idempotenz-Schluessel bereits vorhanden")
	ErrForbidden   = errors.New("Zugriff auf diese Queue-Richtung verboten")
)

// Item ist eine Nachricht in der Queue.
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
}

// event ist ein Eintrag im append-only Log. Der Zustand wird beim Start
// durch Replay wiederhergestellt; so geht bei einem Absturz nichts verloren,
// was bestaetigt wurde (fsync vor Antwort).
type event struct {
	Type string    `json:"type"` // add|claim|ack|nack|delivered|dead
	At   time.Time `json:"at"`
	Item *Item     `json:"item,omitempty"`
	ID   string    `json:"id,omitempty"`
	Err  string    `json:"err,omitempty"`
	// Fuer claim/nack:
	ClaimedUntil *time.Time `json:"claimed_until,omitempty"`
	Attempts     int        `json:"attempts,omitempty"`
	SessionID    string     `json:"session_id,omitempty"`
}

// Queue ist eine persistente, thread-sichere Nachrichten-Queue.
// Bewusst nur Standardbibliothek (kein cgo/SQLite-Treiber): append-only
// JSONL-Log mit fsync + Replay. Fuer die erwartete Last (ein Nutzer,
// zwei Agenten) ist das mehr als ausreichend und deutlich robuster
// als eine einzelne JSON-Datei, die bei jedem Schreiben komplett
// ersetzt werden muesste.
type Queue struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	items    map[string]*Item
	byIdem   map[string]string // idempotency_key -> id
	maxItems int
	now      func() time.Time
}

func NewQueue(path string, maxItems int) (*Queue, error) {
	if maxItems <= 0 {
		maxItems = 10000
	}
	q := &Queue{
		path:     path,
		items:    make(map[string]*Item),
		byIdem:   make(map[string]string),
		maxItems: maxItems,
		now:      time.Now,
	}
	if path == "" || path == ":memory:" {
		return q, nil
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("Queue-Verzeichnis: %w", err)
		}
	}
	if err := q.replay(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("Queue oeffnen: %w", err)
	}
	q.file = f
	return q, nil
}

func (q *Queue) replay() error {
	// O_RDWR, weil ein Crash-Rest am Dateiende vor dem Append-Open
	// entfernt werden muss (siehe unten). Die Queue braucht ohnehin
	// Schreibzugriff; ein nur lesbares Log waere nicht append-faehig.
	f, err := os.OpenFile(q.path, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("Queue lesen: %w", err)
	}
	defer f.Close()
	// Zeilenweise mit Newline-Erkennung lesen (Scanner wuerde nicht
	// verraten, ob die letzte Zeile abgeschlossen war): Nur eine
	// unvollstaendige, nicht mit Newline abgeschlossene letzte Zeile
	// darf ignoriert werden (Absturz mitten im Schreiben, nie
	// bestaetigt). Jede fehlerhafte Zeile innerhalb des Logs ist
	// dagegen ein klarer Startfehler statt stiller Ignorierung, damit
	// beschaedigte Eintraege nicht unbemerkt verloren gehen. Die
	// Fehlermeldung nennt nur die Zeilennummer, nie den Inhalt
	// (koennte Prompts enthalten).
	//
	// validEnd ist die Byte-Position direkt hinter der letzten
	// vollstaendig validierten, mit Newline abgeschlossenen Zeile.
	// Ein Crash-Rest dahinter wird auf validEnd gekuerzt und
	// synchronisiert, bevor NewQueue die Datei mit O_APPEND oeffnet.
	// Sonst wuerden neue Events direkt an die beschaedigten Bytes
	// angehaengt und das Log waere beim naechsten Neustart unlesbar.
	// Vollstaendige (mit Newline abgeschlossene) beschaedigte Zeilen
	// werden dagegen nie entfernt, sondern sind ein Startfehler.
	r := bufio.NewReaderSize(f, 64*1024)
	line := 0
	var validEnd, offset int64
	truncateCrashRest := func() error {
		if err := f.Truncate(validEnd); err != nil {
			return fmt.Errorf("Queue-Crash-Rest kuerzen: %w", err)
		}
		if err := f.Sync(); err != nil {
			return fmt.Errorf("Queue-Crash-Rest fsync: %w", err)
		}
		return nil
	}
	for {
		raw, err := readLogLine(r)
		complete := err == nil // Zeile mit Newline abgeschlossen
		if len(raw) > 0 {
			line++
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 {
				if complete {
					offset += int64(len(raw))
					validEnd = offset
				} else if errors.Is(err, io.EOF) {
					// Nur Whitespace ohne Newline am EOF: Crash-Rest.
					return truncateCrashRest()
				}
			} else {
				var ev event
				if jerr := json.Unmarshal(trimmed, &ev); jerr != nil {
					if !complete && errors.Is(err, io.EOF) {
						return truncateCrashRest() // abgerissene letzte Zeile
					}
					return fmt.Errorf("Queue-Log beschaedigt: Zeile %d ist kein gueltiges JSON: %w", line, jerr)
				}
				if verr := validateEvent(ev); verr != nil {
					if !complete && errors.Is(err, io.EOF) {
						return truncateCrashRest() // abgerissene letzte Zeile
					}
					return fmt.Errorf("Queue-Log beschaedigt: Zeile %d: %w", line, verr)
				}
				q.apply(ev)
				if complete {
					offset += int64(len(raw))
					validEnd = offset
				} else if errors.Is(err, io.EOF) {
					// Inhaltlich vollstaendiges Event, dem nur das
					// abschliessende Newline fehlt: erhalten, aber
					// Newline nachtragen und synchronisieren, damit
					// das naechste Append nicht an dieselbe Zeile
					// angehaengt wird.
					if _, werr := f.WriteAt([]byte{'\n'}, offset+int64(len(raw))); werr != nil {
						return fmt.Errorf("Queue-Log reparieren: %w", werr)
					}
					if serr := f.Sync(); serr != nil {
						return fmt.Errorf("Queue-Log fsync: %w", serr)
					}
					return nil
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("Queue lesen: %w", err)
		}
	}
}

// readLogLine liest eine Zeile inkl. Newline, gedeckelt auf 4 MiB
// (wie zuvor der Scanner), damit eine beschaedigte Datei nicht
// unbegrenzt Speicher belegt. io.EOF ohne Newline = abgerissene
// letzte Zeile.
func readLogLine(r *bufio.Reader) ([]byte, error) {
	const maxLine = 4 * 1024 * 1024
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		buf = append(buf, frag...)
		if len(buf) > maxLine {
			return nil, fmt.Errorf("Queue-Log-Zeile laenger als %d Bytes", maxLine)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, err
	}
}

// validateEvent prueft, ob ein Replay-Eintrag ein bekanntes, vollstaendiges
// Event ist. Unbekannte Typen oder fehlende Pflichtfelder gelten als
// beschaedigt und duerfen nicht stillschweigend uebersprungen werden.
func validateEvent(ev event) error {
	switch ev.Type {
	case "add":
		if ev.Item == nil || ev.Item.ID == "" {
			return errors.New("add-Event ohne Item/ID")
		}
		if ev.Item.Direction != DirToOpenCode && ev.Item.Direction != DirToOrb {
			return errors.New("add-Event mit ungueltiger Richtung")
		}
	case "claim", "ack", "nack", "delivered", "dead":
		if ev.ID == "" {
			return fmt.Errorf("%s-Event ohne ID", ev.Type)
		}
	default:
		return fmt.Errorf("unbekannter Event-Typ %q", ev.Type)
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

// appendEvent schreibt ein Event und fsync't, bevor der Aufrufer eine
// Erfolgsantwort bekommt. Caller haelt q.mu.
func (q *Queue) appendEvent(ev event) error {
	if q.file == nil {
		q.apply(ev)
		return nil
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, err := q.file.Write(append(raw, '\n')); err != nil {
		return fmt.Errorf("Queue schreiben: %w", err)
	}
	if err := q.file.Sync(); err != nil {
		return fmt.Errorf("Queue fsync: %w", err)
	}
	q.apply(ev)
	return nil
}

// idemKey namespaced Idempotenz-Schluessel pro Richtung, damit ein
// Schluessel der einen Richtung keine ID der anderen Richtung preisgibt
// oder deren Zustellung blockiert.
func idemKey(direction, key string) string { return direction + "\x00" + key }

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand schlaegt praktisch nie fehl; Fallback mit Zeit.
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// Add legt eine Nachricht an. Mit IdempotencyKey ist ein erneutes Senden
// desselben Auftrags sicher: es kommt die vorhandene ID zurueck
// (duplicate=true), statt doppelt zuzustellen.
func (q *Queue) Add(direction, kind string, payload json.RawMessage, idempotencyKey string) (item *Item, duplicate bool, err error) {
	if direction != DirToOpenCode && direction != DirToOrb {
		return nil, false, ErrInvalidDir
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if idempotencyKey != "" {
		if id, ok := q.byIdem[idemKey(direction, idempotencyKey)]; ok {
			cp := *q.items[id]
			return &cp, true, nil
		}
	}
	active := 0
	for _, it := range q.items {
		if it.Status == StatusPending || it.Status == StatusClaimed {
			active++
		}
	}
	if active >= q.maxItems {
		return nil, false, ErrQueueFull
	}
	now := q.now().UTC()
	it := &Item{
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

// List gibt Nachrichten gefiltert und aelteste zuerst zurueck.
// Abgelaufene Claims zaehlen wieder als pending (Sichtbarkeits-Timeout).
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

// Claim reserviert die aelteste pending-Nachricht einer Richtung fuer
// lease-Dauer. So koennen Orb/OpenCode-Worker parallel pollen, ohne
// dieselbe Nachricht doppelt zu bearbeiten. Ohne Ack wird sie nach
// Ablauf der Lease wieder sichtbar (at-least-once).
func (q *Queue) Claim(direction string, lease time.Duration) (*Item, error) {
	if direction != DirToOpenCode && direction != DirToOrb {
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

// Ack markiert eine Nachricht als erledigt. Idempotent: zweites Ack ist ok,
// unbekannte ID ist ein Fehler.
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
	return q.appendEvent(event{Type: "ack", At: q.now().UTC(), ID: id})
}

// Nack gibt eine Nachricht zurueck in die Queue und zaehlt den Versuch.
// Nach maxAttempts wird sie dead (Dead-Letter), statt endlos zu kreisen.
func (q *Queue) Nack(id, errText string, maxAttempts int) (dead bool, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	it := q.items[id]
	if it == nil {
		return false, ErrNotFound
	}
	if it.Status == StatusDone || it.Status == StatusDelivered || it.Status == StatusDead {
		return it.Status == StatusDead, ErrAlreadyDone
	}
	attempts := it.Attempts + 1
	now := q.now().UTC()
	if maxAttempts > 0 && attempts >= maxAttempts {
		return true, q.appendEvent(event{Type: "dead", At: now, ID: id, Attempts: attempts, Err: errText})
	}
	return false, q.appendEvent(event{Type: "nack", At: now, ID: id, Attempts: attempts, Err: errText})
}

// AckDirection wie Ack, aber nur fuer Nachrichten der angegebenen Richtung.
// Externe Rollen (Muse) duerfen nur to_orb bestaetigen; eine ID aus
// to_opencode ergibt ErrForbidden und bleibt unveraendert.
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

// NackDirection wie Nack, aber nur fuer die angegebene Richtung.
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

// HasDeliveredSession meldet, ob diese Session-ID von einer bereits an
// OpenCode zugestellten Bridge-Nachricht stammt. Muse darf nur solche
// Sessions fortsetzen, keine fremden/erratenen OpenCode-Sessions.
func (q *Queue) HasDeliveredSession(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, it := range q.items {
		if it.Direction == DirToOpenCode && it.Status == StatusDelivered && it.SessionID == sessionID {
			return true
		}
	}
	return false
}

// MarkDelivered: an OpenCode zugestellt (mit Session-ID fuer Rueckfragen).
func (q *Queue) MarkDelivered(id, sessionID string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.items[id] == nil {
		return ErrNotFound
	}
	return q.appendEvent(event{Type: "delivered", At: q.now().UTC(), ID: id, SessionID: sessionID})
}

// Get liefert eine einzelne Nachricht.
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

// Counts fuer Metriken/Health.
func (q *Queue) Counts() map[string]int {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	out := map[string]int{}
	for _, it := range q.items {
		out[it.Direction+"/"+effectiveStatus(it, now)]++
	}
	return out
}

// Compact schreibt das Log neu (nur aktuelle Zustaende als add-Events mit
// Status). Verhindert unbegrenztes Wachstum. Sicher: erst Temp-Datei,
// fsync, dann atomar umbenennen.
func (q *Queue) Compact() error {
	if q.path == "" || q.path == ":memory:" {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	tmp := q.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	now := q.now().UTC()
	items := make([]*Item, 0, len(q.items))
	for _, it := range q.items {
		// Erledigte aelter als 7 Tage fallen raus.
		if (it.Status == StatusDone || it.Status == StatusDelivered) && now.Sub(it.UpdatedAt) > 7*24*time.Hour {
			continue
		}
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.Before(items[j].CreatedAt) })
	w := bufio.NewWriter(f)
	for _, it := range items {
		raw, err := json.Marshal(event{Type: "add", At: now, Item: it})
		if err != nil {
			f.Close()
			return err
		}
		if _, err := w.Write(append(raw, '\n')); err != nil {
			f.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if q.file != nil {
		q.file.Close()
	}
	if err := os.Rename(tmp, q.path); err != nil {
		return err
	}
	nf, err := os.OpenFile(q.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	q.file = nf
	// In-Memory-Zustand an die kompaktierte Menge angleichen.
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
		return err
	}
	return nil
}
