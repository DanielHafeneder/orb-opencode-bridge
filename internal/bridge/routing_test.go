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

// Agent/model: default and configured values are passed when the
// session is created (POST /api/session, fields agent and
// model{providerID,id}). Prompt requests no longer contain any
// model-routing metadata.
func TestSessionAgentModelDefaultAndConfigured(t *testing.T) {
	ts, _, sessionBody, promptBody := v2Mock(t, "sess-9", "ok")
	c := NewOpenCodeClient(ts.URL, "opencode", "test-password")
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
				t.Fatalf("prompt must not contain %q for agent/model selection: %s", key, *promptBody)
			}
		}
	}
	if _, err := c.Prompt(context.Background(), "Hello", "", "q-meta", testCreatedAt); err != nil {
		t.Fatal(err)
	}
	var sb sessionCreate
	if err := json.Unmarshal([]byte(*sessionBody), &sb); err != nil {
		t.Fatal(err)
	}
	if sb.Agent != "build" || sb.Model.ProviderID != "opencode" || sb.Model.ID != "muse-ember-1.1-free" {
		t.Fatalf("default agent/model on session create wrong: %s", *sessionBody)
	}
	assertPromptWithoutRoutingMetadata()
	c.Agent, c.ProviderID, c.ModelID = "plan", "anthropic", "claude-sonnet-4-5"
	if _, err := c.Prompt(context.Background(), "Hello", "", "q-meta-2", testCreatedAt); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(*sessionBody), &sb); err != nil {
		t.Fatal(err)
	}
	if sb.Agent != "plan" || sb.Model.ProviderID != "anthropic" || sb.Model.ID != "claude-sonnet-4-5" {
		t.Fatalf("configured agent/model on session create wrong: %s", *sessionBody)
	}
	assertPromptWithoutRoutingMetadata()
	// Existing session: no new session (so no overwriting of
	// agent/model) and no routing metadata in the prompt.
	c.Agent, c.ProviderID, c.ModelID = "build", "opencode", "muse-ember-1.1-free"
	before := *sessionBody
	if _, err := c.Prompt(context.Background(), "Hello", "sess-existing", "q-meta-existing", testCreatedAt); err != nil {
		t.Fatal(err)
	}
	if *sessionBody != before {
		t.Fatalf("existing session must not be created anew: %s", *sessionBody)
	}
	assertPromptWithoutRoutingMetadata()
	// An invalid agent is not sent at all.
	c.Agent = "build; rm -rf"
	if _, err := c.Prompt(context.Background(), "Hello", "", "q-meta-3", testCreatedAt); err == nil {
		t.Fatal("invalid agent accepted")
	}
	if *sessionBody != before {
		t.Fatalf("invalid agent sent anyway: %s", *sessionBody)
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
		t.Fatalf("env defaults wrong: %+v", cfg)
	}
	t.Setenv("OPENCODE_DEFAULT_AGENT", "plan")
	t.Setenv("OPENCODE_DEFAULT_PROVIDER_ID", "anthropic")
	t.Setenv("OPENCODE_DEFAULT_MODEL_ID", "claude-sonnet-4-5")
	cfg, err = LoadConfig()
	if err != nil || cfg.OpenCodeDefaultAgent != "plan" || cfg.OpenCodeDefaultModelID != "claude-sonnet-4-5" {
		t.Fatalf("env values wrong: %+v %v", cfg, err)
	}
	t.Setenv("OPENCODE_DEFAULT_MODEL_ID", "model with spaces")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("invalid model ID accepted")
	}
}

// OpenCode -> Muse -> OpenCode: the orchestrator session is kept
// across queue/claim, the reply goes as a prompt into the same
// session, and a duplicate reply is not executed twice.
func TestOrchestratorReplyRouting(t *testing.T) {
	oc, prompts, sessions := mockOpenCode(t)
	cfg := testConfig()
	client := NewOpenCodeClient(oc.URL, "opencode", "test-password")
	client.PollInterval = time.Millisecond
	ts, q, c := newTestServer(t, cfg, client)
	ctx := context.Background()

	code, raw, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Job for Muse", "session_id": "ses-orchestrator"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("opencode-webhook: %d %v %s", code, err, raw)
	}
	var queued struct {
		Queued string `json:"queued"`
	}
	if json.Unmarshal(raw, &queued) != nil || queued.Queued == "" {
		t.Fatalf("webhook without queue ID: %s", raw)
	}
	// reply_to while pending (not yet claimed) is rejected.
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "too early", "session_id": "ses-orchestrator", "reply_to": queued.Queued})
	if code != http.StatusConflict {
		t.Fatalf("reply_to while pending: HTTP %d", code)
	}
	// An unknown reply_to ID is rejected.
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "into the void", "session_id": "ses-orchestrator", "reply_to": "unknown-id-123"})
	if code != http.StatusForbidden {
		t.Fatalf("reply_to unknown: HTTP %d", code)
	}
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 0 {
		t.Fatalf("rejected replies in queue: %+v", got)
	}
	code, raw, err = c.Do(ctx, http.MethodPost, "/queue/claim", map[string]any{"direction": DirToMuse})
	if err != nil || code != 200 {
		t.Fatalf("claim: %d %v", code, err)
	}
	var claim struct {
		Item *Item `json:"item"`
	}
	if json.Unmarshal(raw, &claim) != nil || claim.Item == nil || claim.Item.SessionID != "ses-orchestrator" {
		t.Fatalf("claim without session correlation: %s", raw)
	}
	// A wrong session for the reply_to is rejected.
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "Reply", "session_id": "ses-other", "reply_to": claim.Item.ID})
	if code != http.StatusForbidden {
		t.Fatalf("wrong session: HTTP %d", code)
	}
	// Correct reply.
	code, raw, err = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "Result for orchestrator", "session_id": "ses-orchestrator", "reply_to": claim.Item.ID})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("reply: %d %v %s", code, err, raw)
	}
	// The same reply again: duplicate, no second job.
	code, raw, err = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "Result for orchestrator", "session_id": "ses-orchestrator", "reply_to": claim.Item.ID})
	if err != nil || code != http.StatusAccepted || !json.Valid(raw) {
		t.Fatalf("reply-duplicate: %d %v %s", code, err, raw)
	}
	var dupResp struct {
		Duplicate bool `json:"duplicate"`
	}
	_ = json.Unmarshal(raw, &dupResp)
	if !dupResp.Duplicate {
		t.Fatalf("second reply not recognized as duplicate: %s", raw)
	}
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 1 || got[0].ReplyTo != claim.Item.ID || got[0].SessionID != "ses-orchestrator" {
		t.Fatalf("reply queue wrong: %+v", got)
	}
	// Ack the job (done), reply again: duplicate detection only, no
	// second job/prompt.
	code, _, err = c.Do(ctx, http.MethodPost, "/queue/ack", map[string]any{"id": claim.Item.ID})
	if err != nil || code != 200 {
		t.Fatalf("ack: %d %v", code, err)
	}
	code, raw, err = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "Result for orchestrator", "session_id": "ses-orchestrator", "reply_to": claim.Item.ID})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("reply duplicate while done: %d %v %s", code, err, raw)
	}
	_ = json.Unmarshal(raw, &dupResp)
	if !dupResp.Duplicate {
		t.Fatalf("reply while done not idempotent: %s", raw)
	}
	if got := q.List(DirToOpenCode, StatusPending, 10); len(got) != 1 {
		t.Fatalf("duplicate while done enqueued: %+v", got)
	}
	// The worker delivers exactly once as a synthetic Muse reply into
	// the orchestrator session, not as a user prompt.
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.workerTick(ctx)
	if len(*prompts) != 1 {
		t.Fatalf("synthetic replies to OpenCode: %d", len(*prompts))
	}
	var pb map[string]any
	if json.Unmarshal([]byte((*prompts)[0]), &pb) != nil {
		t.Fatalf("synthetic body invalid: %s", (*prompts)[0])
	}
	if pb["text"] != museReplyText(claim.Item.ID, "Result for orchestrator") {
		t.Fatalf("synthetic text wrong: %s", (*prompts)[0])
	}
	if pb["description"] != "Muse reply (queue ID "+claim.Item.ID+")" {
		t.Fatalf("synthetic description wrong: %s", (*prompts)[0])
	}
	meta, ok := pb["metadata"].(map[string]any)
	if !ok || meta["source"] != "muse" || meta["queueID"] != claim.Item.ID || len(meta) != 2 {
		t.Fatalf("synthetic metadata wrong: %s", (*prompts)[0])
	}
	for _, key := range []string{"agent", "model"} {
		if _, exists := pb[key]; exists {
			t.Fatalf("synthetic reply must not overwrite session configuration (%q): %s", key, (*prompts)[0])
		}
	}
	if len(*sessions) != 0 {
		t.Fatalf("orchestrator reply must not create a new session: %v", *sessions)
	}
	delivered := q.List(DirToOpenCode, StatusDelivered, 10)
	if len(delivered) != 1 || delivered[0].SessionID != "ses-orchestrator" {
		t.Fatalf("delivered session wrong: %+v", delivered)
	}
	if pb["id"] != syntheticMessageID(delivered[0].ID) || pb["resume"] != true {
		t.Fatalf("synthetic ID/resume wrong: %s", (*prompts)[0])
	}
	// Feedback carries reply_to but is not itself answerable.
	feedback := q.List(DirToMuse, StatusPending, 10)
	if len(feedback) != 1 || feedback[0].Kind != "opencode_result" {
		t.Fatalf("feedback wrong: %+v", feedback)
	}
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "Loop", "session_id": "ses-orchestrator", "reply_to": feedback[0].ID})
	if code != http.StatusForbidden {
		t.Fatalf("reply_to on feedback: HTTP %d", code)
	}
}

// reply_resume=false is inherited from the original OpenCode job by
// the reply: synthetic delivery without an agent turn and without
// opencode_result feedback to Muse.
func TestReplyResumeFalseInheritedAndNoFeedback(t *testing.T) {
	oc, prompts, sessions := mockOpenCode(t)
	cfg := testConfig()
	client := NewOpenCodeClient(oc.URL, "opencode", "test-password")
	client.PollInterval = time.Millisecond
	ts, q, c := newTestServer(t, cfg, client)
	ctx := context.Background()

	code, raw, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Job", "session_id": "ses-transport", "reply_resume": false})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("opencode-webhook: %d %v %s", code, err, raw)
	}
	var queued struct {
		Queued string `json:"queued"`
	}
	if json.Unmarshal(raw, &queued) != nil || queued.Queued == "" {
		t.Fatalf("queue ID missing: %s", raw)
	}
	code, raw, err = c.Do(ctx, http.MethodPost, "/queue/claim", map[string]any{"direction": DirToMuse})
	if err != nil || code != 200 {
		t.Fatalf("claim: %d %v", code, err)
	}
	var claim struct {
		Item *Item `json:"item"`
	}
	if json.Unmarshal(raw, &claim) != nil || claim.Item == nil || claim.Item.ID != queued.Queued || claim.Item.ReplyResume == nil || *claim.Item.ReplyResume {
		t.Fatalf("claim without reply_resume=false: %s", raw)
	}
	code, raw, err = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "Transport reply", "session_id": "ses-transport", "reply_to": claim.Item.ID})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("reply: %d %v %s", code, err, raw)
	}
	// reply_resume must not be set by Muse.
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "x", "session_id": "ses-transport", "reply_to": claim.Item.ID, "reply_resume": false})
	if code != http.StatusBadRequest {
		t.Fatalf("reply_resume on /webhook/muse: HTTP %d", code)
	}
	// reply_resume only for kind=result.
	code, _, _ = ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "event", "text": "x", "reply_resume": false})
	if code != http.StatusBadRequest {
		t.Fatalf("reply_resume on kind=event: HTTP %d", code)
	}
	pending := q.List(DirToOpenCode, StatusPending, 10)
	if len(pending) != 1 || pending[0].ReplyResume == nil || *pending[0].ReplyResume {
		t.Fatalf("reply without inherited reply_resume=false: %+v", pending)
	}
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.workerTick(ctx)
	if len(*prompts) != 1 || len(*sessions) != 0 {
		t.Fatalf("synthetic delivery wrong: prompts=%d sessions=%d", len(*prompts), len(*sessions))
	}
	var pb map[string]any
	if json.Unmarshal([]byte((*prompts)[0]), &pb) != nil || pb["resume"] != false {
		t.Fatalf("resume=false not passed to OpenCode: %s", (*prompts)[0])
	}
	if feedback := q.List(DirToMuse, StatusPending, 10); len(feedback) != 0 {
		t.Fatalf("transport reply must not create feedback: %+v", feedback)
	}
	delivered := q.List(DirToOpenCode, StatusDelivered, 10)
	if len(delivered) != 1 || delivered[0].SessionID != "ses-transport" || delivered[0].ReplyTo != claim.Item.ID {
		t.Fatalf("delivered status wrong: %+v", delivered)
	}
}

// Independent Muse jobs get distinct sessions; an explicit known
// session is continued.
func TestIndependentSessionsDistinct(t *testing.T) {
	oc, prompts, sessions := mockOpenCode(t)
	cfg := testConfig()
	client := NewOpenCodeClient(oc.URL, "opencode", "test-password")
	client.PollInterval = time.Millisecond
	_, q, c := newTestServer(t, cfg, client)
	ctx := context.Background()
	srv := NewServer(cfg, q, client, slog.New(slog.NewTextHandler(io.Discard, nil)))
	// Use the newTestServer URL via client c: webhooks via c.
	for _, txt := range []string{"Job A", "Job B"} {
		code, raw, err := c.Do(ctx, http.MethodPost, "/webhook/muse", map[string]any{"kind": "prompt", "prompt": txt})
		if err != nil || code != http.StatusAccepted {
			t.Fatalf("webhook: %d %v %s", code, err, raw)
		}
		srv.workerTick(ctx)
	}
	delivered := q.List(DirToOpenCode, StatusDelivered, 10)
	if len(delivered) != 2 || delivered[0].SessionID == "" || delivered[0].SessionID == delivered[1].SessionID {
		t.Fatalf("sessions not independent: %+v", delivered)
	}
	for _, it := range delivered {
		if got, want := sessionIDMillis(t, it.SessionID), it.CreatedAt.UnixMilli()&(1<<36-1); got != want {
			t.Fatalf("session ID timestamp %d != queue CreatedAt %d (%s)", got, want, it.SessionID)
		}
	}
	// Each new session receives the configured defaults for agent and
	// model on session create; prompts no longer contain the old
	// model-routing metadata handoff.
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
			t.Fatalf("session %d without correct agent/model defaults: %s", i, rawSession)
		}
		if sb.ID != delivered[i].SessionID {
			t.Fatalf("session create ID %q != delivered session %q", sb.ID, delivered[i].SessionID)
		}
	}
	for _, rawPrompt := range *prompts {
		var pb map[string]any
		if json.Unmarshal([]byte(rawPrompt), &pb) != nil {
			t.Fatal(rawPrompt)
		}
		for _, key := range []string{"metadata", "agent", "model"} {
			if _, ok := pb[key]; ok {
				t.Fatalf("prompt with old routing metadata handoff %q: %s", key, rawPrompt)
			}
		}
	}
	// Continuing an explicitly known session is allowed, without
	// creating a new session or overwriting its configuration.
	code, _, err := c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "continue", "session_id": delivered[0].SessionID})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("explicit session: %d %v", code, err)
	}
	srv.workerTick(ctx)
	if len(*prompts) != 3 {
		t.Fatalf("prompts after continuation: %d", len(*prompts))
	}
	if len(*sessions) != 2 {
		t.Fatalf("existing session must not be created anew: %v", *sessions)
	}
	var cont map[string]any
	if json.Unmarshal([]byte((*prompts)[2]), &cont) != nil {
		t.Fatal((*prompts)[2])
	}
	for _, key := range []string{"metadata", "agent", "model"} {
		if _, ok := cont[key]; ok {
			t.Fatalf("existing session with routing metadata %q: %s", key, (*prompts)[2])
		}
	}
}

// Recovery: a reply in sending becomes unknown after a restart and
// is never delivered again.
func TestReplyRecoverySendingUnknown(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/queue.jsonl"
	q, err := NewQueue(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	orig, _, err := q.Add(DirToMuse, "result", json.RawMessage(`{"kind":"result","text":"x","session_id":"ses-orch"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	reply, _, err := q.Add(DirToOpenCode, "prompt",
		json.RawMessage(`{"kind":"prompt","prompt":"Reply","session_id":"ses-orch","reply_to":"`+orig.ID+`"}`), "reply:"+orig.ID)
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
		t.Fatalf("recovery wrong: %+v %v", got, err)
	}
	if pending := q2.List(DirToOpenCode, StatusPending, 10); len(pending) != 0 {
		t.Fatalf("unknown must not be pending: %+v", pending)
	}
}

// kind=result without a valid session_id: required, otherwise 400
// and nothing in the queue. kind=event without a session stays allowed.
func TestOpenCodeResultRequiresSessionID(t *testing.T) {
	ts, q, _ := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	for _, body := range []map[string]any{
		{"kind": "result", "text": "without session"},
		{"kind": "result", "text": "broken", "session_id": "id with spaces"},
		{"kind": "result", "text": "broken", "session_id": "../etc/passwd"},
	} {
		code, raw, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode", body)
		if err != nil || code != http.StatusBadRequest {
			t.Fatalf("result without valid session_id: %d %v %s", code, err, raw)
		}
	}
	if got := q.List(DirToMuse, StatusPending, 10); len(got) != 0 {
		t.Fatalf("rejected results in queue: %+v", got)
	}
	code, _, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "event", "text": "just an event"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("event without session: %d %v", code, err)
	}
	code, _, err = ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "with session", "session_id": "ses-orchestrator"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("result with session: %d %v", code, err)
	}
}

// Done without an already existing reply: no regular reply is
// possible anymore (duplicate detection only).
func TestReplyToDoneWithoutReplyRejected(t *testing.T) {
	ts, _, c := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	code, raw, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Job", "session_id": "ses-orch-done"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("webhook: %d %v %s", code, err, raw)
	}
	code, raw, err = c.Do(ctx, http.MethodPost, "/queue/claim", map[string]any{"direction": DirToMuse})
	if err != nil || code != 200 {
		t.Fatalf("claim: %d %v", code, err)
	}
	var claim struct {
		Item *Item `json:"item"`
	}
	if json.Unmarshal(raw, &claim) != nil || claim.Item == nil {
		t.Fatalf("claim response: %s", raw)
	}
	code, _, err = c.Do(ctx, http.MethodPost, "/queue/ack", map[string]any{"id": claim.Item.ID})
	if err != nil || code != 200 {
		t.Fatalf("ack: %d %v", code, err)
	}
	code, _, _ = c.Do(ctx, http.MethodPost, "/webhook/muse",
		map[string]any{"kind": "prompt", "prompt": "too late", "session_id": "ses-orch-done", "reply_to": claim.Item.ID})
	if code != http.StatusConflict {
		t.Fatalf("reply_to while done without reply: HTTP %d", code)
	}
}

// Concurrency: parallel identical replies enqueue exactly one; all
// others are duplicates (no regression, atomic AddReply instead of
// Get+Add).
func TestReplyConcurrentIdenticalExactlyOne(t *testing.T) {
	ts, q, c := newTestServer(t, testConfig(), nil)
	ctx := context.Background()
	code, _, err := ocClient(ts).Do(ctx, http.MethodPost, "/webhook/opencode",
		map[string]any{"kind": "result", "text": "Job", "session_id": "ses-orch-race"})
	if err != nil || code != http.StatusAccepted {
		t.Fatalf("webhook: %d %v", code, err)
	}
	code, raw, err := c.Do(ctx, http.MethodPost, "/queue/claim", map[string]any{"direction": DirToMuse})
	if err != nil || code != 200 {
		t.Fatalf("claim: %d %v", code, err)
	}
	var claim struct {
		Item *Item `json:"item"`
	}
	if json.Unmarshal(raw, &claim) != nil || claim.Item == nil {
		t.Fatalf("claim response: %s", raw)
	}
	const n = 16
	codes := make([]int, n)
	dups := make([]bool, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, raw, err := c.Do(ctx, http.MethodPost, "/webhook/muse",
				map[string]any{"kind": "prompt", "prompt": "Reply", "session_id": "ses-orch-race", "reply_to": claim.Item.ID})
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
			t.Fatalf("parallel reply %d: HTTP %d", i, codes[i])
		}
		if !dups[i] {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("expected exactly one fresh reply, %d", fresh)
	}
	if got := q.List(DirToOpenCode, StatusPending, 100); len(got) != 1 {
		t.Fatalf("queue entries: %d", len(got))
	}
}

// Race reply vs. ack: atomic means either the reply is enqueued
// while still in the claimed state (then it exists) or the ack wins
// and the reply is rejected with a conflict (then none exists). A
// reply while done must never come into existence without having
// existed before.
func TestReplyVsAckRaceAtomic(t *testing.T) {
	for iter := 0; iter < 50; iter++ {
		q, err := NewQueue(":memory:", 100)
		if err != nil {
			t.Fatal(err)
		}
		orig, _, err := q.Add(DirToMuse, "result",
			json.RawMessage(`{"kind":"result","text":"x","session_id":"ses-race"}`), "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.Claim(DirToMuse, time.Minute); err != nil {
			t.Fatal(err)
		}
		payload := json.RawMessage(`{"kind":"prompt","prompt":"Reply","session_id":"ses-race","reply_to":"` + orig.ID + `"}`)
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
				t.Fatalf("iter %d: reply ok, but %d entries", iter, len(replies))
			}
		} else {
			if !errors.Is(replyErr, ErrReplyConflict) {
				t.Fatalf("iter %d: unexpected error %v", iter, replyErr)
			}
			if len(replies) != 0 {
				t.Fatalf("iter %d: rejected reply enqueued anyway", iter)
			}
		}
		_ = q.Close()
	}
}

// All non-claimed states are rejected; done only as a duplicate of
// an existing reply.
func TestAddReplyStatusesRejected(t *testing.T) {
	for _, status := range []string{StatusPending, StatusDead, StatusUnknown, StatusSending, StatusDelivered} {
		q, err := NewQueue(":memory:", 100)
		if err != nil {
			t.Fatal(err)
		}
		orig, _, err := q.Add(DirToMuse, "result",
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
			t.Fatalf("Status %s: reply enqueued", status)
		}
		_ = q.Close()
	}
	// An expired claim lease counts as pending and is rejected.
	q, err := NewQueue(":memory:", 100)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	orig, _, err := q.Add(DirToMuse, "result",
		json.RawMessage(`{"kind":"result","text":"x","session_id":"ses-st"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Claim(DirToMuse, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	payload := json.RawMessage(`{"kind":"prompt","prompt":"A","session_id":"ses-st","reply_to":"` + orig.ID + `"}`)
	if _, _, err := q.AddReply(orig.ID, "ses-st", "prompt", payload); !errors.Is(err, ErrReplyConflict) {
		t.Fatalf("expired lease: err=%v", err)
	}
}
