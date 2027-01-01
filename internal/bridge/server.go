package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Server is the HTTP layer of the bridge.
//
// Role-based permissions (separate HMAC secrets + Muse bearer, see auth.go):
//
//	GET  /health              open, no details
//	POST /webhook/muse        Muse ONLY: task to OpenCode
//	POST /webhook/opencode    OpenCode ONLY: result/event to Muse
//	POST /queue/claim         Muse ONLY, direction=to_muse ONLY
//	POST /queue/ack           Muse ONLY, messages from to_muse ONLY
//	POST /queue/nack          Muse ONLY, messages from to_muse ONLY
//
// There is deliberately NO queue list, NO metrics and no other
// administration route over HTTP. Muse can neither read nor
// manipulate to_opencode, and OpenCode cannot submit tasks or claim anything.
// No route executes shell commands or accesses the host file system;
// OpenCode is addressed only via its HTTP API at 127.0.0.1:4096.
type Server struct {
	cfg       *Config
	queue     *Queue
	verifiers map[Role]*Verifier
	client    *OpenCodeClient // nil = no forwarding, queue only
	log       *slog.Logger
	limiter   *rateLimiter

	deliverMu  sync.Mutex
	requests   atomic.Int64
	rejected   atomic.Int64
	enqueued   atomic.Int64
	delivered  atomic.Int64
	deadLetter atomic.Int64
}

func NewServer(cfg *Config, q *Queue, client *OpenCodeClient, log *slog.Logger) *Server {
	return NewServerWithNonceStore(cfg, q, client, log, nil)
}

// NewServerWithNonceStore: both roles share the nonce file,
// entries are separated by a per-role hash. With a store, replay
// protection survives a restart; without one, only the process lifetime.
func NewServerWithNonceStore(cfg *Config, q *Queue, client *OpenCodeClient, log *slog.Logger, store *NonceStore) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		cfg:   cfg,
		queue: q,
		verifiers: map[Role]*Verifier{
			RoleMuse:     NewVerifierWithStore(RoleMuse, cfg.MuseSecret, cfg.ReplayWindow, store),
			RoleOpenCode: NewVerifierWithStore(RoleOpenCode, cfg.OpenCodeSecret, cfg.ReplayWindow, store),
		},
		client:  client,
		log:     log,
		limiter: newRateLimiter(cfg.RatePerMinute),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("POST /webhook/muse", s.auth(RoleMuse, s.handleMuseWebhook))
	mux.HandleFunc("POST /webhook/opencode", s.auth(RoleOpenCode, s.handleOpenCodeWebhook))
	mux.HandleFunc("POST /queue/claim", s.auth(RoleMuse, s.handleQueueClaim))
	mux.HandleFunc("POST /queue/ack", s.auth(RoleMuse, s.handleQueueAck))
	mux.HandleFunc("POST /queue/nack", s.auth(RoleMuse, s.handleQueueNack))
	// /queue (list) and /metrics deliberately do not exist (404).
	return s.middleware(mux)
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if !s.limiter.allow(clientIP(r)) {
			s.rejected.Add(1)
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many requests"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// auth reads the body (bounded), checks the HMAC signature of the required
// role (method+target signed too) and passes the body on. A
// valid signature of the other role yields 403 (recognised, but forbidden),
// everything else 401. Query parameters are forbidden on all protected routes,
// so nothing can be bypassed via alternative parameters.
type authedHandler func(w http.ResponseWriter, r *http.Request, body []byte)

func (s *Server) auth(role Role, next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			s.rejected.Add(1)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "query parameters not allowed"})
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" && !strings.HasPrefix(ct, "application/json;") {
			s.rejected.Add(1)
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "Content-Type must be application/json"})
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
		if err != nil {
			s.rejected.Add(1)
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body too large"})
			return
		}
		ts, nonce, sig := r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderNonce), r.Header.Get(HeaderSignature)
		target := r.URL.RequestURI()
		// Bearer path (Muse only): Authorization present => bearer auth
		// exclusively, never fall back to HMAC (no downgrade,
		// no mixed auth). A valid Muse token on an OpenCode route
		// = 403, everything else 401. Replay protection via timestamp+nonce
		// (consumed persistently as with HMAC), X-Signature forbidden.
		if authVals := r.Header.Values("Authorization"); len(authVals) > 0 {
			if len(authVals) != 1 || sig != "" || CheckBearerToken(s.cfg.MuseBearerToken, authVals[0]) != nil {
				s.rejected.Add(1)
				s.log.Warn("bearer token rejected", "path", r.URL.Path, "ip", clientIP(r))
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication failed"})
				return
			}
			if role != RoleMuse {
				s.rejected.Add(1)
				s.log.Warn("wrong role rejected", "path", r.URL.Path, "ip", clientIP(r), "role", string(RoleMuse))
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "role may not use this route"})
				return
			}
			if err := s.verifiers[RoleMuse].ConsumeNonceOnly(ts, nonce); err != nil {
				s.rejected.Add(1)
				s.log.Warn("bearer token rejected", "path", r.URL.Path, "ip", clientIP(r), "err", err.Error())
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication failed"})
				return
			}
			next(w, r, raw)
			return
		}
		if err := s.verifiers[role].VerifyRequest(r.Method, target, ts, nonce, sig, raw); err != nil {
			s.rejected.Add(1)
			// Valid signature of the wrong role? Then 403 instead of 401,
			// without consuming its nonce (Check instead of Verify).
			for other, v := range s.verifiers {
				if other != role && v.Check(r.Method, target, ts, nonce, sig, raw) == nil {
					s.log.Warn("wrong role rejected", "path", r.URL.Path, "ip", clientIP(r), "role", string(other))
					writeJSON(w, http.StatusForbidden, map[string]any{"error": "role may not use this route"})
					return
				}
			}
			s.log.Warn("auth rejected", "path", r.URL.Path, "ip", clientIP(r), "err", err.Error())
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication failed"})
			return
		}
		next(w, r, raw)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		raw = []byte(`{"error":"internal error"}`)
		code = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(raw)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "muse-opencode-bridge"})
}

var (
	kindPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	sessionPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	idemPattern    = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,200}$`)
)

// payload is the only allowed shape of both webhooks. Unknown fields
// are rejected (no smuggling of direction/tools/model/agent or similar);
// the worker reads only prompt/session_id anyway.
type payload struct {
	Kind      string `json:"kind"`
	Prompt    string `json:"prompt"`
	Text      string `json:"text"`
	SessionID string `json:"session_id"`
	// ReplyTo (only /webhook/muse): ID of the claimed to_muse task
	// whose orchestrator session this reply continues.
	ReplyTo string `json:"reply_to"`
	// ReplyResume controls only the reply to a to_muse task
	// (default true). false delivers the Muse reply as a synthetic
	// message without starting the session (e.g. the transport session
	// of the synchronous muse_run tool).
	ReplyResume    *bool  `json:"reply_resume,omitempty"`
	IdempotencyKey string `json:"idempotency_key"`
}

func decodeStrict(body []byte, v any) error {
	if len(body) == 0 {
		return errors.New("empty body")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("body is not a valid JSON object with allowed fields")
	}
	// The second decode must yield io.EOF: dec.More() is unreliable outside
	// arrays/objects, so two consecutive
	// JSON objects (or other trailing data) are reliably rejected.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("only one JSON object allowed")
	}
	return nil
}

func parsePayload(body []byte) (*payload, error) {
	var p payload
	if err := decodeStrict(body, &p); err != nil {
		return nil, err
	}
	if p.Kind != "" && !kindPattern.MatchString(p.Kind) {
		return nil, errors.New("kind invalid (a-z, 0-9, -, _, max 64)")
	}
	if p.SessionID != "" && !sessionPattern.MatchString(p.SessionID) {
		return nil, errors.New("session_id invalid")
	}
	if p.ReplyTo != "" && !sessionPattern.MatchString(p.ReplyTo) {
		return nil, errors.New("reply_to invalid")
	}
	if p.IdempotencyKey != "" && !idemPattern.MatchString(p.IdempotencyKey) {
		return nil, errors.New("idempotency_key invalid (max 200, A-Za-z0-9._:-)")
	}
	if len(p.Prompt) > 100000 || len(p.Text) > 100000 {
		return nil, errors.New("prompt/text too long")
	}
	return &p, nil
}

// handleMuseWebhook: Muse -> OpenCode. The message is first queued
// persistently (202), and the worker delivers it. With BRIDGE_OPENCODE_WAIT=1 it is
// delivered synchronously and the OpenCode reply returned directly;
// on error the message stays in the queue (no loss).
func (s *Server) handleMuseWebhook(w http.ResponseWriter, r *http.Request, body []byte) {
	p, err := parsePayload(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	kind := p.Kind
	if kind == "" {
		kind = "prompt"
	}
	if kind != "prompt" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "kind must be prompt"})
		return
	}
	if p.ReplyResume != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "reply_resume is only allowed for OpenCode tasks"})
		return
	}
	if strings.TrimSpace(p.Prompt) == "" || p.Text != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "prompt is missing or text is not allowed"})
		return
	}
	// Session routing:
	// - Without session_id: a new independent task; the worker creates
	//   deterministically its own session (never shared).
	// - With session_id: continue an existing session, but only if
	//   it is known to the bridge (delivered itself or reported by an
	//   orchestrator session); no foreign/guessed IDs.
	// - With reply_to: a reply to a claimed to_muse task.
	//   session_id must be exactly the orchestrator session of that task;
	//   the idempotency key is derived from reply_to, so
	//   the same reply is never enqueued/executed twice.
	idemKey := p.IdempotencyKey
	var item *Item
	var dup bool
	if p.ReplyTo != "" {
		// Atomic in the queue: status/session check,
		// duplicate detection and enqueue under one lock, so a
		// parallel ack/lease expiry cannot change anything in between.
		// The idempotency key is derived from reply_to.
		item, dup, err = s.queue.AddReply(p.ReplyTo, p.SessionID, kind, json.RawMessage(body))
		if err != nil {
			switch {
			case errors.Is(err, ErrReplyForbidden):
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "reply_to does not belong to an OpenCode task or session_id does not match"})
			case errors.Is(err, ErrReplyConflict):
				writeJSON(w, http.StatusConflict, map[string]any{"error": "reply_to task is not claimed"})
			default:
				s.queueError(w, err)
			}
			return
		}
	} else {
		if p.SessionID != "" && !s.queue.HasKnownSession(p.SessionID) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "session_id does not belong to any bridge task"})
			return
		}
		item, dup, err = s.queue.Add(DirToOpenCode, kind, json.RawMessage(body), idemKey)
		if err != nil {
			s.queueError(w, err)
			return
		}
	}
	if !dup {
		s.enqueued.Add(1)
	}
	resp := map[string]any{"queued": item.ID, "direction": DirToOpenCode, "duplicate": dup}
	if s.cfg.OpenCodeWait && s.client != nil && !dup {
		if err := s.deliver(r.Context(), item); err != nil {
			if IsDeliveryUnknown(err) {
				resp["opencode_error"] = "delivery outcome unknown"
				resp["note"] = "no automatic retry, manual clarification needed (status unknown)"
			} else {
				resp["opencode_error"] = "delivery failed"
				resp["note"] = "stays in the queue, the worker will retry"
			}
		} else {
			done, _ := s.queue.Get(item.ID)
			resp["delivered"] = true
			resp["session_id"] = done.SessionID
		}
	}
	writeJSON(w, http.StatusAccepted, resp)
}

// handleOpenCodeWebhook: OpenCode -> Muse. Lands in the queue; Muse fetches
// via /queue/claim and confirms via /queue/ack.
func (s *Server) handleOpenCodeWebhook(w http.ResponseWriter, r *http.Request, body []byte) {
	p, err := parsePayload(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	kind := p.Kind
	if kind == "" {
		kind = "event"
	}
	// Externally only event/result; opencode_result is reserved for the internal
	// result feedback of the bridge and cannot be forged.
	if kind != "event" && kind != "result" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "kind must be event or result"})
		return
	}
	if strings.TrimSpace(p.Text) == "" || p.Prompt != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "text is missing or prompt is not allowed"})
		return
	}
	if p.ReplyTo != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "reply_to is only allowed for Muse replies"})
		return
	}
	if p.ReplyResume != nil && kind != "result" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "reply_resume is only allowed for kind=result"})
		return
	}
	// kind=result is an orchestrator task to Muse: the
	// reply must go into the original session, so
	// a valid session_id is mandatory. kind=event stays allowed without a
	// session (pure event, not answerable).
	// parsePayload has already checked the format; here it is missing.
	if kind == "result" && p.SessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "session_id is required for kind=result"})
		return
	}
	// session_id is the orchestrator session: it is persisted in the item,
	// given to Muse via claim, and used by Muse via
	// reply_to + session_id for the reply.
	item, dup, err := s.queue.Add(DirToMuse, kind, json.RawMessage(body), p.IdempotencyKey)
	if err != nil {
		s.queueError(w, err)
		return
	}
	if !dup {
		s.enqueued.Add(1)
	}
	s.log.Info("OpenCode -> Muse", "id", item.ID, "kind", kind, "duplicate", dup)
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": item.ID, "direction": DirToMuse, "duplicate": dup})
}

func (s *Server) queueError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrQueueFull) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
		return
	}
	s.log.Error("queue error", "err", err.Error())
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "queue error"})
}

type claimRequest struct {
	Direction    string `json:"direction"`
	LeaseSeconds int    `json:"lease_seconds"`
}

func (s *Server) handleQueueClaim(w http.ResponseWriter, r *http.Request, body []byte) {
	var req claimRequest
	if err := decodeStrict(body, &req); err != nil || req.Direction == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"direction":"to_muse"} expected`})
		return
	}
	// Muse may claim to_muse exclusively. to_opencode is 403,
	// everything else 400; both without queue access.
	if req.Direction == DirToOpenCode {
		s.rejected.Add(1)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Muse may not read to_opencode"})
		return
	}
	if req.Direction != DirToMuse {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "direction must be to_muse"})
		return
	}
	lease := time.Duration(req.LeaseSeconds) * time.Second
	if lease < 0 || lease > time.Hour {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "lease_seconds 0..3600"})
		return
	}
	item, err := s.queue.Claim(DirToMuse, lease)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "claim failed"})
		return
	}
	if item == nil {
		writeJSON(w, http.StatusOK, map[string]any{"item": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": item})
}

type idRequest struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

func (s *Server) handleQueueAck(w http.ResponseWriter, r *http.Request, body []byte) {
	var req idRequest
	if err := decodeStrict(body, &req); err != nil || req.ID == "" || req.Error != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"id":"..."} expected`})
		return
	}
	// to_muse only; a to_opencode ID yields 403 and stays unchanged.
	if err := s.queue.AckDirection(req.ID, DirToMuse); err != nil {
		if errors.Is(err, ErrForbidden) {
			s.rejected.Add(1)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "Muse may only confirm to_muse"})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "message not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func sanitizeErrorText(v string) string {
	v = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, v)
	if len(v) > 500 {
		v = v[:500]
	}
	return v
}

func (s *Server) handleQueueNack(w http.ResponseWriter, r *http.Request, body []byte) {
	var req idRequest
	if err := decodeStrict(body, &req); err != nil || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"id":"...","error":"..."} expected`})
		return
	}
	dead, err := s.queue.NackDirection(req.ID, DirToMuse, sanitizeErrorText(req.Error), s.cfg.MaxAttempts)
	if errors.Is(err, ErrForbidden) {
		s.rejected.Add(1)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Muse may only return to_muse"})
		return
	}
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "message not found"})
		return
	}
	if err != nil && !dead {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "message already done"})
		return
	}
	if dead {
		s.deadLetter.Add(1)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dead": dead})
}

// deliver delivers a to_opencode message to OpenCode.
//
// Crash-safe order against double execution: first,
// sending is written persistently and fsync-secured (MarkSending),
// only then does the non-idempotent prompt POST happen. Success becomes
// delivered, an unclear outcome unknown. If delivered/unknown cannot be stored because of
// a persistence error, sending stays in the
// log; recovery in NewQueue turns it permanently into unknown at restart.
// The protection thus does not depend on RAM state.
func (s *Server) deliver(ctx context.Context, item *Item) error {
	s.deliverMu.Lock()
	defer s.deliverMu.Unlock()
	cur, err := s.queue.Get(item.ID)
	if err != nil {
		return err
	}
	switch cur.Status {
	case StatusUnknown, StatusSending:
		// sending from an earlier attempt/process: the outcome can
		// no longer be determined reliably; never send again.
		return ErrDeliveryUnknown
	case StatusDelivered, StatusDone:
		return nil
	case StatusDead:
		return ErrAlreadyDone
	}
	if s.client == nil {
		return errors.New("no OpenCode configured (OPENCODE_URL empty)")
	}
	var p payload
	if err := json.Unmarshal(item.Payload, &p); err != nil {
		// Poison message clearly not sent: count the attempt
		// or dead-letter it, instead of claiming it forever.
		_, _ = s.queue.Nack(item.ID, "payload invalid", s.cfg.MaxAttempts)
		return err
	}
	if err := s.queue.MarkSending(item.ID); err != nil {
		// No fsync-secured sending -> never POST.
		return err
	}
	var res *PromptResult
	replyResume := item.ReplyResume == nil || *item.ReplyResume
	if p.ReplyTo != "" {
		res, err = s.client.SyntheticReply(ctx, p.Prompt, p.SessionID, item.ID, p.ReplyTo, replyResume)
	} else {
		res, err = s.client.Prompt(ctx, p.Prompt, p.SessionID, item.ID, item.CreatedAt)
	}
	if err != nil {
		if IsDeliveryUnknown(err) {
			if merr := s.queue.MarkUnknown(item.ID, "delivery outcome unknown, manual clarification"); merr != nil {
				s.log.Error("unknown status could not be persisted, sending stays as recovery protection", "id", item.ID, "err", merr.Error())
			}
			return err
		}
		// Clearly not processed (dial error/4xx): from sending
		// back to pending or dead-letter. If persisting that also
		// fails, sending stays and recovery
		// makes it unknown instead of sending again.
		if _, nerr := s.queue.Nack(item.ID, "delivery failed", s.cfg.MaxAttempts); nerr != nil {
			s.log.Error("nack after a clear delivery error could not be persisted, sending stays as recovery protection", "id", item.ID, "err", nerr.Error())
			return &DeliveryUnknownError{Cause: nerr}
		}
		return err
	}
	if err := s.queue.MarkDelivered(item.ID, res.SessionID); err != nil {
		// The prompt was executed, delivered not persisted:
		// sending stays in the log, recovery makes it unknown, no retry.
		return &DeliveryUnknownError{Cause: err}
	}
	s.delivered.Add(1)
	s.log.Info("Muse -> OpenCode delivered", "id", item.ID, "session", res.SessionID)
	if p.ReplyTo != "" && !replyResume {
		// Synchronous tool reply in a transport session: no
		// agent turn, no result feedback to Muse.
		return nil
	}
	// Reply as an event back into the Muse queue, so Muse can fetch the
	// result without waiting synchronously.
	feedbackMap := map[string]any{
		"kind":        "opencode_result",
		"in_reply_to": item.ID,
		"session_id":  res.SessionID,
		"result":      res.Result,
	}
	if p.ReplyTo != "" {
		feedbackMap["reply_to"] = p.ReplyTo
	}
	feedback, _ := json.Marshal(feedbackMap)
	if _, _, err := s.queue.Add(DirToMuse, "opencode_result", feedback, "result:"+item.ID); err != nil {
		s.log.Warn("result feedback could not be queued", "err", err.Error())
	}
	return nil
}

// RunWorker delivers to_opencode messages in the background, with
// claim lease, retry via nack and dead-letter after MaxAttempts.
// Runs until ctx is cancelled.
func (s *Server) RunWorker(ctx context.Context) {
	if s.client == nil {
		s.log.Info("worker off: OPENCODE_URL empty, bridge works as a queue only")
		return
	}
	ticker := time.NewTicker(s.cfg.WorkerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.workerTick(ctx)
		}
	}
}

func (s *Server) workerTick(ctx context.Context) {
	for {
		item, err := s.queue.Claim(DirToOpenCode, 5*time.Minute)
		if err != nil || item == nil {
			return
		}
		if item.Kind != "prompt" {
			// Do not send unknown kinds to OpenCode; mark them as done,
			// so they do not block the queue.
			_ = s.queue.Ack(item.ID)
			continue
		}
		if err := s.deliver(ctx, item); err != nil {
			if IsDeliveryUnknown(err) {
				s.log.Error("delivery outcome unknown, no retry, manual clarification", "id", item.ID)
				return
			}
			s.log.Warn("delivery failed", "id", item.ID, "attempts", item.Attempts+1, "err", err.Error())
			// deliver() has already persisted the state change
			// (pending/dead when clear, unknown/sending when unclear);
			// no second nack here, otherwise a double attempt count.
			if cur, gerr := s.queue.Get(item.ID); gerr == nil && cur.Status == StatusDead {
				s.deadLetter.Add(1)
				s.log.Error("message dead-lettered", "id", item.ID)
			}
			// Backoff against a hot loop with a dead OpenCode: one tick per
			// failed message is enough.
			return
		}
	}
}

// rateLimiter: a simple fixed window per IP.
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*windowCount
	now    func() time.Time
}

type windowCount struct {
	start time.Time
	count int
}

func newRateLimiter(perMinute int) *rateLimiter {
	return &rateLimiter{
		limit:  perMinute,
		window: time.Minute,
		hits:   make(map[string]*windowCount),
		now:    time.Now,
	}
}

func (rl *rateLimiter) allow(ip string) bool {
	if rl.limit <= 0 {
		return true
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := rl.now()
	wc := rl.hits[ip]
	if wc == nil || now.Sub(wc.start) >= rl.window {
		rl.hits[ip] = &windowCount{start: now, count: 1}
		// Clean up old entries occasionally.
		if len(rl.hits) > 1024 {
			for k, v := range rl.hits {
				if now.Sub(v.start) >= rl.window {
					delete(rl.hits, k)
				}
			}
		}
		return true
	}
	wc.count++
	return wc.count <= rl.limit
}
