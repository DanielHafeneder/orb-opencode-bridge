package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"
)

// Agent/Modell: Standardwerte und konfigurierte Werte werden beim
// Erstellen der Session uebergeben (POST /api/session, Felder agent
// und model{providerID,id}). Prompt-Requests enthalten keine
// Model-Routing-Metadaten mehr.
func TestSessionAgentModelDefaultAndConfigured(t *testing.T) {
	ts, _, sessionBody, promptBody := v2Mock(t, "sess-9", "ok")
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	type sessionCreate struct {
		Agent string `json:"agent"`
		Model struct {
			ProviderID string `json:"providerID"`
			ID         string `json:"id"`
		} `json:"model"`
	}
	assertPromptWithoutRoutingMetadata := func() {
		t.Helper()
		var pb map[string]any
		if json.Unmarshal([]byte(*promptBody), &pb) != nil {
			t.Fatal(*promptBody)
		}
		for _, key := range []string{"metadata", "agent", "model"} {
			if _, ok := pb[key]; ok {
				t.Fatalf("Prompt darf %q nicht zur Agent-/Modellwahl enthalten: %s", key, *promptBody)
			}
		}
	}
	if _, err := c.Prompt(context.Background(), "Hallo", "", "q-meta", testCreatedAt); err != nil {
		t.Fatal(err)
	}
	var sb sessionCreate
	if err := json.Unmarshal([]byte(*sessionBody), &sb); err != nil {
		t.Fatal(err)
	}
	if sb.Agent != "build" || sb.Model.ProviderID != "opencode" || sb.Model.ID != "muse-ember-1.1-free" {
		t.Fatalf("Standard-Agent/Modell beim Session-Create falsch: %s", *sessionBody)
	}
	assertPromptWithoutRoutingMetadata()
	c.Agent, c.ProviderID, c.ModelID = "plan", "anthropic", "claude-sonnet-4-5"
	if _, err := c.Prompt(context.Background(), "Hallo", "", "q-meta-2", testCreatedAt); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(*sessionBody), &sb); err != nil {
		t.Fatal(err)
	}
	if sb.Agent != "plan" || sb.Model.ProviderID != "anthropic" || sb.Model.ID != "claude-sonnet-4-5" {
		t.Fatalf("Konfigurierter Agent/Modell beim Session-Create falsch: %s", *sessionBody)
	}
	assertPromptWithoutRoutingMetadata()
	// Bestehende Session: keine neue Session (also kein Ueberschreiben
	// von Agent/Modell) und keine Routing-Metadaten im Prompt.
	c.Agent, c.ProviderID, c.ModelID = "build", "opencode", "muse-ember-1.1-free"
	before := *sessionBody
	if _, err := c.Prompt(context.Background(), "Hallo", "sess-bestehend", "q-meta-existing", testCreatedAt); err != nil {
		t.Fatal(err)
	}
	if *sessionBody != before {
		t.Fatalf("bestehende Session darf nicht neu erstellt werden: %s", *sessionBody)
	}
	assertPromptWithoutRoutingMetadata()
	// Ungueltiger Agent wird gar nicht gesendet.
	c.Agent = "build; rm -rf"
	if _, err := c.Prompt(context.Background(), "Hallo", "", "q-meta-3", testCreatedAt); err == nil {
		t.Fatal("ungueltiger Agent akzeptiert")
	}
	if *sessionBody != before {
		t.Fatalf("ungueltiger Agent trotzdem gesendet: %s", *sessionBody)
	}
}

func TestConfigMetadataEnvDefaultsAndValidation(t *testing.T) {
	t.Setenv("BRIDGE_MUSE_HMAC_SECRET", testSecret)
	t.Setenv("BRIDGE_OPENCODE_HMAC_SECRET", testOpenCodeSecret)
	t.Setenv("BRIDGE_MUSE_BEARER_TOKEN", testMuseBearerToken)
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpenCodeDefaultAgent != "build" || cfg.OpenCodeDefaultProviderID != "opencode" || cfg.OpenCodeDefaultModelID != "muse-ember-1.1-free" {
		t.Fatalf("Env-Defaults falsch: %+v", cfg)
	}
	t.Setenv("OPENCODE_DEFAULT_AGENT", "plan")
	t.Setenv("OPENCODE_DEFAULT_PROVIDER_ID", "anthropic")
	t.Setenv("OPENCODE_DEFAULT_MODEL_ID", "claude-sonnet-4-5")
	cfg, err = LoadConfig()
	if err != nil || cfg.OpenCodeDefaultAgent != "plan" || cfg.OpenCodeDefaultModelID != "claude-sonnet-4-5" {
		t.Fatalf("Env-Werte falsch: %+v %v", cfg, err)
	}
	t.Setenv("OPENCODE_DEFAULT_MODEL_ID", "modell mit leerzeichen")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("ungueltige Model-ID akzeptiert")
	}
}

// OpenCode -> Muse -> OpenCode: Orchestrator-Session bleibt ueber
// Queue/Claim erhalten, Rueckantwort geht als Prompt in dieselbe
// Session, doppelte Rueckantwort wird nicht doppelt ausgefuehrt.
func TestOrchestratorReplyRouting(t *testing.T) {
	oc, prompts, sessions := mockOpenCode(t)
	cfg := testConfig()
	client := NewOpenCodeClient(oc.URL, "opencode", "test-passwort")
	client.PollInterval = time.Millisecond
	ts, q, c := newTestServer(t, cfg, client)
	ctx := context.Background()

	code, raw, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Auftrag fuer Muse", "session_id": "ses-orchestrator"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("opencode-webhook: %d %v %s", code, err, raw)
	}
	var queued struct {
		Queued string `json:"queued"`
	}
	if json.Unmarshal(raw, &queued) != nil || queued.Queued == "" {
		t.Fatalf("Webhook ohne Queue-ID: %s", raw)
	}
	// reply_to bei pending (noch nicht geclaimt) wird abgelehnt.
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "zu frueh", "session_id": "ses-orchestrator", "reply_to": queued.Queued})
	if code != http.StatusConflict {
		t.Fatalf("reply_to bei pending: HTTP %d", code)
	}
	// Unbekannte reply_to-ID wird abgelehnt.
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "ins Leere", "session_id": "ses-orchestrator", "reply_to": "unbekannte-id-123"})
	if code != http.StatusForbidden {
		t.Fatalf("reply_to unbekannt: HTTP %d", code)
	}
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 0 {
		t.Fatalf("abgelehnte Rueckantworten in Queue: %+v", got)
	}
	code, raw, err = c.Do(ctx, http.MethodPost, "/queue/claim", map[string]any{"direction": DirToOrb})
	if err != nil || code != 200 {
		t.Fatalf("claim: %d %v", code, err)
	}
	var claim struct {
		Item *Item `json:"item"`
	}
	if json.Unmarshal(raw, &claim) != nil || claim.Item == nil || claim.Item.SessionID != "ses-orchestrator" {
		t.Fatalf("Claim ohne Session-Korrelation: %s", raw)
	}
	// Falsche Session zur reply_to wird abgelehnt.
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "Antwort", "session_id": "ses-andere", "reply_to": claim.Item.ID})
	if code != http.StatusForbidden {
		t.Fatalf("falsche Session: HTTP %d", code)
	}
	// Korrekte Rueckantwort.
	code, raw, err = c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "Ergebnis fuer Orchestrator", "session_id": "ses-orchestrator", "reply_to": claim.Item.ID})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("reply: %d %v %s", code, err, raw)
	}
	// Dieselbe Rueckantwort erneut: duplicate, kein zweiter Auftrag.
	code, raw, err = c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "Ergebnis fuer Orchestrator", "session_id": "ses-orchestrator", "reply_to": claim.Item.ID})
	if err != nil || code != http.StatusAccepted || !json.Valid(raw) {
		t.Fatalf("reply-duplicate: %d %v %s", code, err, raw)
	}
	var dupResp struct {
		Duplicate bool `json:"duplicate"`
	}
	_ = json.Unmarshal(raw, &dupResp)
	if !dupResp.Duplicate {
		t.Fatalf("zweite Rueckantwort nicht als duplicate erkannt: %s", raw)
	}
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 1 || got[0].ReplyTo != claim.Item.ID || got[0].SessionID != "ses-orchestrator" {
		t.Fatalf("Rueckantwort-Queue falsch: %+v", got)
	}
	// Auftrag ack'en (done), Rueckantwort erneut: nur Duplikat-
	// erkennung, kein zweiter Auftrag/Prompt.
	code, _, err = c.Do(ctx, http.MethodPost, "/queue/ack", map[string]any{"id": claim.Item.ID})
	if err != nil || code != 200 {
		t.Fatalf("ack: %d %v", code, err)
	}
	code, raw, err = c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "Ergebnis fuer Orchestrator", "session_id": "ses-orchestrator", "reply_to": claim.Item.ID})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("reply-duplicate bei done: %d %v %s", code, err, raw)
	}
	_ = json.Unmarshal(raw, &dupResp)
	if !dupResp.Duplicate {
		t.Fatalf("Rueckantwort bei done nicht idempotent: %s", raw)
	}
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 1 {
		t.Fatalf("Duplikat bei done eingereiht: %+v", got)
	}
	// Worker stellt genau einmal in die Orchestrator-Session zu.
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.workerTick(ctx)
	if len(*prompts) != 1 {
		t.Fatalf("Prompts an OpenCode: %d", len(*prompts))
	}
	var pb map[string]any
	if json.Unmarshal([]byte((*prompts)[0]), &pb) != nil || pb["text"] != "Ergebnis fuer Orchestrator" {
		t.Fatalf("Prompt-Body falsch: %s", (*prompts)[0])
	}
	if _, ok := pb["metadata"]; ok {
		t.Fatalf("Orchestrator-Rueckantwort darf Session-Konfiguration nicht ueberschreiben: %s", (*prompts)[0])
	}
	if len(*sessions) != 0 {
		t.Fatalf("Orchestrator-Rueckantwort darf keine neue Session erstellen: %v", *sessions)
	}
	delivered := q.List(DirToOpenCode, StatusDelivered, 10)
	if len(delivered) != 1 || delivered[0].SessionID != "ses-orchestrator" {
		t.Fatalf("Delivered-Session falsch: %+v", delivered)
	}
	// Feedback traegt reply_to, ist aber selbst nicht beantwortbar.
	feedback := q.List(DirToOrb, StatusPending, 10)
	if len(feedback) != 1 || feedback[0].Kind != "opencode_result" {
		t.Fatalf("Feedback falsch: %+v", feedback)
	}
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "Schleife", "session_id": "ses-orchestrator", "reply_to": feedback[0].ID})
	if code != http.StatusForbidden {
		t.Fatalf("reply_to auf Feedback: HTTP %d", code)
	}
}

// Unabhaengige Muse-Auftraege bekommen verschiedene Sessions,
// explizite bekannte Session wird fortgesetzt.
func TestIndependentSessionsDistinct(t *testing.T) {
	oc, prompts, sessions := mockOpenCode(t)
	cfg := testConfig()
	client := NewOpenCodeClient(oc.URL, "opencode", "test-passwort")
	client.PollInterval = time.Millisecond
	_, q, c := newTestServer(t, cfg, client)
	ctx := context.Background()
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	// newTestServer-URL ueber Client c nutzen: Webhooks ueber c.
	for _, txt := range []string{"Auftrag A", "Auftrag B"} {
		code, raw, err := c.Do(ctx, http.MethodPost, "/webhook/orb", map[string]any{"kind": "prompt", "prompt": txt})
		if err != nil || code != http.StatusAccepted {
			t.Fatalf("webhook: %d %v %s", code, err, raw)
		}
		srv.workerTick(ctx)
	}
	delivered := q.List(DirToOpenCode, StatusDelivered, 10)
	if len(delivered) != 2 || delivered[0].SessionID == "" || delivered[0].SessionID == delivered[1].SessionID {
		t.Fatalf("Sessions nicht unabhaengig: %+v", delivered)
	}
	for _, it := range delivered {
		if got, want := sessionIDMillis(t, it.SessionID), it.CreatedAt.UnixMilli()&(1<<36-1); got != want {
			t.Fatalf("Session-ID-Zeitstempel %d != Queue-CreatedAt %d (%s)", got, want, it.SessionID)
		}
	}
	// Jede neue Session erhaelt die konfigurierten Defaults fuer
	// Agent und Modell beim Session-Create; Prompts enthalten keine
	// alte Model-Routing-Metadatenuebergabe mehr.
	if len(*prompts) != 2 || len(*sessions) != 2 {
		t.Fatalf("Prompts/Session-Creates: %d/%d", len(*prompts), len(*sessions))
	}
	for i, rawSession := range *sessions {
		var sb struct {
			ID    string `json:"id"`
			Agent string `json:"agent"`
			Model struct {
				ProviderID string `json:"providerID"`
				ID         string `json:"id"`
			} `json:"model"`
		}
		if json.Unmarshal([]byte(rawSession), &sb) != nil {
			t.Fatal(rawSession)
		}
		if sb.Agent != "build" || sb.Model.ProviderID != "opencode" || sb.Model.ID != "muse-ember-1.1-free" {
			t.Fatalf("Session %d ohne korrekte Agent-/Modell-Defaults: %s", i, rawSession)
		}
		if sb.ID != delivered[i].SessionID {
			t.Fatalf("Session-Create-ID %q != zugestellte Session %q", sb.ID, delivered[i].SessionID)
		}
	}
	for _, rawPrompt := range *prompts {
		var pb map[string]any
		if json.Unmarshal([]byte(rawPrompt), &pb) != nil {
			t.Fatal(rawPrompt)
		}
		for _, key := range []string{"metadata", "agent", "model"} {
			if _, ok := pb[key]; ok {
				t.Fatalf("Prompt mit alter Routing-Metadatenuebergabe %q: %s", key, rawPrompt)
			}
		}
	}
	// Explizit bekannte Session fortsetzen ist erlaubt, ohne neue
	// Session zu erstellen oder deren Konfiguration zu ueberschreiben.
	code, _, err := c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "weiter", "session_id": delivered[0].SessionID})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("explizite Session: %d %v", code, err)
	}
	srv.workerTick(ctx)
	if len(*prompts) != 3 {
		t.Fatalf("Prompts nach Fortsetzung: %d", len(*prompts))
	}
	if len(*sessions) != 2 {
		t.Fatalf("bestehende Session darf nicht neu erstellt werden: %v", *sessions)
	}
	var cont map[string]any
	if json.Unmarshal([]byte((*prompts)[2]), &cont) != nil {
		t.Fatal((*prompts)[2])
	}
	for _, key := range []string{"metadata", "agent", "model"} {
		if _, ok := cont[key]; ok {
			t.Fatalf("bestehende Session mit Routing-Metadaten %q: %s", key, (*prompts)[2])
		}
	}
}

// Recovery: Rueckantwort in sending wird nach Neustart unknown und
// nie erneut zugestellt.
func TestReplyRecoverySendingUnknown(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/queue.jsonl"
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	orig, _, err := q.Add(DirToOrb, "result", json.RawMessage(`{"kind":"result","text":"x","session_id":"ses-orch"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	reply, _, err := q.Add(DirToOpenCode, "prompt",
		json.RawMessage(`{"kind":"prompt","prompt":"Antwort","session_id":"ses-orch","reply_to":"`+orig.ID+`"}`), "reply:"+orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.MarkSending(reply.ID); err != nil {
		t.Fatal(err)
	}
	_ = q.Close()
	q2, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	got, err := q2.Get(reply.ID)
	if err != nil || got.Status != StatusUnknown || got.SessionID != "ses-orch" || got.ReplyTo != orig.ID {
		t.Fatalf("Recovery falsch: %+v %v", got, err)
	}
	if pending := q2.List(DirToOpenCode, StatusPending, 10); len(pending) != 0 {
		t.Fatalf("unknown darf nicht pending sein: %+v", pending)
	}
}

// kind=result ohne/gueltige session_id: Pflicht, sonst 400 und
// nichts in der Queue. kind=event ohne Session bleibt erlaubt.
func TestOpenCodeResultRequiresSessionID(t *testing.T) {
	ts, q, _ := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	for _, body := range []map[string]any{
		{"kind": "result", "text": "ohne Session"},
		{"kind": "result", "text": "kaputt", "session_id": "id mit leerzeichen"},
		{"kind": "result", "text": "kaputt", "session_id": "../etc/passwd"},
	} {
		code, raw, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode", body)
		if err != nil || code != http.StatusBadRequest {
			t.Fatalf("result ohne gueltige session_id: %d %v %s", code, err, raw)
		}
	}
	if got := q.List(DirToOrb, StatusPending, 10); len(got) != 0 {
		t.Fatalf("abgelehnte results in Queue: %+v", got)
	}
	code, _, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "event", "text": "nur Ereignis"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("event ohne Session: %d %v", code, err)
	}
	code, _, err = ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "mit Session", "session_id": "ses-orchestrator"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("result mit Session: %d %v", code, err)
	}
}

// done ohne bereits existierende Rueckantwort: keine regulaere
// Rueckantwort mehr moeglich (nur Duplikaterkennung).
func TestReplyToDoneWithoutReplyRejected(t *testing.T) {
	ts, _, c := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	code, raw, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Auftrag", "session_id": "ses-orch-done"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("webhook: %d %v %s", code, err, raw)
	}
	code, raw, err = c.Do(ctx, http.MethodPost, "/queue/claim", map[string]any{"direction": DirToOrb})
	if err != nil || code != 200 {
		t.Fatalf("claim: %d %v", code, err)
	}
	var claim struct {
		Item *Item `json:"item"`
	}
	if json.Unmarshal(raw, &claim) != nil || claim.Item == nil {
		t.Fatalf("claim-Antwort: %s", raw)
	}
	code, _, err = c.Do(ctx, http.MethodPost, "/queue/ack", map[string]any{"id": claim.Item.ID})
	if err != nil || code != 200 {
		t.Fatalf("ack: %d %v", code, err)
	}
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "zu spaet", "session_id": "ses-orch-done", "reply_to": claim.Item.ID})
	if code != http.StatusConflict {
		t.Fatalf("reply_to bei done ohne Rueckantwort: HTTP %d", code)
	}
}

// Concurrency: parallele identische Rueckantworten reihen genau eine
// ein, alle anderen sind Duplikate (keine Regression, atomares
// AddReply statt Get+Add).
func TestReplyConcurrentIdenticalExactlyOne(t *testing.T) {
	ts, q, c := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	code, _, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Auftrag", "session_id": "ses-orch-race"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("webhook: %d %v", code, err)
	}
	code, raw, err := c.Do(ctx, http.MethodPost, "/queue/claim", map[string]any{"direction": DirToOrb})
	if err != nil || code != 200 {
		t.Fatalf("claim: %d %v", code, err)
	}
	var claim struct {
		Item *Item `json:"item"`
	}
	if json.Unmarshal(raw, &claim) != nil || claim.Item == nil {
		t.Fatalf("claim-Antwort: %s", raw)
	}
	const n = 16
	codes := make([]int, n)
	dups := make([]bool, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, raw, err := c.Do(ctx, http.MethodPost, "/webhook/orb",
				map[string]any{"kind": "prompt", "prompt": "Antwort", "session_id": "ses-orch-race", "reply_to": claim.Item.ID})
			if err != nil {
				t.Errorf("reply %d: %v", i, err)
				return
			}
			codes[i] = code
			var resp struct {
				Duplicate bool `json:"duplicate"`
			}
			_ = json.Unmarshal(raw, &resp)
			dups[i] = resp.Duplicate
		}(i)
	}
	wg.Wait()
	fresh := 0
	for i := 0; i < n; i++ {
		if codes[i] != http.StatusAccepted {
			t.Fatalf("parallele Rueckantwort %d: HTTP %d", i, codes[i])
		}
		if !dups[i] {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("genau eine frische Rueckantwort erwartet, %d", fresh)
	}
	if got := q.List(DirToOpenCode, StatusPending, 100); len(got) != 1 {
		t.Fatalf("Queue-Eintraege: %d", len(got))
	}
}

// Race Rueckantwort vs. Ack: atomar bedeutet, entweder die
// Rueckantwort wird noch im claimed-Zustand eingereiht (dann
// existiert sie) oder der Ack gewinnt und die Rueckantwort wird mit
// Konflikt abgelehnt (dann existiert keine). Niemals darf eine
// Rueckantwort bei done ohne vorherige Existenz entstehen.
func TestReplyVsAckRaceAtomic(t *testing.T) {
	for iter := 0; iter < 50; iter++ {
		q, err := NewQueue(":memory:", 100)
		if err != nil {
			t.Fatal(err)
		}
		orig, _, err := q.Add(DirToOrb, "result",
			json.RawMessage(`{"kind":"result","text":"x","session_id":"ses-race"}`), "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.Claim(DirToOrb, time.Minute); err != nil {
			t.Fatal(err)
		}
		payload := json.RawMessage(`{"kind":"prompt","prompt":"Antwort","session_id":"ses-race","reply_to":"` + orig.ID + `"}`)
		var wg sync.WaitGroup
		var replyErr, ackErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, replyErr = q.AddReply(orig.ID, "ses-race", "prompt", payload)
		}()
		go func() {
			defer wg.Done()
			ackErr = q.Ack(orig.ID)
		}()
		wg.Wait()
		if ackErr != nil {
			t.Fatalf("ack: %v", ackErr)
		}
		replies := q.List(DirToOpenCode, "", 100)
		if replyErr == nil {
			if len(replies) != 1 {
				t.Fatalf("iter %d: Rueckantwort ok, aber %d Eintraege", iter, len(replies))
			}
		} else {
			if !errors.Is(replyErr, ErrReplyConflict) {
				t.Fatalf("iter %d: unerwarteter Fehler %v", iter, replyErr)
			}
			if len(replies) != 0 {
				t.Fatalf("iter %d: abgelehnte Rueckantwort trotzdem eingereiht", iter)
			}
		}
		_ = q.Close()
	}
}

// Alle nicht-claimed Zustaende werden abgelehnt, done nur als
// Duplikat einer existierenden Rueckantwort.
func TestAddReplyStatusesRejected(t *testing.T) {
	for _, status := range []string{StatusPending, StatusDead, StatusUnknown, StatusSending, StatusDelivered} {
		q, err := NewQueue(":memory:", 100)
		if err != nil {
			t.Fatal(err)
		}
		orig, _, err := q.Add(DirToOrb, "result",
			json.RawMessage(`{"kind":"result","text":"x","session_id":"ses-st"}`), "")
		if err != nil {
			t.Fatal(err)
		}
		q.mu.Lock()
		q.items[orig.ID].Status = status
		q.mu.Unlock()
		payload := json.RawMessage(`{"kind":"prompt","prompt":"A","session_id":"ses-st","reply_to":"` + orig.ID + `"}`)
		if _, _, err := q.AddReply(orig.ID, "ses-st", "prompt", payload); !errors.Is(err, ErrReplyConflict) {
			t.Fatalf("Status %s: err=%v", status, err)
		}
		if got := q.List(DirToOpenCode, "", 100); len(got) != 0 {
			t.Fatalf("Status %s: Rueckantwort eingereiht", status)
		}
		_ = q.Close()
	}
	// Abgelaufene Claim-Lease zaehlt als pending und wird abgelehnt.
	q, err := NewQueue(":memory:", 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	orig, _, err := q.Add(DirToOrb, "result",
		json.RawMessage(`{"kind":"result","text":"x","session_id":"ses-st"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Claim(DirToOrb, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	payload := json.RawMessage(`{"kind":"prompt","prompt":"A","session_id":"ses-st","reply_to":"` + orig.ID + `"}`)
	if _, _, err := q.AddReply(orig.ID, "ses-st", "prompt", payload); !errors.Is(err, ErrReplyConflict) {
		t.Fatalf("abgelaufene Lease: err=%v", err)
	}
}
