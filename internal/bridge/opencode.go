package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OpenCodeClient talks to `opencode serve` (default http://127.0.0.1:4096).
// API (OpenCode 2.7.0, V2): POST /api/session -> {data: Session.Info},
// POST /api/session/{id}/prompt with {"id":"...","text":"..."} ->
// {data: Session.Inbox.User} (acceptance only, the agent runs asynchronously),
// GET /api/session/{id}/message -> {data: [...], cursor: {...}},
// GET /api/info. Password only from the environment, basic auth "opencode".
const OpenCodeWorkspace = "/srv/opencode/workspace"

type OpenCodeClient struct {
	Base     string
	Username string
	Password string
	// Session defaults; empty = default values from config.go.
	Agent      string
	ProviderID string
	ModelID    string
	HTTP       *http.Client
	// Retry behaviour; settable small in tests.
	MaxRetries  int
	BackoffBase time.Duration
	// Polling for the finished assistant reply; settable small in tests.
	PollInterval time.Duration
	PollTimeout  time.Duration
}

func NewOpenCodeClient(base, username, password string) *OpenCodeClient {
	return &OpenCodeClient{
		Base:       strings.TrimRight(base, "/"),
		Username:   username,
		Password:   password,
		Agent:      DefaultOpenCodeAgent,
		ProviderID: DefaultOpenCodeProviderID,
		ModelID:    DefaultOpenCodeModelID,
		HTTP: &http.Client{
			Timeout: 120 * time.Second, // agent replies can take a while
			// Do not follow redirects to other hosts (SSRF/leak protection:
			// basic auth would otherwise travel along).
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return errors.New("too many redirects")
				}
				if req.URL.Host != via[0].URL.Host {
					return errors.New("redirect to another host refused")
				}
				return nil
			},
		},
		MaxRetries:   3,
		BackoffBase:  500 * time.Millisecond,
		PollInterval: 2 * time.Second,
		PollTimeout:  10 * time.Minute,
	}
}

// HTTPError with a status code, so retry logic can distinguish 4xx (do not repeat)
// from 5xx/network (repeat). The response body
// is deliberately not carried along/logged (could contain prompt contents or
// internal details).
type HTTPError struct {
	Status int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("OpenCode HTTP %d", e.Status)
}

func (e *HTTPError) Retryable() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests
}

// ErrDeliveryUnknown: the prompt may already have been processed by
// OpenCode, but the response was lost / the outcome is unclear.
// Never execute again automatically; manual clarification needed.
var ErrDeliveryUnknown = errors.New("delivery outcome unknown")

type DeliveryUnknownError struct{ Cause error }

func (e *DeliveryUnknownError) Error() string {
	return ErrDeliveryUnknown.Error() + ": " + e.Cause.Error()
}
func (e *DeliveryUnknownError) Unwrap() error { return e.Cause }
func (e *DeliveryUnknownError) Is(target error) bool {
	return target == ErrDeliveryUnknown
}
func IsDeliveryUnknown(err error) bool { return errors.Is(err, ErrDeliveryUnknown) }

// classifyPromptError separates clearly not delivered (dial error
// before connecting, HTTP 4xx except 408) from unknown (timeout,
// connection drop, 408/5xx, broken response after processing).
func classifyPromptError(err error) error {
	if err == nil {
		return nil
	}
	var he *HTTPError
	if errors.As(err, &he) {
		if he.Status < 500 && he.Status != http.StatusRequestTimeout {
			return err // clearly rejected, not processed
		}
		return &DeliveryUnknownError{Cause: err}
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return err // never connected, prompt not sent
	}
	if errors.Is(err, errNotSent) {
		return err
	}
	return &DeliveryUnknownError{Cause: err}
}

var errNotSent = errors.New("not sent")

// do repeats only idempotent GETs. POSTs (session/prompt) are
// never repeated blindly: after a connection drop, OpenCode could
// already have processed the prompt (multiple execution).
func (c *OpenCodeClient) do(ctx context.Context, method, path string, payload any) (json.RawMessage, error) {
	retries := 0
	if method == http.MethodGet {
		retries = c.MaxRetries
	}
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			backoff := c.BackoffBase << (attempt - 1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
			}
		}
		out, err := c.doOnce(ctx, method, path, payload)
		if err == nil {
			return out, nil
		}
		lastErr = err
		var he *HTTPError
		if errors.As(err, &he) && !he.Retryable() {
			return nil, err
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (c *OpenCodeClient) doOnce(ctx context.Context, method, path string, payload any) (json.RawMessage, error) {
	// Second line of defence next to Config.Validate: never talk to OpenCode
	// without basic auth, even with direct
	// client construction. No password value in the message.
	if strings.TrimSpace(c.Password) == "" {
		return nil, fmt.Errorf("%w: OPENCODE_SERVER_PASSWORD is missing or empty (basic auth required)", errNotSent)
	}
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(c.Username, c.Password)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("OpenCode unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPError{Status: resp.StatusCode}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage("{}"), nil
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("OpenCode response is not JSON (%d bytes)", len(raw))
	}
	return json.RawMessage(raw), nil
}

func (c *OpenCodeClient) Health(ctx context.Context) (json.RawMessage, error) {
	return c.do(ctx, http.MethodGet, "/api/info", nil)
}

// PromptResult: session ID, extracted reply text + raw
// assistant messages of the turn.
type PromptResult struct {
	SessionID string          `json:"session_id"`
	Text      string          `json:"text"`
	Result    json.RawMessage `json:"result"`
}

type v2Envelope struct {
	Data json.RawMessage `json:"data"`
}

// sessionIDForQueue: deterministic, valid session ID from queue ID
// and creation time. Format per the Session.ID spec: ses_ + 12 hex characters
// (inverted millisecond timestamp, low 48 bits) + 14
// base62 characters. Hex is a subset of base62; the 14 characters come
// deterministically from the hash of the queue ID. The timestamp must come from the
// stable queue CreatedAt, because the OpenCode free-tier gateway
// checks the embedded timestamp and rejects random prefixes with
// FreeUsageLimitError. The V2 API returns, for an already existing ID, the
// existing session unchanged, so a lost create response
// creates no second session.
func sessionIDForQueue(idempotencyKey string, createdAt time.Time) string {
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	sum := sha256.Sum256([]byte("muse-bridge-session:" + idempotencyKey))
	tail := hex.EncodeToString(sum[6:13]) // 14 hex characters, a subset of base62
	current := uint64(createdAt.UnixMilli())<<12 | 1
	prefix := fmt.Sprintf("%012x", ^current&0xffffffffffff)
	return "ses_" + prefix + tail
}

// promptMessageID: deterministic idempotency ID from the queue ID.
// The V2 API returns the original for the same ID instead of creating a
// second message; still, nothing is ever repeated blindly.
func promptMessageID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("muse-bridge:" + idempotencyKey))
	return "msg_" + hex.EncodeToString(sum[:16])
}

// syntheticMessageID: deterministic idempotency ID for synthetic
// Muse replies, separated from the prompt namespace.
func syntheticMessageID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("muse-bridge-synthetic:" + idempotencyKey))
	return "msg_" + hex.EncodeToString(sum[:16])
}

// museReplyText embeds the Muse reply visibly as a background result
// instead of letting it look like user input.
func museReplyText(queueID, text string) string {
	return fmt.Sprintf("<background-result kind=\"muse\" queue=\"%s\" state=\"completed\">\n%s\n</background-result>", queueID, text)
}

// SyntheticReply delivers a Muse reply as a synthetic message
// into an existing session (POST /api/session/{id}/synthetic).
// resume=false only enqueues into the inbox without starting an agent turn
// (for the synchronous transport session of muse_run). Only with resume=true
// does it wait for the completed assistant turn.
func (c *OpenCodeClient) SyntheticReply(ctx context.Context, text, sessionID, idempotencyKey, replyTo string, resume bool) (*PromptResult, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("Muse reply empty")
	}
	if sessionID == "" || !sessionPattern.MatchString(sessionID) {
		return nil, errors.New("session ID invalid")
	}
	if replyTo == "" || !sessionPattern.MatchString(replyTo) {
		return nil, errors.New("reply-to invalid")
	}
	if idempotencyKey == "" {
		return nil, fmt.Errorf("%w: idempotency key for synthetic reply is missing", errNotSent)
	}
	msgID := syntheticMessageID(idempotencyKey)
	body := map[string]any{
		"id":          msgID,
		"text":        museReplyText(replyTo, text),
		"description": "Muse reply (queue ID " + replyTo + ")",
		"metadata": map[string]any{
			"source":  "muse",
			"queueID": replyTo,
		},
		"resume": resume,
	}
	path := "/api/session/" + url.PathEscape(sessionID) + "/synthetic"
	raw, err := c.do(ctx, http.MethodPost, path, body)
	if err != nil {
		return nil, fmt.Errorf("send synthetic reply: %w", classifyPromptError(err))
	}
	var env v2Envelope
	var inbox struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &env) != nil || len(env.Data) == 0 || json.Unmarshal(env.Data, &inbox) != nil || inbox.ID == "" {
		return nil, &DeliveryUnknownError{Cause: errors.New("synthetic acceptance response invalid")}
	}
	if inbox.ID != msgID {
		return nil, &DeliveryUnknownError{Cause: errors.New("synthetic acceptance with unexpected ID")}
	}
	if !resume {
		return &PromptResult{SessionID: sessionID, Text: text}, nil
	}
	return c.waitForAnswer(ctx, sessionID, msgID)
}

// Prompt sends a prompt (V2, asynchronous) and waits by polling
// for the finished assistant reply. The acceptance response
// (Session.Inbox.User) is NOT the finished reply. A turn is finished only
// when an idle marker stands after our user message.
// Without a SessionID, a new session is created in the fixed workspace;
// createdAt comes from the queue item and determines the session ID timestamp.
func (c *OpenCodeClient) Prompt(ctx context.Context, text, sessionID, idempotencyKey string, createdAt time.Time) (*PromptResult, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("prompt empty")
	}
	if sessionID != "" && !sessionPattern.MatchString(sessionID) {
		return nil, errors.New("session ID invalid")
	}
	// Default metadata only for a newly created Muse session.
	// With an explicit existing session (incl. an orchestrator
	// reply), metadata is omitted completely, so
	// existing session settings (model/agent) are not overwritten by
	// defaults.
	newSession := sessionID == ""
	if newSession {
		if idempotencyKey == "" {
			// Without a queue ID, no deterministic session ID: better
			// not send at all than blindly create a session.
			return nil, fmt.Errorf("%w: idempotency key for session creation is missing", errNotSent)
		}
		agent, providerID, modelID := c.Agent, c.ProviderID, c.ModelID
		if agent == "" {
			agent = DefaultOpenCodeAgent
		}
		if providerID == "" {
			providerID = DefaultOpenCodeProviderID
		}
		if modelID == "" {
			modelID = DefaultOpenCodeModelID
		}
		if err := ValidateOpenCodeMetadata(agent, providerID, modelID); err != nil {
			return nil, fmt.Errorf("%w: %v", errNotSent, err)
		}
		wantID := sessionIDForQueue(idempotencyKey, createdAt)
		// OpenCode V2 chooses agent and model when creating the session.
		// Prompt.metadata is only application metadata and is not seen by the model
		// or used for model/agent selection.
		raw, err := c.do(ctx, http.MethodPost, "/api/session", map[string]any{
			"id":       wantID,
			"location": map[string]any{"directory": OpenCodeWorkspace},
			"agent":    agent,
			"model": map[string]any{
				"providerID": providerID,
				"id":         modelID,
			},
		})
		if err != nil {
			// The session could have been created server-side: unclear
			// outcome = unknown, never create again blindly.
			// Clear cases (dial/4xx) stay clear.
			return nil, fmt.Errorf("create session: %w", classifyPromptError(err))
		}
		var env v2Envelope
		var info struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &env) != nil || len(env.Data) == 0 || json.Unmarshal(env.Data, &info) != nil || info.ID == "" {
			return nil, &DeliveryUnknownError{Cause: errors.New("session response invalid or without ID")}
		}
		if info.ID != wantID || !sessionPattern.MatchString(info.ID) {
			return nil, &DeliveryUnknownError{Cause: errors.New("session response with unexpected ID")}
		}
		sessionID = info.ID
	}
	msgID := ""
	body := map[string]any{"text": text}
	if idempotencyKey != "" {
		msgID = promptMessageID(idempotencyKey)
		body["id"] = msgID
	}
	path := "/api/session/" + url.PathEscape(sessionID) + "/prompt"
	raw, err := c.do(ctx, http.MethodPost, path, body)
	if err != nil {
		return nil, fmt.Errorf("send prompt: %w", classifyPromptError(err))
	}
	// Check acceptance: data must be the enqueued user message.
	var env v2Envelope
	var inbox struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &env) != nil || len(env.Data) == 0 || json.Unmarshal(env.Data, &inbox) != nil || inbox.ID == "" {
		// The prompt could have been accepted: outcome unknown, no retry.
		return nil, &DeliveryUnknownError{Cause: errors.New("prompt acceptance response invalid")}
	}
	if msgID == "" {
		msgID = inbox.ID
	}
	return c.waitForAnswer(ctx, sessionID, msgID)
}

type v2Message struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Outcome string `json:"outcome"`
	Finish  string `json:"finish"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// maxMessagePages bounds loading older pages per poll
// (100 messages/page). If our user message is still missing after that,
// NO outcome is guessed: keep polling until PollTimeout, then
// unknown. An idle/assistant without our user message in the
// loaded window never proves our turn.
const maxMessagePages = 10

type v2MessagePage struct {
	Data   []json.RawMessage `json:"data"`
	Cursor struct {
		Previous string `json:"previous"`
		Next     string `json:"next"`
	} `json:"cursor"`
}

// fetchTurnMessages loads the newest messages (desc) and, if
// our user message is not among them, loads older pages in a bounded way
// via cursor.next (without order, as the API requires).
// Return value chronological. Errors/invalid data = DeliveryUnknown.
func (c *OpenCodeClient) fetchTurnMessages(ctx context.Context, sessionID, msgID string, deadline time.Time) ([]v2Message, map[string]json.RawMessage, error) {
	base := "/api/session/" + url.PathEscape(sessionID) + "/message"
	path := base + "?order=desc&limit=100"
	var desc []json.RawMessage
	seenCursors := map[string]bool{}
	for page := 0; page < maxMessagePages; page++ {
		if time.Now().After(deadline) {
			return nil, nil, &DeliveryUnknownError{Cause: errors.New("timeout waiting for OpenCode reply")}
		}
		raw, err := c.do(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, nil, &DeliveryUnknownError{Cause: fmt.Errorf("fetch reply: %w", err)}
		}
		var pg v2MessagePage
		if json.Unmarshal(raw, &pg) != nil || pg.Data == nil {
			return nil, nil, &DeliveryUnknownError{Cause: errors.New("messages response invalid")}
		}
		desc = append(desc, pg.Data...)
		found := false
		for _, r := range pg.Data {
			var m v2Message
			if json.Unmarshal(r, &m) != nil {
				return nil, nil, &DeliveryUnknownError{Cause: errors.New("message invalid")}
			}
			if m.ID == msgID {
				found = true
			}
		}
		if found || pg.Cursor.Next == "" {
			break
		}
		if len(pg.Cursor.Next) > 4096 || seenCursors[pg.Cursor.Next] {
			return nil, nil, &DeliveryUnknownError{Cause: errors.New("messages cursor invalid")}
		}
		seenCursors[pg.Cursor.Next] = true
		path = base + "?limit=100&cursor=" + url.QueryEscape(pg.Cursor.Next)
	}
	msgs := make([]v2Message, 0, len(desc))
	rawByID := map[string]json.RawMessage{}
	for i := len(desc) - 1; i >= 0; i-- {
		var m v2Message
		if json.Unmarshal(desc[i], &m) != nil {
			return nil, nil, &DeliveryUnknownError{Cause: errors.New("message invalid")}
		}
		msgs = append(msgs, m)
		rawByID[m.ID] = desc[i]
	}
	return msgs, rawByID, nil
}

// waitForAnswer polls the message list until, after our
// user message, an idle marker closes the turn. Only
// outcome=succeeded is success; failed/interrupted are errors
// (as DeliveryUnknown, so the worker never sends again),
// every other outcome value is invalid = unknown. Without an
// idle marker (e.g. the next user turn) there is NO success
// and no partial reply: unknown. Timeout/error after acceptance
// = DeliveryUnknown, never send again.
func (c *OpenCodeClient) waitForAnswer(ctx context.Context, sessionID, msgID string) (*PromptResult, error) {
	deadline := time.Now().Add(c.PollTimeout)
	for {
		msgs, rawByID, err := c.fetchTurnMessages(ctx, sessionID, msgID, deadline)
		if err != nil {
			return nil, err
		}
		seen := false
		var texts []string
		var assistant []json.RawMessage
		for _, m := range msgs {
			if m.ID == msgID {
				seen = true
				continue
			}
			if !seen {
				continue
			}
			switch m.Type {
			case "assistant":
				assistant = append(assistant, rawByID[m.ID])
				for _, part := range m.Content {
					if part.Type == "text" && part.Text != "" {
						texts = append(texts, part.Text)
					}
				}
			case "idle":
				switch m.Outcome {
				case "succeeded":
					result, _ := json.Marshal(map[string]any{
						"text": strings.Join(texts, "\n"), "outcome": m.Outcome, "messages": assistant,
					})
					return &PromptResult{SessionID: sessionID, Text: strings.Join(texts, "\n"), Result: result}, nil
				case "failed", "interrupted":
					return nil, &DeliveryUnknownError{Cause: fmt.Errorf("OpenCode turn %s, no retry", m.Outcome)}
				default:
					return nil, &DeliveryUnknownError{Cause: errors.New("idle marker with invalid outcome")}
				}
			case "user", "synthetic":
				// Next turn (user or synthetic note) without an
				// idle close of our turn: incomplete, return no
				// reply.
				return nil, &DeliveryUnknownError{Cause: errors.New("turn ended without idle close")}
			}
		}
		if time.Now().After(deadline) {
			return nil, &DeliveryUnknownError{Cause: errors.New("timeout waiting for OpenCode reply")}
		}
		select {
		case <-ctx.Done():
			return nil, &DeliveryUnknownError{Cause: ctx.Err()}
		case <-time.After(c.PollInterval):
		}
	}
}
