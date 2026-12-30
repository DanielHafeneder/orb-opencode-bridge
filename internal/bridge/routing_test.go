package bridge

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"
)

// Metadata: Standardwerte und konfigurierte Werte landen exakt in der
// Weboberflaechen-Struktur im Prompt-Body.
func TestPromptMetadataDefaultAndConfigured(t *testing.T) {
	ts, _, _, promptBody := v2Mock(t, "sess-9", "ok")
	c := NewOpenCodeClient(ts.URL, "opencode", "test-passwort")
	c.PollInterval = time.Millisecond
	if _, err := c.Prompt(context.Background(), "Hallo", "sess-orch", "q-meta"); err != nil {
		t.Fatal(err)
	}
	var pb struct {
		Text     string `json:"text"`
		Metadata struct {
			Agent string `json:"agent"`
			Model struct {
				ProviderID string `json:"providerID"`
				ModelID    string `json:"modelID"`
			} `json:"model"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(*promptBody), &pb); err != nil {
		t.Fatal(err)
	}
	if pb.Metadata.Agent != "build" || pb.Metadata.Model.ProviderID != "opencode" || pb.Metadata.Model.ModelID != "muse-ember-1.1-free" {
		t.Fatalf("Standard-Metadata falsch: %s", *promptBody)
	}
	c.Agent, c.ProviderID, c.ModelID = "plan", "anthropic", "claude-sonnet-4-5"
	if _, err := c.Prompt(context.Background(), "Hallo", "sess-orch", "q-meta-2"); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(*promptBody), &pb); err != nil {
		t.Fatal(err)
	}
	if pb.Metadata.Agent != "plan" || pb.Metadata.Model.ProviderID != "anthropic" || pb.Metadata.Model.ModelID != "claude-sonnet-4-5" {
		t.Fatalf("Konfigurierte Metadata falsch: %s", *promptBody)
	}
	// Ungueltige Metadata wird gar nicht gesendet.
	c.Agent = "build; rm -rf"
	if _, err := c.Prompt(context.Background(), "Hallo", "sess-orch", "q-meta-3"); err == nil {
		t.Fatal("ungueltiger Agent akzeptiert")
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
	oc, prompts := mockOpenCode(t)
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
	if _, ok := pb["metadata"]; !ok {
		t.Fatalf("Prompt ohne Metadata: %s", (*prompts)[0])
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
	oc, _ := mockOpenCode(t)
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
	// Explizit bekannte Session fortsetzen ist erlaubt.
	code, _, err := c.Do(ctx, http.MethodPost, "/webhook/orb",
		map[string]any{"kind": "prompt", "prompt": "weiter", "session_id": delivered[0].SessionID})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("explizite Session: %d %v", code, err)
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
