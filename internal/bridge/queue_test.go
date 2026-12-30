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
	it, dup, err := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"hi"}`), "")
	if err != nil || dup {
		t.Fatalf("Add: %v dup=%v", err, dup)
	}
	items := q.List(DirToOrb, StatusPending, 10)
	if len(items) != 1 || items[0].ID != it.ID {
		t.Fatalf("List: %+v", items)
	}
	if err := q.Ack(it.ID); err != nil {
		t.Fatal(err)
	}
	if got := q.List(DirToOrb, StatusPending, 10); len(got) != 0 {
		t.Fatalf("nach Ack noch pending: %+v", got)
	}
	// Ack idempotent, unbekannte ID Fehler.
	if err := q.Ack(it.ID); err != nil {
		t.Fatalf("zweites Ack: %v", err)
	}
	if err := q.Ack("gibt-es-nicht"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Ack unbekannt: %v", err)
	}
}

func TestQueueIdempotency(t *testing.T) {
	q, _ := NewQueue(":memory:", 100)
	a, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"x"}`), "auftrag-1")
	b, dup, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"x"}`), "auftrag-1")
	if !dup || a.ID != b.ID {
		t.Fatalf("Idempotenz verletzt: a=%s b=%s dup=%v", a.ID, b.ID, dup)
	}
	if got := q.List("", StatusPending, 10); len(got) != 1 {
		t.Fatalf("doppelt in Queue: %d", len(got))
	}
}

func TestQueueClaimLeaseExpiry(t *testing.T) {
	q, _ := NewQueue(":memory:", 100)
	now := time.Now()
	q.now = func() time.Time { return now }
	it, _, _ := q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
	claimed, err := q.Claim(DirToOrb, time.Minute)
	if err != nil || claimed == nil || claimed.ID != it.ID {
		t.Fatalf("Claim: %v %+v", err, claimed)
	}
	// Zweiter Claim bekommt nichts (Lease laeuft).
	again, _ := q.Claim(DirToOrb, time.Minute)
	if again != nil {
		t.Fatalf("doppelt geclaimed: %+v", again)
	}
	// Nach Lease-Ablauf wieder sichtbar (at-least-once).
	now = now.Add(2 * time.Minute)
	again, _ = q.Claim(DirToOrb, time.Minute)
	if again == nil || again.ID != it.ID {
		t.Fatalf("nach Lease-Ablauf nicht wieder da: %+v", again)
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
			t.Fatalf("zu frueh dead bei Versuch %d", i)
		}
		if i == 3 && !dead {
			t.Fatal("nicht dead nach 3 Versuchen")
		}
	}
	got, _ := q.Get(it.ID)
	if got.Status != StatusDead || got.Attempts != 3 || got.LastError != "boom" {
		t.Fatalf("Dead-Letter-Zustand falsch: %+v", got)
	}
}

func TestQueuePersistenceReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	a, _, _ := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"a"}`), "idem-a")
	b, _, _ := q.Add(DirToOpenCode, "prompt", json.RawMessage(`{"prompt":"b"}`), "")
	if _, err := q.Claim(DirToOrb, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := q.MarkSending(b.ID); err != nil {
		t.Fatal(err)
	}
	if err := q.MarkDelivered(b.ID, "session-42"); err != nil {
		t.Fatal(err)
	}
	q.Close()

	// Neustart: Zustand muss aus dem Log wiederhergestellt werden.
	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	gotA, err := q2.Get(a.ID)
	if err != nil || gotA.Status != StatusClaimed {
		t.Fatalf("a nach Replay: %v %+v", err, gotA)
	}
	gotB, _ := q2.Get(b.ID)
	if gotB.Status != StatusDelivered || gotB.SessionID != "session-42" {
		t.Fatalf("b nach Replay: %+v", gotB)
	}
	// Idempotenz ueberlebt Neustart.
	_, dup, _ := q2.Add(DirToOrb, "event", json.RawMessage(`{"text":"a"}`), "idem-a")
	if !dup {
		t.Fatal("Idempotenz nach Neustart verloren")
	}
}

func TestQueueTornLastLineTolerated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	it, _, _ := q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
	q.Close()
	// Abgerissene Zeile wie nach Absturz mitten im Schreiben.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"type":"add","item":{"id":"halb`)
	f.Close()
	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatalf("Start mit abgerissener Zeile: %v", err)
	}
	if _, err := q2.Get(it.ID); err != nil {
		t.Fatalf("bestaetigte Nachricht verloren: %v", err)
	}
	// Regression: Der Crash-Rest muss vor dem Append-Open gekuerzt
	// worden sein. Sonst haengt das neue Event an den beschaedigten
	// Bytes und der naechste Neustart kann das Log nicht mehr lesen.
	it2, _, err := q2.Add(DirToOrb, "event", json.RawMessage(`{"text":"nach-crash"}`), "")
	if err != nil {
		t.Fatalf("Add nach Recovery: %v", err)
	}
	q2.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"id":"halb`) {
		t.Fatalf("Crash-Rest noch im Log: %s", raw)
	}
	q3, err := NewQueue(path, 100)
	if err != nil {
		t.Fatalf("zweiter Neustart nach Recovery+Add: %v", err)
	}
	defer q3.Close()
	if _, err := q3.Get(it.ID); err != nil {
		t.Fatalf("erste Nachricht nach zweitem Neustart verloren: %v", err)
	}
	if _, err := q3.Get(it2.ID); err != nil {
		t.Fatalf("neue Nachricht nach zweitem Neustart verloren: %v", err)
	}
}

// Inhaltlich vollstaendiges Event ohne abschliessendes Newline bleibt
// erhalten, bekommt das Newline nachgetragen, und ein folgendes
// Append landet auf einer eigenen Zeile (Neustart danach erfolgreich).
func TestQueueValidLastLineWithoutNewlineRepaired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	it, _, _ := q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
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
		t.Fatalf("Start mit gueltiger Zeile ohne Newline: %v", err)
	}
	it2, _, err := q2.Add(DirToOrb, "event", json.RawMessage(`{"text":"danach"}`), "")
	if err != nil {
		t.Fatalf("Add nach Reparatur: %v", err)
	}
	q2.Close()
	q3, err := NewQueue(path, 100)
	if err != nil {
		t.Fatalf("Neustart nach Reparatur+Add: %v", err)
	}
	defer q3.Close()
	if _, err := q3.Get(it.ID); err != nil {
		t.Fatalf("Event ohne Newline verloren: %v", err)
	}
	if _, err := q3.Get(it2.ID); err != nil {
		t.Fatalf("Folge-Event verloren: %v", err)
	}
}

// Beschaedigte Zeile innerhalb des Logs (mit Newline abgeschlossen,
// weitere gueltige Zeilen danach) muss ein klarer Startfehler sein,
// keine stille Ignorierung. Fehlermeldung ohne Zeileninhalt.
func TestQueueCorruptMiddleLineFailsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	if _, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"a"}`), ""); err != nil {
		t.Fatal(err)
	}
	q.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{\"type\":\"add\",\"item\":{\"id\":\"kaputt-geheim-marker\"\n") // kaputt, aber mit Newline
	f.WriteString("{\"type\":\"ack\",\"id\":\"egal\"}\n")
	f.Close()
	_, err := NewQueue(path, 100)
	if err == nil {
		t.Fatal("beschaedigte mittlere Zeile still ignoriert")
	}
	if got := err.Error(); strings.Contains(got, "kaputt-geheim-marker") {
		t.Fatalf("Fehlermeldung enthaelt Log-Inhalt: %s", got)
	}
	if got := err.Error(); !strings.Contains(got, "Zeile 2") {
		t.Fatalf("Fehlermeldung ohne Zeilennummer: %s", got)
	}
}

// Auch eine syntaktisch gueltige, aber inhaltlich beschaedigte Zeile
// (unbekannter Event-Typ) innerhalb des Logs ist ein Startfehler.
func TestQueueUnknownEventMiddleLineFailsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
	q.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{\"type\":\"voellig-unbekannt\"}\n")
	f.WriteString("{\"type\":\"ack\",\"id\":\"egal\"}\n")
	f.Close()
	if _, err := NewQueue(path, 100); err == nil {
		t.Fatal("unbekannter Event-Typ still ignoriert")
	}
}

// Beschaedigte letzte Zeile MIT Newline ist kein Crash-Rest, sondern
// Beschaedigung: Startfehler. Nur ohne Newline darf sie fehlen
// (TestQueueTornLastLineTolerated).
func TestQueueCorruptLastLineWithNewlineFailsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
	q.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("das ist kein json\n")
	f.Close()
	if _, err := NewQueue(path, 100); err == nil {
		t.Fatal("beschaedigte letzte Zeile mit Newline still ignoriert")
	}
}

func TestQueueFullAndInvalidDirection(t *testing.T) {
	q, _ := NewQueue(":memory:", 2)
	q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
	q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
	if _, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{}`), ""); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("erwartet ErrQueueFull: %v", err)
	}
	if _, _, err := q.Add("irgendwohin", "event", json.RawMessage(`{}`), ""); !errors.Is(err, ErrInvalidDir) {
		t.Fatalf("erwartet ErrInvalidDir: %v", err)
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
				_, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{}`), fmt.Sprintf("g%d-%d", g, i))
				if err != nil {
					t.Error(err)
				}
			}
		}(g)
	}
	wg.Wait()
	if got := q.List(DirToOrb, StatusPending, 1000); len(got) != 400 {
		t.Fatalf("erwartet 400, bekam %d", len(got))
	}
}

func TestQueueCompact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, _ := NewQueue(path, 100)
	it, _, _ := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"x"}`), "idem-x")
	for i := 0; i < 20; i++ {
		q.Nack(it.ID, "fehler", 1000)
	}
	if err := q.Compact(); err != nil {
		t.Fatal(err)
	}
	got, err := q.Get(it.ID)
	if err != nil || got.Attempts != 20 {
		t.Fatalf("nach Compact: %v %+v", err, got)
	}
	// Weiter schreiben nach Compact + Neustart.
	it2, _, _ := q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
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

// Gesamtgrenze: done/delivered/dead zaehlen mit. Ist sie erreicht,
// wird die neue Nachricht abgelehnt (kein stilles Loeschen); erst
// nach Ablauf der Retention gibt die Auto-Kompaktierung Platz frei.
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
		it, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, it.ID)
	}
	// Alle erledigt/dead: aktiv=0, aber gespeichert=3 = Grenze.
	if err := q.Ack(ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := q.Ack(ids[1]); err != nil {
		t.Fatal(err)
	}
	if dead, err := q.Nack(ids[2], "boom", 1); err != nil || !dead {
		t.Fatalf("dead: %v %v", dead, err)
	}
	if _, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{}`), ""); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("Gesamtgrenze nicht durchgesetzt: %v", err)
	}
	if q.StoredCount() != 3 {
		t.Fatalf("stillschweigend geloescht: stored=%d", q.StoredCount())
	}
	for _, id := range ids {
		if _, err := q.Get(id); err != nil {
			t.Fatalf("Nachricht an Grenze verloren: %v", err)
		}
	}
	// Nach Retention-Ablauf raeumt die Auto-Kompaktierung auf.
	now = now.Add(2 * time.Hour)
	if _, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{}`), ""); err != nil {
		t.Fatalf("Add nach Retention-Ablauf: %v", err)
	}
	if q.StoredCount() != 1 {
		t.Fatalf("abgelaufene Eintraege nicht entfernt: stored=%d", q.StoredCount())
	}
}

// Dead-Letter-Retention: vor Ablauf bleibt dead erhalten, danach
// entfernt Compact ihn; pending wird nie entfernt, egal wie alt.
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
	pendingIt, _, _ := q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
	doneIt, _, _ := q.Add(DirToOrb, "event", json.RawMessage(`{}`), "")
	if err := q.Ack(doneIt.ID); err != nil {
		t.Fatal(err)
	}
	// 2h spaeter: done (1h) faellt raus, dead (24h) und pending bleiben.
	now = now.Add(2 * time.Hour)
	if err := q.Compact(); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Get(doneIt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("abgelaufenes done noch da: %v", err)
	}
	if got, err := q.Get(deadIt.ID); err != nil || got.Status != StatusDead {
		t.Fatalf("dead vor Retention entfernt: %v %+v", err, got)
	}
	if _, err := q.Get(pendingIt.ID); err != nil {
		t.Fatalf("pending entfernt: %v", err)
	}
	// 25h spaeter: dead faellt raus, pending bleibt immer.
	now = now.Add(25 * time.Hour)
	if err := q.Compact(); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Get(deadIt.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("abgelaufenes dead noch da: %v", err)
	}
	if _, err := q.Get(pendingIt.ID); err != nil {
		t.Fatalf("altes pending entfernt: %v", err)
	}
	q.Close()
	// Neustart nach Kompaktierung: pending ueberlebt.
	q2, err := NewQueueWithOptions(path, QueueOptions{MaxActiveItems: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	if _, err := q2.Get(pendingIt.ID); err != nil {
		t.Fatalf("pending nach Neustart verloren: %v", err)
	}
}

// Log-Grenze: Datei waechst nie ueber MaxLogBytes; an der Grenze wird
// abgelehnt statt geloescht, und der Zustand bleibt nach Neustart lesbar.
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
		it, _, err := q.Add(DirToOrb, "event", payload, "")
		if err != nil {
			if !errors.Is(err, ErrQueueFull) {
				t.Fatalf("erwartet ErrQueueFull an Log-Grenze: %v", err)
			}
			break
		}
		ids = append(ids, it.ID)
		if len(ids) > 100 {
			t.Fatal("Log-Grenze nie erreicht")
		}
	}
	if len(ids) == 0 {
		t.Fatal("keine Nachricht angenommen")
	}
	if q.LogBytes() > opts.MaxLogBytes {
		t.Fatalf("Log groesser als Grenze: %d > %d", q.LogBytes(), opts.MaxLogBytes)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > opts.MaxLogBytes {
		t.Fatalf("Datei groesser als Grenze: %d > %d", st.Size(), opts.MaxLogBytes)
	}
	q.Close()
	q2, err := NewQueueWithOptions(path, opts)
	if err != nil {
		t.Fatalf("Neustart an Log-Grenze: %v", err)
	}
	defer q2.Close()
	if q2.StoredCount() != len(ids) {
		t.Fatalf("Nachrichten verloren: %d statt %d", q2.StoredCount(), len(ids))
	}
	for _, id := range ids {
		if _, err := q2.Get(id); err != nil {
			t.Fatalf("Nachricht verloren: %v", err)
		}
	}
}

// Viele Status-Events duerfen das Log nicht unbegrenzt aufblaehen:
// Auto-Kompaktierung an der Grenze schrumpft die Historie, der
// Zustand (Attempts) bleibt erhalten.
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
		if _, err := q.Nack(it.ID, "fehler", 10000); err != nil {
			t.Fatalf("Nack %d an Log-Grenze: %v", i, err)
		}
		if q.LogBytes() > opts.MaxLogBytes {
			t.Fatalf("Log ueber Grenze gewachsen: %d", q.LogBytes())
		}
	}
	got, err := q.Get(it.ID)
	if err != nil || got.Attempts != 100 || got.Status != StatusPending {
		t.Fatalf("Zustand nach Auto-Kompaktierung falsch: %v %+v", err, got)
	}
}

// MaxLogBytes gilt auch fuer den Kompaktierungs-Snapshot: knapp
// unter bzw. genau an der Grenze erfolgreich, darueber sauberer
// Fehler ohne jede Veraenderung an Log, Items, offener Log-Datei
// oder In-Memory-Zustand; danach bleibt die Queue benutzbar.
func TestQueueCompactSnapshotLogLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.jsonl")
	q, err := NewQueueWithOptions(path, QueueOptions{
		MaxActiveItems: 100, MaxStoredItems: 100, MaxLogBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Feste Zeit, damit die Snapshot-Groesse deterministisch ist.
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	q.now = func() time.Time { return now }
	var ids []string
	for i := 0; i < 3; i++ {
		it, _, err := q.Add(DirToOrb, "event",
			json.RawMessage(`{"text":"`+strings.Repeat("x", 100)+`"}`), "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, it.ID)
	}
	// Historie aufblaehen, dann Snapshot-Groesse per Compact messen.
	for i := 0; i < 20; i++ {
		if _, err := q.Nack(ids[0], "fehler", 1000); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Compact(); err != nil {
		t.Fatal(err)
	}
	snapshotBytes := q.LogBytes()
	if snapshotBytes <= 0 {
		t.Fatal("Snapshot-Groesse nicht gemessen")
	}
	// Erneut Historie anhaengen (Attempts bleibt zweistellig,
	// Snapshot-Groesse damit unveraendert).
	for i := 0; i < 5; i++ {
		if _, err := q.Nack(ids[0], "fehler", 1000); err != nil {
			t.Fatal(err)
		}
	}
	if q.LogBytes() <= snapshotBytes {
		t.Fatal("Log nach Nacks nicht groesser als Snapshot")
	}

	// Knapp an der Grenze: Snapshot == MaxLogBytes ist erlaubt.
	q.opts.MaxLogBytes = snapshotBytes
	if err := q.Compact(); err != nil {
		t.Fatalf("Compact an der Grenze: %v", err)
	}
	if q.LogBytes() != snapshotBytes {
		t.Fatalf("logBytes nach Compact: %d statt %d", q.LogBytes(), snapshotBytes)
	}
	if st, err := os.Stat(path); err != nil || st.Size() != snapshotBytes {
		t.Fatalf("Dateigroesse nach Compact: %v %v", st, err)
	}
	for _, id := range ids {
		if _, err := q.Get(id); err != nil {
			t.Fatalf("Item nach Compact an Grenze verloren: %v", err)
		}
	}

	// Ueber der Grenze: ein Byte weniger reicht nicht mehr.
	// Vorher Zustand festhalten: Log-Inhalt, Items, Datei-Handle.
	logBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fileBefore := q.file
	if fileBefore == nil {
		t.Fatal("Log-Datei nicht offen")
	}
	storedBefore := q.StoredCount()
	gotBefore, err := q.Get(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	q.opts.MaxLogBytes = snapshotBytes - 1
	if err := q.Compact(); !errors.Is(err, ErrQueueLogFull) {
		t.Fatalf("Compact ueber Grenze: erwartet ErrQueueLogFull, bekam %v", err)
	}
	// Keine Temp-Datei, altes Log byte-identisch, Handle unveraendert
	// (nicht geschlossen), In-Memory-Zustand unveraendert.
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Temp-Datei trotz Abbruch vorhanden: %v", err)
	}
	logAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(logBefore, logAfter) {
		t.Fatal("Log durch fehlgeschlagene Kompaktierung veraendert")
	}
	if q.file != fileBefore {
		t.Fatal("offene Log-Datei durch Fehlschlag geschlossen/ersetzt")
	}
	if q.StoredCount() != storedBefore || q.LogBytes() != snapshotBytes {
		t.Fatalf("In-Memory-Zustand veraendert: stored=%d logBytes=%d",
			q.StoredCount(), q.LogBytes())
	}
	gotAfter, err := q.Get(ids[0])
	if err != nil || gotAfter.Attempts != gotBefore.Attempts ||
		gotAfter.Status != gotBefore.Status {
		t.Fatalf("Item durch Fehlschlag veraendert: %v %+v", err, gotAfter)
	}
	for _, id := range ids {
		if _, err := q.Get(id); err != nil {
			t.Fatalf("Item nach Fehlschlag verloren: %v", err)
		}
	}

	// Queue bleibt benutzbar: Grenze wieder anheben (Operator),
	// neues Event anhaengen, Neustart liest alles.
	q.opts.MaxLogBytes = 1 << 20
	itNew, _, err := q.Add(DirToOrb, "event", json.RawMessage(`{"text":"neu"}`), "")
	if err != nil {
		t.Fatalf("Add nach fehlgeschlagener Kompaktierung: %v", err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	q2, err := NewQueueWithOptions(path, QueueOptions{MaxActiveItems: 100})
	if err != nil {
		t.Fatalf("Neustart nach Fehlschlag: %v", err)
	}
	defer q2.Close()
	if q2.StoredCount() != storedBefore+1 {
		t.Fatalf("Items nach Neustart: %d statt %d", q2.StoredCount(), storedBefore+1)
	}
	for _, id := range append(ids, itNew.ID) {
		if _, err := q2.Get(id); err != nil {
			t.Fatalf("Item nach Neustart verloren: %v", err)
		}
	}
}
