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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Server ist die HTTP-Schicht der Bridge.
//
// Endpunkte (alle ausser /health HMAC-signiert, siehe auth.go):
//
//	GET  /health              Lebenszeichen, keine Details
//	POST /webhook/orb         Orb -> OpenCode: {"prompt":"...","session_id":"?","kind":"prompt"}
//	POST /webhook/opencode    OpenCode -> Orb: {"kind":"event","text":"..."}
//	GET  /queue?direction=to_orb&status=pending&limit=50
//	POST /queue/claim         {"direction":"to_orb","lease_seconds":120}
//	POST /queue/ack           {"id":"..."}
//	POST /queue/nack          {"id":"...","error":"..."}
//	GET  /metrics             Zaehler + Queue-Stand (signiert)
type Server struct {
	cfg      *Config
	queue    *Queue
	verifier *Verifier
	client   *OpenCodeClient // nil = kein Forwarding, nur Queue
	log      *slog.Logger
	limiter  *rateLimiter

	requests   atomic.Int64
	rejected   atomic.Int64
	enqueued   atomic.Int64
	delivered  atomic.Int64
	deadLetter atomic.Int64
}

func NewServer(cfg *Config, q *Queue, client *OpenCodeClient, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		cfg:      cfg,
		queue:    q,
		verifier: NewVerifier(cfg.HMACSecret, cfg.ReplayWindow),
		client:   client,
		log:      log,
		limiter:  newRateLimiter(cfg.RatePerMinute),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("POST /webhook/orb", s.auth(s.handleOrbWebhook))
	mux.HandleFunc("POST /webhook/opencode", s.auth(s.handleOpenCodeWebhook))
	mux.HandleFunc("GET /queue", s.auth(s.handleQueueList))
	mux.HandleFunc("POST /queue/claim", s.auth(s.handleQueueClaim))
	mux.HandleFunc("POST /queue/ack", s.auth(s.handleQueueAck))
	mux.HandleFunc("POST /queue/nack", s.auth(s.handleQueueNack))
	mux.HandleFunc("GET /metrics", s.auth(s.handleMetrics))
	return s.middleware(mux)
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path != "/health" && !s.limiter.allow(clientIP(r)) {
			s.rejected.Add(1)
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "zu viele Requests"})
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

// auth liest den Body (begrenzt), prueft die HMAC-Signatur und reicht den
// Body an den Handler weiter. GET-Requests signieren den leeren Body.
type authedHandler func(w http.ResponseWriter, r *http.Request, body []byte)

func (s *Server) auth(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Method != http.MethodGet {
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
			if err != nil {
				s.rejected.Add(1)
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "Body zu gross"})
				return
			}
			body = raw
		}
		err := s.verifier.Verify(r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderNonce), r.Header.Get(HeaderSignature), body)
		if err != nil {
			s.rejected.Add(1)
			s.log.Warn("auth abgelehnt", "path", r.URL.Path, "ip", clientIP(r), "err", err.Error())
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": err.Error()})
			return
		}
		next(w, r, body)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		raw = []byte(`{"error":"interner Fehler"}`)
		code = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(raw)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "orb-opencode-bridge"})
}

var kindPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// payload ist die gemeinsame Form beider Webhooks. Unbekannte Felder
// bleiben im gespeicherten Payload erhalten (Roh-JSON wird abgelegt).
type payload struct {
	Kind           string `json:"kind"`
	Prompt         string `json:"prompt"`
	Text           string `json:"text"`
	SessionID      string `json:"session_id"`
	IdempotencyKey string `json:"idempotency_key"`
}

func parsePayload(body []byte) (*payload, error) {
	if len(body) == 0 {
		return nil, errors.New("leerer Body")
	}
	var p payload
	dec := json.NewDecoder(strings.NewReader(string(body)))
	if err := dec.Decode(&p); err != nil {
		return nil, errors.New("Body ist kein gueltiges JSON-Objekt")
	}
	// Muss ein Objekt sein, kein Array/Skalar.
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, errors.New("Body muss ein JSON-Objekt sein")
	}
	if p.Kind != "" && !kindPattern.MatchString(p.Kind) {
		return nil, errors.New("kind ungueltig (a-z, 0-9, -, _, max 64)")
	}
	if len(p.IdempotencyKey) > 200 {
		return nil, errors.New("idempotency_key zu lang")
	}
	return &p, nil
}

// handleOrbWebhook: Orb -> OpenCode. Nachricht wird zuerst persistent
// gequeued (202), der Worker stellt zu. Mit BRIDGE_OPENCODE_WAIT=1 wird
// synchron zugestellt und die OpenCode-Antwort direkt zurueckgegeben;
// bei Fehler bleibt die Nachricht in der Queue (kein Verlust).
func (s *Server) handleOrbWebhook(w http.ResponseWriter, r *http.Request, body []byte) {
	p, err := parsePayload(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	kind := p.Kind
	if kind == "" {
		kind = "prompt"
	}
	if kind == "prompt" && strings.TrimSpace(p.Prompt) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "prompt fehlt"})
		return
	}
	item, dup, err := s.queue.Add(DirToOpenCode, kind, json.RawMessage(body), p.IdempotencyKey)
	if err != nil {
		s.queueError(w, err)
		return
	}
	if !dup {
		s.enqueued.Add(1)
	}
	resp := map[string]any{"queued": item.ID, "direction": DirToOpenCode, "duplicate": dup}
	if s.cfg.OpenCodeWait && s.client != nil && kind == "prompt" && !dup {
		if err := s.deliver(r.Context(), item); err != nil {
			resp["opencode_error"] = err.Error()
			resp["note"] = "bleibt in der Queue, Worker versucht es erneut"
		} else {
			done, _ := s.queue.Get(item.ID)
			resp["delivered"] = true
			resp["session_id"] = done.SessionID
		}
	}
	writeJSON(w, http.StatusAccepted, resp)
}

// handleOpenCodeWebhook: OpenCode -> Orb. Landet in der Queue, Orb holt
// per /queue/claim ab und bestaetigt per /queue/ack.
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
	item, dup, err := s.queue.Add(DirToOrb, kind, json.RawMessage(body), p.IdempotencyKey)
	if err != nil {
		s.queueError(w, err)
		return
	}
	if !dup {
		s.enqueued.Add(1)
	}
	s.log.Info("OpenCode -> Orb", "id", item.ID, "kind", kind, "duplicate", dup)
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": item.ID, "direction": DirToOrb, "duplicate": dup})
}

func (s *Server) queueError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrQueueFull) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
		return
	}
	s.log.Error("Queue-Fehler", "err", err.Error())
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Queue-Fehler"})
}

func (s *Server) handleQueueList(w http.ResponseWriter, r *http.Request, _ []byte) {
	q := r.URL.Query()
	direction := q.Get("direction")
	if direction != "" && direction != DirToOrb && direction != DirToOpenCode {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "direction muss to_orb oder to_opencode sein"})
		return
	}
	limit := 50
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "limit 1..500"})
			return
		}
		limit = n
	}
	items := s.queue.List(direction, q.Get("status"), limit)
	if items == nil {
		items = []*Item{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type claimRequest struct {
	Direction    string `json:"direction"`
	LeaseSeconds int    `json:"lease_seconds"`
}

func (s *Server) handleQueueClaim(w http.ResponseWriter, r *http.Request, body []byte) {
	var req claimRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Direction == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"direction":"to_orb"} erwartet`})
		return
	}
	lease := time.Duration(req.LeaseSeconds) * time.Second
	if lease < 0 || lease > time.Hour {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "lease_seconds 0..3600"})
		return
	}
	item, err := s.queue.Claim(req.Direction, lease)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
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
	if err := json.Unmarshal(body, &req); err != nil || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"id":"..."} erwartet`})
		return
	}
	if err := s.queue.Ack(req.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleQueueNack(w http.ResponseWriter, r *http.Request, body []byte) {
	var req idRequest
	if err := json.Unmarshal(body, &req); err != nil || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"id":"...","error":"..."} erwartet`})
		return
	}
	dead, err := s.queue.Nack(req.ID, req.Error, s.cfg.MaxAttempts)
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	if err != nil && !dead {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	if dead {
		s.deadLetter.Add(1)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dead": dead})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request, _ []byte) {
	writeJSON(w, http.StatusOK, map[string]any{
		"requests":    s.requests.Load(),
		"rejected":    s.rejected.Load(),
		"enqueued":    s.enqueued.Load(),
		"delivered":   s.delivered.Load(),
		"dead_letter": s.deadLetter.Load(),
		"queue":       s.queue.Counts(),
		"nonces":      s.verifier.NonceCount(),
	})
}

// deliver stellt eine to_opencode-Nachricht an OpenCode zu.
func (s *Server) deliver(ctx context.Context, item *Item) error {
	if s.client == nil {
		return errors.New("kein OpenCode konfiguriert (OPENCODE_URL leer)")
	}
	var p payload
	if err := json.Unmarshal(item.Payload, &p); err != nil {
		return err
	}
	res, err := s.client.Prompt(ctx, p.Prompt, p.SessionID)
	if err != nil {
		return err
	}
	if err := s.queue.MarkDelivered(item.ID, res.SessionID); err != nil {
		return err
	}
	s.delivered.Add(1)
	s.log.Info("Orb -> OpenCode zugestellt", "id", item.ID, "session", res.SessionID)
	// Antwort als Ereignis zurueck in die Orb-Queue, damit Orb das
	// Ergebnis abholen kann, ohne synchron zu warten.
	feedback, _ := json.Marshal(map[string]any{
		"kind":        "opencode_result",
		"in_reply_to": item.ID,
		"session_id":  res.SessionID,
		"result":      res.Result,
	})
	if _, _, err := s.queue.Add(DirToOrb, "opencode_result", feedback, "result:"+item.ID); err != nil {
		s.log.Warn("Ergebnis-Feedback konnte nicht gequeued werden", "err", err.Error())
	}
	return nil
}

// RunWorker stellt to_opencode-Nachrichten im Hintergrund zu, mit
// Claim-Lease, Retry ueber Nack und Dead-Letter nach MaxAttempts.
// Laeuft bis ctx abgebrochen wird.
func (s *Server) RunWorker(ctx context.Context) {
	if s.client == nil {
		s.log.Info("Worker aus: OPENCODE_URL leer, Bridge arbeitet nur als Queue")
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
			// Unbekannte Arten nicht an OpenCode schicken; als erledigt
			// markieren, damit sie die Queue nicht blockieren.
			_ = s.queue.Ack(item.ID)
			continue
		}
		if err := s.deliver(ctx, item); err != nil {
			s.log.Warn("Zustellung fehlgeschlagen", "id", item.ID, "attempts", item.Attempts+1, "err", err.Error())
			dead, _ := s.queue.Nack(item.ID, err.Error(), s.cfg.MaxAttempts)
			if dead {
				s.deadLetter.Add(1)
				s.log.Error("Nachricht dead-lettered", "id", item.ID)
			}
			// Backoff gegen Hot-Loop bei totem OpenCode: ein Tick pro
			// fehlgeschlagener Nachricht reicht.
			return
		}
	}
}

// rateLimiter: einfaches Fixed-Window pro IP.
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
		// Alte Eintraege gelegentlich aufraeumen.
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
