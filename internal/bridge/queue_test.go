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
