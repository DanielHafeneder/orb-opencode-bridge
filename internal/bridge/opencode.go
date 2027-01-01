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

// OpenCodeClient spricht mit `opencode serve` (Standard http://127.0.0.1:4096).
// API (OpenCode 2.7.0, V2): POST /api/session -> {data: Session.Info},
// POST /api/session/{id}/prompt mit {"id":"...","text":"..."} ->
// {data: Session.Inbox.User} (nur Annahme, Agent laeuft asynchron),
// GET /api/session/{id}/message -> {data: [...], cursor: {...}},
// GET /api/info. Passwort nur aus der Umgebung, Basic-Auth "opencode".
const OpenCodeWorkspace = "/srv/opencode/workspace"

type OpenCodeClient struct {
	Base     string
	Username string
	Password string
	// Session-Defaults; leer = Standardwerte aus config.go.
	Agent      string
	ProviderID string
	ModelID    string
	HTTP       *http.Client
	// Retry-Verhalten; in Tests klein setzbar.
	MaxRetries  int
	BackoffBase time.Duration
	// Polling auf die fertige Assistant-Antwort; in Tests klein setzbar.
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
			Timeout: 120 * time.Second, // Agenten-Antworten koennen dauern
			// Keine Redirects auf andere Hosts folgen (SSRF-/Leak-Schutz:
			// Basic-Auth wuerde sonst mitwandern).
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return errors.New("zu viele Redirects")
				}
				if req.URL.Host != via[0].URL.Host {
					return errors.New("Redirect auf anderen Host verweigert")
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

// HTTPError mit Statuscode, damit Retry-Logik 4xx (nicht wiederholen)
// von 5xx/Netzwerk (wiederholen) unterscheiden kann. Der Antwort-Body
// wird bewusst nicht mitgefuehrt/geloggt (koennte Prompt-Inhalte oder
// interne Details enthalten).
type HTTPError struct {
	Status int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("OpenCode HTTP %d", e.Status)
}

func (e *HTTPError) Retryable() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests
}

// ErrDeliveryUnknown: Prompt wurde moeglicherweise bereits von
// OpenCode verarbeitet, Antwort ging aber verloren / Ergebnis unklar.
// Niemals automatisch erneut ausfuehren; manuelle Klaerung noetig.
var ErrDeliveryUnknown = errors.New("Zustellergebnis unbekannt")

type DeliveryUnknownError struct{ Cause error }

func (e *DeliveryUnknownError) Error() string {
	return ErrDeliveryUnknown.Error() + ": " + e.Cause.Error()
}
func (e *DeliveryUnknownError) Unwrap() error { return e.Cause }
func (e *DeliveryUnknownError) Is(target error) bool {
	return target == ErrDeliveryUnknown
}
func IsDeliveryUnknown(err error) bool { return errors.Is(err, ErrDeliveryUnknown) }

// classifyPromptError trennt eindeutig nicht zugestellt (Dial-Fehler
// vor Verbindungsaufbau, HTTP 4xx ausser 408) von unbekannt (Timeout,
// Verbindungsabbruch, 408/5xx, kaputte Antwort nach Verarbeitung).
func classifyPromptError(err error) error {
	if err == nil {
		return nil
	}
	var he *HTTPError
	if errors.As(err, &he) {
		if he.Status < 500 && he.Status != http.StatusRequestTimeout {
			return err // eindeutig abgelehnt, nicht verarbeitet
		}
		return &DeliveryUnknownError{Cause: err}
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return err // nie verbunden, Prompt nicht gesendet
	}
	if errors.Is(err, errNotSent) {
		return err
	}
	return &DeliveryUnknownError{Cause: err}
}

var errNotSent = errors.New("nicht gesendet")

// do wiederholt nur idempotente GETs. POSTs (Session/Prompt) werden
// niemals blind wiederholt: nach Verbindungsabbruch koennte OpenCode
// den Prompt bereits verarbeitet haben (Mehrfachausfuehrung).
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
	// Zweite Verteidigungslinie neben Config.Validate: niemals ohne
	// Basic Auth mit OpenCode sprechen, auch bei direkter
	// Client-Konstruktion. Kein Passwortwert in der Meldung.
	if strings.TrimSpace(c.Password) == "" {
		return nil, fmt.Errorf("%w: OPENCODE_SERVER_PASSWORD fehlt oder leer (Basic Auth Pflicht)", errNotSent)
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
		return nil, fmt.Errorf("OpenCode nicht erreichbar: %w", err)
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
		return nil, fmt.Errorf("OpenCode-Antwort ist kein JSON (%d Bytes)", len(raw))
	}
	return json.RawMessage(raw), nil
}

func (c *OpenCodeClient) Health(ctx context.Context) (json.RawMessage, error) {
	return c.do(ctx, http.MethodGet, "/api/info", nil)
}

// PromptResult: Session-ID, extrahierter Antworttext + rohe
// Assistant-Nachrichten des Turns.
type PromptResult struct {
	SessionID string          `json:"session_id"`
	Text      string          `json:"text"`
	Result    json.RawMessage `json:"result"`
}

type v2Envelope struct {
	Data json.RawMessage `json:"data"`
}

// sessionIDForQueue: deterministische, gueltige Session-ID aus Queue-ID
// und Erstellzeitpunkt. Format laut Session.ID-Spec: ses_ + 12 Hex-Zeichen
// (invertierter Millisekunden-Zeitstempel, niedrige 48 Bit) + 14
// Base62-Zeichen. Hex ist Teilmenge von Base62; die 14 Zeichen stammen
// deterministisch aus dem Hash der Queue-ID. Der Zeitstempel muss aus dem
// stabilen Queue-CreatedAt stammen, denn der OpenCode-Free-Tier-Gateway
// prueft den eingebetteten Zeitstempel und lehnt Zufalls-Praefixe mit
// FreeUsageLimitError ab. Die V2-API gibt bei bereits vorhandener ID die
// bestehende Session unveraendert zurueck, ein verlorener Create-Response
// erzeugt so keine zweite Session.
func sessionIDForQueue(idempotencyKey string, createdAt time.Time) string {
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	sum := sha256.Sum256([]byte("orb-bridge-session:" + idempotencyKey))
	tail := hex.EncodeToString(sum[6:13]) // 14 Hex-Zeichen, Teilmenge von Base62
	current := uint64(createdAt.UnixMilli())<<12 | 1
	prefix := fmt.Sprintf("%012x", ^current&0xffffffffffff)
	return "ses_" + prefix + tail
}

// promptMessageID: deterministische Idempotenz-ID aus der Queue-ID.
// Die V2-API gibt bei gleicher ID das Original zurueck statt eine
// zweite Nachricht anzulegen; trotzdem wird nie blind wiederholt.
func promptMessageID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("orb-bridge:" + idempotencyKey))
	return "msg_" + hex.EncodeToString(sum[:16])
}

// syntheticMessageID: deterministische Idempotenz-ID fuer synthetische
// Muse-Antworten, getrennt vom Prompt-Namensraum.
func syntheticMessageID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("orb-bridge-synthetic:" + idempotencyKey))
	return "msg_" + hex.EncodeToString(sum[:16])
}

// museReplyText bindet die Muse-Antwort sichtbar als Hintergrund-Ergebnis
// ein, statt sie wie eine Eingabe des Nutzers wirken zu lassen.
func museReplyText(queueID, text string) string {
	return fmt.Sprintf("<background-result kind=\"muse\" queue=\"%s\" state=\"completed\">\n%s\n</background-result>", queueID, text)
}

// SyntheticReply stellt eine Muse-Rueckantwort als synthetische Nachricht
// in eine bestehende Session zu (POST /api/session/{id}/synthetic).
// resume=false reiht nur in den Inbox ein, ohne einen Agent-Turn zu starten
// (fuer die synchrone Transport-Session von muse_run). Nur bei resume=true
// wird auf den abgeschlossenen Assistant-Turn gewartet.
func (c *OpenCodeClient) SyntheticReply(ctx context.Context, text, sessionID, idempotencyKey, replyTo string, resume bool) (*PromptResult, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("Muse-Antwort leer")
	}
	if sessionID == "" || !sessionPattern.MatchString(sessionID) {
		return nil, errors.New("Session-ID ungueltig")
	}
	if replyTo == "" || !sessionPattern.MatchString(replyTo) {
		return nil, errors.New("Reply-To ungueltig")
	}
	if idempotencyKey == "" {
		return nil, fmt.Errorf("%w: Idempotenz-Schluessel fuer synthetische Antwort fehlt", errNotSent)
	}
	msgID := syntheticMessageID(idempotencyKey)
	body := map[string]any{
		"id":          msgID,
		"text":        museReplyText(replyTo, text),
		"description": "Muse-Antwort (Queue-ID " + replyTo + ")",
		"metadata": map[string]any{
			"source":  "orb-muse",
			"queueID": replyTo,
		},
		"resume": resume,
	}
	path := "/api/session/" + url.PathEscape(sessionID) + "/synthetic"
	raw, err := c.do(ctx, http.MethodPost, path, body)
	if err != nil {
		return nil, fmt.Errorf("Synthetische Antwort senden: %w", classifyPromptError(err))
	}
	var env v2Envelope
	var inbox struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &env) != nil || len(env.Data) == 0 || json.Unmarshal(env.Data, &inbox) != nil || inbox.ID == "" {
		return nil, &DeliveryUnknownError{Cause: errors.New("Synthetic-Annahme-Antwort ungueltig")}
	}
	if inbox.ID != msgID {
		return nil, &DeliveryUnknownError{Cause: errors.New("Synthetic-Annahme mit unerwarteter ID")}
	}
	if !resume {
		return &PromptResult{SessionID: sessionID, Text: text}, nil
	}
	return c.waitForAnswer(ctx, sessionID, msgID)
}

// Prompt sendet einen Prompt (V2, asynchron) und wartet per Polling
// auf die fertige Assistant-Antwort. Die Annahme-Antwort
// (Session.Inbox.User) ist NICHT die fertige Antwort. Fertig ist ein
// Turn erst, wenn nach unserer User-Nachricht ein idle-Marker steht.
// Ohne SessionID wird eine neue Session im festen Workspace angelegt;
// createdAt stammt aus dem Queue-Item und bestimmt den Session-ID-Zeitstempel.
func (c *OpenCodeClient) Prompt(ctx context.Context, text, sessionID, idempotencyKey string, createdAt time.Time) (*PromptResult, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("Prompt leer")
	}
	if sessionID != "" && !sessionPattern.MatchString(sessionID) {
		return nil, errors.New("Session-ID ungueltig")
	}
	// Default-Metadata nur fuer eine neu erzeugte Muse-Session.
	// Bei expliziter bestehender Session (inkl. Orchestrator-
	// Rueckantwort) wird metadata komplett weggelassen, damit
	// vorhandene Session-Einstellungen (Modell/Agent) nicht durch
	// Defaults ueberschrieben werden.
	newSession := sessionID == ""
	if newSession {
		if idempotencyKey == "" {
			// Ohne Queue-ID keine deterministische Session-ID: lieber
			// gar nicht senden als blind eine Session erzeugen.
			return nil, fmt.Errorf("%w: Idempotenz-Schluessel fuer Session-Erstellung fehlt", errNotSent)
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
		// OpenCode V2 waehlt Agent und Modell beim Erstellen der Session.
		// Prompt.metadata ist nur Anwendungsmetadatum und wird vom Modell
		// nicht gesehen bzw. nicht zur Modell-/Agent-Auswahl verwendet.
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
			// Session koennte serverseitig angelegt sein: unklarer
			// Ausgang = unknown, niemals blind erneut erstellen.
			// Eindeutig (Dial/4xx) bleibt eindeutig.
			return nil, fmt.Errorf("Session anlegen: %w", classifyPromptError(err))
		}
		var env v2Envelope
		var info struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &env) != nil || len(env.Data) == 0 || json.Unmarshal(env.Data, &info) != nil || info.ID == "" {
			return nil, &DeliveryUnknownError{Cause: errors.New("Session-Antwort ungueltig oder ohne ID")}
		}
		if info.ID != wantID || !sessionPattern.MatchString(info.ID) {
			return nil, &DeliveryUnknownError{Cause: errors.New("Session-Antwort mit unerwarteter ID")}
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
		return nil, fmt.Errorf("Prompt senden: %w", classifyPromptError(err))
	}
	// Annahme pruefen: data muss die eingereihte User-Nachricht sein.
	var env v2Envelope
	var inbox struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &env) != nil || len(env.Data) == 0 || json.Unmarshal(env.Data, &inbox) != nil || inbox.ID == "" {
		// Prompt koennte angenommen sein: Ergebnis unbekannt, kein Retry.
		return nil, &DeliveryUnknownError{Cause: errors.New("Prompt-Annahme-Antwort ungueltig")}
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

// maxMessagePages begrenzt das Nachladen aelterer Seiten pro Poll
// (100 Nachrichten/Seite). Fehlt unsere User-Nachricht auch danach,
// wird KEIN Ergebnis geraten: weiter pollen bis PollTimeout, dann
// unknown. Ein idle/assistant ohne unsere User-Nachricht im
// geladenen Fenster beweist nie unseren Turn.
const maxMessagePages = 10

type v2MessagePage struct {
	Data   []json.RawMessage `json:"data"`
	Cursor struct {
		Previous string `json:"previous"`
		Next     string `json:"next"`
	} `json:"cursor"`
}

// fetchTurnMessages laedt die neuesten Nachrichten (desc) und, falls
// unsere User-Nachricht nicht darunter ist, begrenzt aeltere Seiten
// ueber cursor.next nach (ohne order, wie die API verlangt).
// Rueckgabe chronologisch. Fehler/ungueltige Daten = DeliveryUnknown.
func (c *OpenCodeClient) fetchTurnMessages(ctx context.Context, sessionID, msgID string, deadline time.Time) ([]v2Message, map[string]json.RawMessage, error) {
	base := "/api/session/" + url.PathEscape(sessionID) + "/message"
	path := base + "?order=desc&limit=100"
	var desc []json.RawMessage
	seenCursors := map[string]bool{}
	for page := 0; page < maxMessagePages; page++ {
		if time.Now().After(deadline) {
			return nil, nil, &DeliveryUnknownError{Cause: errors.New("Timeout beim Warten auf OpenCode-Antwort")}
		}
		raw, err := c.do(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, nil, &DeliveryUnknownError{Cause: fmt.Errorf("Antwort abholen: %w", err)}
		}
		var pg v2MessagePage
		if json.Unmarshal(raw, &pg) != nil || pg.Data == nil {
			return nil, nil, &DeliveryUnknownError{Cause: errors.New("Nachrichten-Antwort ungueltig")}
		}
		desc = append(desc, pg.Data...)
		found := false
		for _, r := range pg.Data {
			var m v2Message
			if json.Unmarshal(r, &m) != nil {
				return nil, nil, &DeliveryUnknownError{Cause: errors.New("Nachricht ungueltig")}
			}
			if m.ID == msgID {
				found = true
			}
		}
		if found || pg.Cursor.Next == "" {
			break
		}
		if len(pg.Cursor.Next) > 4096 || seenCursors[pg.Cursor.Next] {
			return nil, nil, &DeliveryUnknownError{Cause: errors.New("Nachrichten-Cursor ungueltig")}
		}
		seenCursors[pg.Cursor.Next] = true
		path = base + "?limit=100&cursor=" + url.QueryEscape(pg.Cursor.Next)
	}
	msgs := make([]v2Message, 0, len(desc))
	rawByID := map[string]json.RawMessage{}
	for i := len(desc) - 1; i >= 0; i-- {
		var m v2Message
		if json.Unmarshal(desc[i], &m) != nil {
			return nil, nil, &DeliveryUnknownError{Cause: errors.New("Nachricht ungueltig")}
		}
		msgs = append(msgs, m)
		rawByID[m.ID] = desc[i]
	}
	return msgs, rawByID, nil
}

// waitForAnswer pollt die Nachrichtenliste, bis nach unserer
// User-Nachricht ein idle-Marker den Turn abschliesst. Nur
// outcome=succeeded ist Erfolg; failed/interrupted sind Fehler
// (als DeliveryUnknown, damit der Worker nie erneut sendet),
// jeder andere Outcome-Wert ist ungueltig = unknown. Ohne
// Idle-Marker (z. B. naechster User-Turn) gibt es KEINEN Erfolg
// und keine Teilantwort: unknown. Timeout/Fehler nach Annahme
// = DeliveryUnknown, niemals erneutes Senden.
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
					return nil, &DeliveryUnknownError{Cause: fmt.Errorf("OpenCode-Turn %s, kein erneuter Versuch", m.Outcome)}
				default:
					return nil, &DeliveryUnknownError{Cause: errors.New("Idle-Marker mit ungueltigem Outcome")}
				}
			case "user", "synthetic":
				// Naechster Turn (User oder synthetischer Hinweis) ohne
				// Idle-Abschluss unseres Turns: unvollstaendig, keine
				// Antwort zurueckgeben.
				return nil, &DeliveryUnknownError{Cause: errors.New("Turn ohne Idle-Abschluss beendet")}
			}
		}
		if time.Now().After(deadline) {
			return nil, &DeliveryUnknownError{Cause: errors.New("Timeout beim Warten auf OpenCode-Antwort")}
		}
		select {
		case <-ctx.Done():
			return nil, &DeliveryUnknownError{Cause: ctx.Err()}
		case <-time.After(c.PollInterval):
		}
	}
}
