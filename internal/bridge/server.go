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

// Server ist die HTTP-Schicht der Bridge.
//
// Rollenbasierte Berechtigungen (getrennte HMAC-Secrets + Muse-Bearer, siehe auth.go):
//
//	GET  /health              offen, keine Details
//	POST /webhook/orb         NUR Muse: Aufgabe an OpenCode
//	POST /webhook/opencode    NUR OpenCode: Ergebnis/Ereignis an Muse
//	POST /queue/claim         NUR Muse, NUR direction=to_orb
//	POST /queue/ack           NUR Muse, NUR Nachrichten aus to_orb
//	POST /queue/nack          NUR Muse, NUR Nachrichten aus to_orb
//
// Es gibt bewusst KEINE Queue-Liste, KEINE Metrics und keine sonstige
// Verwaltungsroute ueber HTTP. Muse kann to_opencode weder lesen noch
// manipulieren, OpenCode kann keine Aufgaben einreichen und nichts claimen.
// Keine Route fuehrt Shell-Befehle aus oder greift auf das Host-Dateisystem
// zu; OpenCode wird nur ueber dessen HTTP-API auf 127.0.0.1:4096 angesprochen.
type Server struct {
	cfg       *Config
	queue     *Queue
	verifiers map[Role]*Verifier
	client    *OpenCodeClient // nil = kein Forwarding, nur Queue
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

// NewServerWithNonceStore: beide Rollen teilen sich die Nonce-Datei,
// Eintraege sind per Rolle gehasht getrennt. Mit Store ueberlebt der
// Replay-Schutz einen Neustart; ohne nur die Prozesslaufzeit.
func NewServerWithNonceStore(cfg *Config, q *Queue, client *OpenCodeClient, log *slog.Logger, store *NonceStore) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		cfg:   cfg,
		queue: q,
		verifiers: map[Role]*Verifier{
			RoleClaude:   NewVerifierWithStore(RoleClaude, cfg.ClaudeSecret, cfg.ReplayWindow, store),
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
	mux.HandleFunc("POST /webhook/orb", s.auth(RoleClaude, s.handleOrbWebhook))
	mux.HandleFunc("POST /webhook/opencode", s.auth(RoleOpenCode, s.handleOpenCodeWebhook))
	mux.HandleFunc("POST /queue/claim", s.auth(RoleClaude, s.handleQueueClaim))
	mux.HandleFunc("POST /queue/ack", s.auth(RoleClaude, s.handleQueueAck))
	mux.HandleFunc("POST /queue/nack", s.auth(RoleClaude, s.handleQueueNack))
	// /queue (Liste) und /metrics existieren absichtlich nicht (404).
	return s.middleware(mux)
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if !s.limiter.allow(clientIP(r)) {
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

// auth liest den Body (begrenzt), prueft die HMAC-Signatur der geforderten
// Rolle (Methode+Ziel mit-signiert) und reicht den Body weiter. Eine
// gueltige Signatur der anderen Rolle ergibt 403 (erkannt, aber verboten),
// alles andere 401. Query-Parameter sind auf allen geschuetzten Routen
// verboten, damit nichts ueber alternative Parameter umgangen wird.
type authedHandler func(w http.ResponseWriter, r *http.Request, body []byte)

func (s *Server) auth(role Role, next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			s.rejected.Add(1)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Query-Parameter nicht erlaubt"})
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" && !strings.HasPrefix(ct, "application/json;") {
			s.rejected.Add(1)
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "Content-Type muss application/json sein"})
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
		if err != nil {
			s.rejected.Add(1)
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "Body zu gross"})
			return
		}
		ts, nonce, sig := r.Header.Get(HeaderTimestamp), r.Header.Get(HeaderNonce), r.Header.Get(HeaderSignature)
		target := r.URL.RequestURI()
		// Bearer-Pfad (nur Muse): Authorization vorhanden => ausschliesslich
		// Bearer pruefen, niemals auf HMAC zurueckfallen (kein Downgrade,
		// keine gemischte Auth). Gueltiges Muse-Token auf OpenCode-Route
		// = 403, alles andere 401. Replay-Schutz via Timestamp+Nonce
		// (persistent verbraucht wie bei HMAC), X-Signature verboten.
		if authVals := r.Header.Values("Authorization"); len(authVals) > 0 {
			if len(authVals) != 1 || sig != "" || CheckBearerToken(s.cfg.MuseBearerToken, authVals[0]) != nil {
				s.rejected.Add(1)
				s.log.Warn("bearer auth abgelehnt", "path", r.URL.Path, "ip", clientIP(r))
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "Authentifizierung fehlgeschlagen"})
				return
			}
			if role != RoleClaude {
				s.rejected.Add(1)
				s.log.Warn("falsche Rolle abgelehnt", "path", r.URL.Path, "ip", clientIP(r), "rolle", string(RoleClaude))
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "Rolle darf diese Route nicht verwenden"})
				return
			}
			if err := s.verifiers[RoleClaude].ConsumeNonceOnly(ts, nonce); err != nil {
				s.rejected.Add(1)
				s.log.Warn("bearer replay abgelehnt", "path", r.URL.Path, "ip", clientIP(r), "err", err.Error())
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "Authentifizierung fehlgeschlagen"})
				return
			}
			next(w, r, raw)
			return
		}
		if err := s.verifiers[role].VerifyRequest(r.Method, target, ts, nonce, sig, raw); err != nil {
			s.rejected.Add(1)
			// Gueltige Signatur der falschen Rolle? Dann 403 statt 401,
			// ohne deren Nonce zu verbrauchen (Check statt Verify).
			for other, v := range s.verifiers {
				if other != role && v.Check(r.Method, target, ts, nonce, sig, raw) == nil {
					s.log.Warn("falsche Rolle abgelehnt", "path", r.URL.Path, "ip", clientIP(r), "rolle", string(other))
					writeJSON(w, http.StatusForbidden, map[string]any{"error": "Rolle darf diese Route nicht verwenden"})
					return
				}
			}
			s.log.Warn("auth abgelehnt", "path", r.URL.Path, "ip", clientIP(r), "err", err.Error())
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "Authentifizierung fehlgeschlagen"})
			return
		}
		next(w, r, raw)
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

var (
	kindPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	sessionPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	idemPattern    = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,200}$`)
)

// payload ist die einzige erlaubte Form beider Webhooks. Unbekannte Felder
// werden abgelehnt (kein Einschmuggeln von direction/tools/model/agent o.ae.);
// der Worker liest ohnehin nur prompt/session_id.
type payload struct {
	Kind      string `json:"kind"`
	Prompt    string `json:"prompt"`
	Text      string `json:"text"`
	SessionID string `json:"session_id"`
	// ReplyTo (nur /webhook/orb): ID des geclaimten to_orb-Auftrags,
	// dessen Orchestrator-Session diese Antwort fortsetzt.
	ReplyTo        string `json:"reply_to"`
	IdempotencyKey string `json:"idempotency_key"`
}

func decodeStrict(body []byte, v any) error {
	if len(body) == 0 {
		return errors.New("leerer Body")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("Body ist kein gueltiges JSON-Objekt mit erlaubten Feldern")
	}
	// Zweiter Decode muss io.EOF liefern: dec.More() ist ausserhalb von
	// Array/Objekt nicht zuverlaessig, so werden zwei aufeinanderfolgende
	// JSON-Objekte (oder sonstige Trailing-Daten) sicher abgelehnt.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("nur ein JSON-Objekt erlaubt")
	}
	return nil
}

func parsePayload(body []byte) (*payload, error) {
	var p payload
	if err := decodeStrict(body, &p); err != nil {
		return nil, err
	}
	if p.Kind != "" && !kindPattern.MatchString(p.Kind) {
		return nil, errors.New("kind ungueltig (a-z, 0-9, -, _, max 64)")
	}
	if p.SessionID != "" && !sessionPattern.MatchString(p.SessionID) {
		return nil, errors.New("session_id ungueltig")
	}
	if p.ReplyTo != "" && !sessionPattern.MatchString(p.ReplyTo) {
		return nil, errors.New("reply_to ungueltig")
	}
	if p.IdempotencyKey != "" && !idemPattern.MatchString(p.IdempotencyKey) {
		return nil, errors.New("idempotency_key ungueltig (max 200, A-Za-z0-9._:-)")
	}
	if len(p.Prompt) > 100000 || len(p.Text) > 100000 {
		return nil, errors.New("prompt/text zu lang")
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
	if kind != "prompt" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "kind muss prompt sein"})
		return
	}
	if strings.TrimSpace(p.Prompt) == "" || p.Text != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "prompt fehlt oder text nicht erlaubt"})
		return
	}
	// Session-Routing:
	// - Ohne session_id: neuer unabhaengiger Auftrag, Worker legt
	//   deterministisch eine eigene Session an (nie geteilt).
	// - Mit session_id: bestehende Session fortsetzen, aber nur wenn
	//   sie der Bridge bekannt ist (selbst zugestellt oder von einer
	//   Orchestrator-Session gemeldet); keine fremden/erratenen IDs.
	// - Mit reply_to: Rueckantwort auf einen geclaimten to_orb-Auftrag.
	//   session_id muss exakt die Orchestrator-Session dieses Auftrags
	//   sein; Idempotenz-Schluessel wird aus reply_to abgeleitet, damit
	//   dieselbe Rueckantwort nie doppelt eingereiht/ausgefuehrt wird.
	idemKey := p.IdempotencyKey
	if p.ReplyTo != "" {
		orig, err := s.queue.Get(p.ReplyTo)
		if err != nil || orig.Direction != DirToOrb || (orig.Kind != "event" && orig.Kind != "result") {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "reply_to gehoert zu keinem OpenCode-Auftrag"})
			return
		}
		origSession := orig.SessionID
		if origSession == "" {
			var op payload
			if json.Unmarshal(orig.Payload, &op) == nil {
				origSession = op.SessionID
			}
		}
		if origSession == "" || p.SessionID != origSession {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "session_id muss die Orchestrator-Session des reply_to-Auftrags sein"})
			return
		}
		// Nur ein bereits geclaimter Auftrag darf regulaer beantwortet
		// werden. pending (inkl. abgelaufener Claim-Lease, Get liefert
		// den effektiven Status) wird abgelehnt: Muse hat den Auftrag
		// noch nicht uebernommen. done ist nur zur sicheren
		// Duplikaterkennung erlaubt, wenn die Rueckantwort bereits
		// existiert; dann liefert Add duplicate=true statt einen
		// zweiten Prompt einzureihen. Alle anderen Zustaende
		// (dead/unknown/sending/delivered) sind nicht beantwortbar.
		switch orig.Status {
		case StatusClaimed:
		case StatusDone:
			exists := false
			for _, it := range s.queue.List(DirToOpenCode, "", 0) {
				if it.ReplyTo == p.ReplyTo {
					exists = true
					break
				}
			}
			if !exists {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "reply_to-Auftrag ist bereits erledigt"})
				return
			}
		default:
			writeJSON(w, http.StatusConflict, map[string]any{"error": "reply_to-Auftrag ist nicht geclaimt"})
			return
		}
		// Idempotenz-Schluessel immer ableiten, nie vom Aufrufer
		// ueberschreiben lassen: sonst koennte dieselbe Rueckantwort
		// mit anderem Schluessel doppelt eingereiht werden.
		idemKey = "reply:" + p.ReplyTo
	} else if p.SessionID != "" && !s.queue.HasKnownSession(p.SessionID) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "session_id gehoert zu keiner Bridge-Aufgabe"})
		return
	}
	item, dup, err := s.queue.Add(DirToOpenCode, kind, json.RawMessage(body), idemKey)
	if err != nil {
		s.queueError(w, err)
		return
	}
	if !dup {
		s.enqueued.Add(1)
	}
	resp := map[string]any{"queued": item.ID, "direction": DirToOpenCode, "duplicate": dup}
	if s.cfg.OpenCodeWait && s.client != nil && !dup {
		if err := s.deliver(r.Context(), item); err != nil {
			if IsDeliveryUnknown(err) {
				resp["opencode_error"] = "Zustellergebnis unbekannt"
				resp["note"] = "kein automatischer Retry, manuelle Klaerung noetig (Status unknown)"
			} else {
				resp["opencode_error"] = "Zustellung fehlgeschlagen"
				resp["note"] = "bleibt in der Queue, Worker versucht es erneut"
			}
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
	// Extern nur event/result; opencode_result ist der internen
	// Ergebnis-Rueckmeldung der Bridge vorbehalten und nicht faelschbar.
	if kind != "event" && kind != "result" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "kind muss event oder result sein"})
		return
	}
	if strings.TrimSpace(p.Text) == "" || p.Prompt != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "text fehlt oder prompt nicht erlaubt"})
		return
	}
	if p.ReplyTo != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "reply_to ist nur fuer Muse-Rueckantworten erlaubt"})
		return
	}
	// kind=result ist ein Orchestrator-Auftrag an Muse: die
	// Rueckantwort muss in die urspruengliche Session, daher ist
	// eine gueltige session_id Pflicht. kind=event bleibt ohne
	// Session erlaubt (reines Ereignis, nicht beantwortbar).
	// parsePayload hat das Format bereits geprueft; hier fehlt sie.
	if kind == "result" && p.SessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "session_id ist fuer kind=result Pflicht"})
		return
	}
	// session_id ist die Orchestrator-Session: sie wird im Item
	// persistiert, per Claim an Muse gegeben und von Muse per
	// reply_to + session_id fuer die Rueckantwort verwendet.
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

type claimRequest struct {
	Direction    string `json:"direction"`
	LeaseSeconds int    `json:"lease_seconds"`
}

func (s *Server) handleQueueClaim(w http.ResponseWriter, r *http.Request, body []byte) {
	var req claimRequest
	if err := decodeStrict(body, &req); err != nil || req.Direction == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"direction":"to_orb"} erwartet`})
		return
	}
	// Muse darf ausschliesslich to_orb claimen. to_opencode ist 403,
	// alles andere 400; beides ohne Queue-Zugriff.
	if req.Direction == DirToOpenCode {
		s.rejected.Add(1)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Muse darf to_opencode nicht lesen"})
		return
	}
	if req.Direction != DirToOrb {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "direction muss to_orb sein"})
		return
	}
	lease := time.Duration(req.LeaseSeconds) * time.Second
	if lease < 0 || lease > time.Hour {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "lease_seconds 0..3600"})
		return
	}
	item, err := s.queue.Claim(DirToOrb, lease)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Claim fehlgeschlagen"})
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
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"id":"..."} erwartet`})
		return
	}
	// Nur to_orb; eine to_opencode-ID ergibt 403 und bleibt unveraendert.
	if err := s.queue.AckDirection(req.ID, DirToOrb); err != nil {
		if errors.Is(err, ErrForbidden) {
			s.rejected.Add(1)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "Muse darf nur to_orb bestaetigen"})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "Nachricht nicht gefunden"})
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
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `{"id":"...","error":"..."} erwartet`})
		return
	}
	dead, err := s.queue.NackDirection(req.ID, DirToOrb, sanitizeErrorText(req.Error), s.cfg.MaxAttempts)
	if errors.Is(err, ErrForbidden) {
		s.rejected.Add(1)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Muse darf nur to_orb zurueckstellen"})
		return
	}
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "Nachricht nicht gefunden"})
		return
	}
	if err != nil && !dead {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Nachricht bereits erledigt"})
		return
	}
	if dead {
		s.deadLetter.Add(1)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dead": dead})
}

// deliver stellt eine to_opencode-Nachricht an OpenCode zu.
//
// Crash-sichere Reihenfolge gegen Doppel-Ausfuehrung: Zuerst wird
// sending persistent geschrieben und fsync-gesichert (MarkSending),
// erst danach erfolgt der nicht-idempotente Prompt-POST. Erfolg wird
// delivered, unklares Ergebnis unknown. Kann delivered/unknown wegen
// eines Persistenzfehlers nicht gespeichert werden, bleibt sending im
// Log; die Recovery in NewQueue macht daraus beim Neustart dauerhaft
// unknown. Der Schutz haengt damit nicht an RAM-Zustand.
func (s *Server) deliver(ctx context.Context, item *Item) error {
	s.deliverMu.Lock()
	defer s.deliverMu.Unlock()
	cur, err := s.queue.Get(item.ID)
	if err != nil {
		return err
	}
	switch cur.Status {
	case StatusUnknown, StatusSending:
		// sending aus einem frueheren Versuch/Prozess: Ergebnis kann
		// nicht mehr sicher festgestellt werden, nie erneut senden.
		return ErrDeliveryUnknown
	case StatusDelivered, StatusDone:
		return nil
	case StatusDead:
		return ErrAlreadyDone
	}
	if s.client == nil {
		return errors.New("kein OpenCode konfiguriert (OPENCODE_URL leer)")
	}
	var p payload
	if err := json.Unmarshal(item.Payload, &p); err != nil {
		// Giftige Nachricht eindeutig nicht gesendet: Versuch zaehlen
		// bzw. dead-lettern, statt sie ewig zu claimen.
		_, _ = s.queue.Nack(item.ID, "Payload ungueltig", s.cfg.MaxAttempts)
		return err
	}
	if err := s.queue.MarkSending(item.ID); err != nil {
		// Kein fsync-gesichertes sending -> keinesfalls POSTen.
		return err
	}
	res, err := s.client.Prompt(ctx, p.Prompt, p.SessionID, item.ID)
	if err != nil {
		if IsDeliveryUnknown(err) {
			if merr := s.queue.MarkUnknown(item.ID, "Zustellergebnis unbekannt, manuelle Klaerung"); merr != nil {
				s.log.Error("Unknown-Status konnte nicht persistiert werden, sending bleibt Recovery-Schutz", "id", item.ID, "err", merr.Error())
			}
			return err
		}
		// Eindeutig nicht verarbeitet (Dial-Fehler/4xx): aus sending
		// zurueck in pending bzw. dead-letter. Schlaegt auch das
		// Persistieren fehl, bleibt sending stehen und die Recovery
		// macht unknown statt erneut zu senden.
		if _, nerr := s.queue.Nack(item.ID, "Zustellung fehlgeschlagen", s.cfg.MaxAttempts); nerr != nil {
			s.log.Error("Nack nach eindeutigem Zustellfehler konnte nicht persistiert werden, sending bleibt Recovery-Schutz", "id", item.ID, "err", nerr.Error())
			return &DeliveryUnknownError{Cause: nerr}
		}
		return err
	}
	if err := s.queue.MarkDelivered(item.ID, res.SessionID); err != nil {
		// Prompt wurde ausgefuehrt, delivered nicht persistiert:
		// sending bleibt im Log, Recovery macht unknown, kein Retry.
		return &DeliveryUnknownError{Cause: err}
	}
	s.delivered.Add(1)
	s.log.Info("Orb -> OpenCode zugestellt", "id", item.ID, "session", res.SessionID)
	// Antwort als Ereignis zurueck in die Orb-Queue, damit Orb das
	// Ergebnis abholen kann, ohne synchron zu warten.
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
			if IsDeliveryUnknown(err) {
				s.log.Error("Zustellergebnis unbekannt, kein Retry, manuelle Klaerung", "id", item.ID)
				return
			}
			s.log.Warn("Zustellung fehlgeschlagen", "id", item.ID, "attempts", item.Attempts+1, "err", err.Error())
			// deliver() hat den Zustandswechsel bereits persistiert
			// (pending/dead bei eindeutig, unknown/sending bei unklar);
			// hier kein zweites Nack, sonst doppelte Versuchszahl.
			if cur, gerr := s.queue.Get(item.ID); gerr == nil && cur.Status == StatusDead {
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
