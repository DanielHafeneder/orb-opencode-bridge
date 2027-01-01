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
	StatusSending   = "sending" // Prompt-POST steht bevor/laeuft; Recovery -> unknown
	StatusDone      = "done"
	StatusDelivered = "delivered" // an OpenCode zugestellt
	StatusDead      = "dead"      // zu viele Fehlversuche
	StatusUnknown   = "unknown"   // Zustellergebnis unbekannt, manuelle Klaerung, kein Auto-Retry
)

var (
	ErrNotFound    = errors.New("Nachricht nicht gefunden")
	ErrAlreadyDone = errors.New("Nachricht bereits erledigt")
	ErrInvalidDir  = errors.New("ungueltige Richtung")
	ErrQueueFull   = errors.New("Queue voll")
	// ErrQueueLogFull ist ein ErrQueueFull (503): Log-Grenze erreicht,
	// Nachricht wurde NICHT angenommen und nichts still geloescht.
	ErrQueueLogFull = fmt.Errorf("%w: Log-Dateigrenze erreicht", ErrQueueFull)
	ErrDuplicate    = errors.New("Idempotenz-Schluessel bereits vorhanden")
	ErrForbidden    = errors.New("Zugriff auf diese Queue-Richtung verboten")
	// ErrReplyForbidden: reply_to gehoert zu keinem beantwortbaren
	// OpenCode-Auftrag oder Session passt nicht (403).
	ErrReplyForbidden = errors.New("reply_to gehoert zu keinem OpenCode-Auftrag")
	// ErrReplyConflict: Auftrag ist zum Einreih-Zeitpunkt nicht
	// claimed (bzw. done ohne existierende Rueckantwort) (409).
	ErrReplyConflict = errors.New("reply_to-Auftrag ist nicht geclaimt")
	ErrStorage       = errors.New("persistenter Queue-Speicher im Fehlerzustand")
)

// Standardwerte der Ressourcenbegrenzung (Review e05b94b).
const (
	DefaultMaxStoredItems      = 20000
	DefaultMaxQueueLogBytes    = 64 * 1024 * 1024
	DefaultDoneRetention       = 7 * 24 * time.Hour
	DefaultDeadLetterRetention = 30 * 24 * time.Hour
)

// QueueOptions begrenzt die Queue-Ressourcen. MaxActiveItems zaehlt nur
// pending+claimed+sending+sending, MaxStoredItems dagegen ALLE gespeicherten Items
// (inkl. done/delivered/dead), MaxLogBytes die Log-Dateigroesse.
// Done-/DeadLetterRetention steuern, ab wann erledigte bzw. dead
// Eintraege bei der Kompaktierung entfernt werden duerfen; pending/
// claimed werden nie entfernt. 0-Felder = Standardwerte.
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
	// ReplyTo: bei Muse-Rueckantworten die ID des to_orb-Auftrags,
	// dessen Orchestrator-Session fortgesetzt wird (Korrelation).
	ReplyTo string `json:"reply_to,omitempty"`
	// ReplyResume: auf Rueckantworten vom urspruenglichen to_orb-Auftrag
	// uebernommen; nil bedeutet Standard true (Agent-Turn starten).
	ReplyResume *bool `json:"reply_resume,omitempty"`
}

// event ist ein Eintrag im append-only Log. Der Zustand wird beim Start
// durch Replay wiederhergestellt; so geht bei einem Absturz nichts verloren,
// was bestaetigt wurde (fsync vor Antwort).
type event struct {
	Type string    `json:"type"` // add|claim|sending|ack|nack|delivered|unknown|dead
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
// logFile abstrahiert die Log-Datei (Fault-Injection in Tests).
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
	storageErr error // dauerhafter Fehlerzustand (fail-closed)
	file       logFile
	// Fault-Injection-Hooks (nur Tests; Defaults in NewQueue).
	openAppend func(string) (logFile, error)
	openTemp   func(string) (logFile, error)
	renameFile func(string, string) error
	items      map[string]*Item
	byIdem     map[string]string // idempotency_key -> id
	opts       QueueOptions
	logBytes   int64 // aktuelle Groesse des Queue-Logs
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
			return nil, fmt.Errorf("Queue-Verzeichnis: %w", err)
		}
	}
	if err := q.replay(); err != nil {
		return nil, err
	}
	f, err := q.openAppend(path)
	if err != nil {
		return nil, fmt.Errorf("Queue oeffnen: %w", err)
	}
	q.file = f
	if st, err := os.Stat(path); err == nil {
		q.logBytes = st.Size()
	}
	// Recovery: Ein persistiertes sending bedeutet, der nicht-
	// idempotente Prompt-POST kann bereits ausgefuehrt worden sein
	// (oder kurz bevorstehen). Nach einem Neustart ist das Ergebnis
	// daher unbekannt. Dauerhaft als unknown persistieren (fsync),
	// niemals nach Lease-Ablauf erneut zustellen. Schlaegt das
	// Persistieren fehl, startet die Bridge fail-closed gar nicht.
	var sending []string
	for id, it := range q.items {
		if it.Status == StatusSending {
			sending = append(sending, id)
		}
	}
	sort.Strings(sending)
	for _, id := range sending {
		if err := q.MarkUnknown(id, "Recovery: Zustellung war beim Neustart in sending, Ergebnis unbekannt, manuelle Klaerung"); err != nil {
			f.Close()
			return nil, fmt.Errorf("Queue-Recovery sending->unknown: %w", err)
		}
	}
	return q, nil
}

// LogBytes meldet die aktuelle Log-Groesse (Tests/Diagnose).
func (q *Queue) LogBytes() int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.logBytes
}

// StoredCount meldet die Gesamtzahl gespeicherter Items.
func (q *Queue) StoredCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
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
	case "claim", "sending", "ack", "nack", "delivered", "dead", "unknown":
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

// failStorage versetzt persistente Queue dauerhaft in Fehlerzustand.
// Caller haelt q.mu. Bestaetigte Daten bleiben im Log; kein In-Memory-
// Weiterbetrieb, keine Erfolgsantwort ohne gesicherte Persistenz.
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
		return q.failStorage(errors.New("Log-Datei nicht offen"))
	}
	return nil
}

// appendEvent schreibt ein Event und fsync't, bevor der Aufrufer eine
// Erfolgsantwort bekommt. Caller haelt q.mu.
func (q *Queue) appendEvent(ev event) error {
	if err := q.storageCheckLocked(); err != nil {
		return err
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	line := append(raw, '\n')
	// Log-Wachstumsgrenze: wuerde das Event die Grenze reissen, erst
	// kompaktieren (entfernt nur abgelaufene done/dead nach Retention
	// und alte Event-Historie). Reicht das nicht, wird das Event
	// abgelehnt (ErrQueueLogFull) statt still Daten zu loeschen oder
	// die Datei unbegrenzt wachsen zu lassen. Der Aufrufer bekommt
	// den Fehler; die Nachricht geht nicht verloren, sie wurde nur
	// nicht angenommen bzw. ihr Zustand bleibt unveraendert.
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
		return q.failStorage(fmt.Errorf("Queue schreiben: %w", err))
	}
	if err := q.file.Sync(); err != nil {
		return q.failStorage(fmt.Errorf("Queue fsync: %w", err))
	}
	q.logBytes += int64(len(line))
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
	return q.addLocked(direction, kind, payload, idempotencyKey, nil)
}

// addLocked wie Add, Aufrufer haelt q.mu. So koennen zusammengesetzte
// Operationen (AddReply) Statuspruefung und Einreihung atomar unter
// demselben Lock ausfuehren. inheritedReplyResume uebernimmt bei
// Rueckantworten die Transport-Einstellung des urspruenglichen Auftrags.
func (q *Queue) addLocked(direction, kind string, payload json.RawMessage, idempotencyKey string, inheritedReplyResume *bool) (item *Item, duplicate bool, err error) {
	if idempotencyKey != "" {
		if id, ok := q.byIdem[idemKey(direction, idempotencyKey)]; ok {
			cp := *q.items[id]
			return &cp, true, nil
		}
	}
	// Grenzen pruefen: aktiv (pending+claimed+sending), gesamt gespeichert
	// (inkl. done/delivered/dead) . Bei Erreichen erst kompaktieren
	// (nur abgelaufene Eintraege nach Retention fallen raus), dann
	// erneut pruefen. Bleibt es voll, wird die neue Nachricht mit
	// ErrQueueFull abgelehnt; nichts wird still geloescht.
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
	// Session-Korrelation aus dem Payload uebernehmen, damit sie
	// persistent im Item steht (Claim-Antwort, Recovery, Routing)
	// und nicht nur im rohen Payload versteckt ist. Ungueltige/
	// fehlende Felder bleiben leer; Validierung macht der Server.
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

// AddReply reiht eine Muse-Rueckantwort auf einen to_orb-Auftrag
// atomar ein: Statuspruefung, Session-Pruefung, Duplikaterkennung und
// Einreihung laufen unter demselben Lock. Ein paralleler Ack oder
// Claim-Lease-Ablauf kann den Status daher nicht zwischen Pruefung
// und Einreihung veraendern.
//   - claimed: genau eine Rueckantwort wird eingereiht; parallele
//     identische Rueckantworten erhalten duplicate=true.
//   - done: nur eine bereits existierende Rueckantwort wird als
//     Duplikat bestaetigt, sonst ErrReplyConflict.
//   - pending/dead/unknown/sending/delivered: ErrReplyConflict.
//   - Unbekannte ID, falsche Richtung/Art oder falsche Session:
//     ErrReplyForbidden.
//
// Der Idempotenz-Schluessel wird immer aus replyTo abgeleitet.
func (q *Queue) AddReply(replyTo, sessionID, kind string, payload json.RawMessage) (item *Item, duplicate bool, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	orig := q.items[replyTo]
	if orig == nil || orig.Direction != DirToOrb || (orig.Kind != "event" && orig.Kind != "result") {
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
	// Existierende Rueckantwort ueber den abgeleiteten
	// Idempotenz-Schluessel und (fuer Altbestaende ohne Schluessel)
	// ueber ReplyTo erkennen.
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
	if it.Status == StatusSending {
		return ErrAlreadyDone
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

// HasKnownSession meldet, ob die Session der Bridge bekannt ist:
// entweder selbst an OpenCode zugestellt (Muse -> OpenCode) oder von
// einer OpenCode-Orchestrator-Session per Webhook gemeldet
// (OpenCode -> Muse, Payload-session_id). Nur solche Sessions darf
// Muse fortsetzen; fremde/erratene IDs bleiben verboten. Aeltere
// Items ohne Item.SessionID werden ueber ihr Payload erkannt.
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
		if it.Direction == DirToOrb && (it.Kind == "event" || it.Kind == "result") {
			return true
		}
		if it.Direction == DirToOpenCode && it.Status == StatusDelivered {
			return true
		}
	}
	return false
}

// MarkSending persistiert (appendEvent fsync't) den Zustand sending.
// Erst nach erfolgreichem MarkSending darf der nicht-idempotente
// Prompt-POST an OpenCode erfolgen. Schlaegt das Persistieren fehl,
// bleibt der bisherige Zustand unveraendert und es darf nicht gesendet
// werden. Nach Neustart wird sending in NewQueue dauerhaft unknown.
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

// MarkDelivered: an OpenCode zugestellt (mit Session-ID fuer Rueckfragen).
// Nur aus sending, damit delivered nie ohne vorheriges persistiertes
// sending (und damit ohne Recovery-Schutz) entstehen kann.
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

// MarkUnknown: Zustellergebnis unbekannt (Prompt evtl. ausgefuehrt).
// Sicherer Endzustand zur manuellen Klaerung, Worker stellt nie erneut zu.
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
//
// Retention: done/delivered aelter als DoneRetention (Standard 7 Tage)
// und dead aelter als DeadLetterRetention (Standard 30 Tage) fallen
// heraus. pending/claimed/sending/unknown und nicht abgelaufene Eintraege werden nie
// entfernt; die Kompaktierung loescht also keine noch relevante
// Nachricht stillschweigend.
func (q *Queue) Compact() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.compactLocked()
}

// compactLocked: Caller haelt q.mu.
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
	// MaxLogBytes gilt auch fuer den Snapshot, nicht nur fuer
	// einzelne Append-Events. Deshalb zuerst die Snapshot-Groesse
	// waehrend der Serialisierung begrenzt ermitteln: jedes Item
	// wird einzeln marshalled und verworfen (kein unbegrenzt
	// wachsender bytes.Buffer), und sobald die Summe die Grenze
	// ueberschreitet, bricht die Kompaktierung mit Fehler ab --
	// bevor die temporaere Snapshot-Datei geschrieben, die offene
	// Log-Datei geschlossen oder der In-Memory-Zustand veraendert
	// wird. Bisheriges Log und saemtliche Items bleiben dann
	// unveraendert erhalten (keine stillschweigende Loeschung).
	var snapshotBytes int64
	for _, it := range items {
		raw, err := json.Marshal(event{Type: "add", At: now, Item: it})
		if err != nil {
			return err
		}
		lineBytes := int64(len(raw)) + 1 // inkl. Newline
		if lineBytes > q.opts.MaxLogBytes-snapshotBytes {
			return fmt.Errorf("%w: Snapshot ueberschreitet die Log-Dateigrenze", ErrQueueLogFull)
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
		// Snapshot streamend in die Temp-Datei schreiben; die
		// Groesse ist oben bereits gegen MaxLogBytes geprueft.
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
			// Fail-closed: kein Weiterbetrieb, auch wenn altes Log
			// noch lesbar waere. Bestaetigte Daten bleiben im alten Log.
			return q.failStorage(fmt.Errorf("Queue-Snapshot umbenennen: %w", err))
		}
		nf, err := q.openAppend(q.path)
		if err != nil {
			// Snapshot ist persistent, Handle nil darf nie als
			// In-Memory interpretiert werden.
			return q.failStorage(fmt.Errorf("Queue nach Kompaktierung oeffnen: %w", err))
		}
		q.file = nf
	}
	q.logBytes = snapshotBytes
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
		if q.persistent && q.storageErr == nil {
			q.storageErr = fmt.Errorf("%w: geschlossen", ErrStorage)
		}
		return err
	}
	if q.persistent && q.storageErr == nil {
		q.storageErr = fmt.Errorf("%w: geschlossen", ErrStorage)
	}
	return nil
}
