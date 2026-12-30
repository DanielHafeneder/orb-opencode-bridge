package bridge

import (
	"bytes"
	"context"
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
// API (OpenCode 1.x/2): POST /session -> {id}, POST /session/{id}/message
// mit {"parts":[{"type":"text","text":"..."}]}, GET /global/health.
// Passwort nur aus der Umgebung, Basic-Auth als Nutzer "opencode".
type OpenCodeClient struct {
	Base     string
	Username string
	Password string
	HTTP     *http.Client
	// Retry-Verhalten; in Tests klein setzbar.
	MaxRetries  int
	BackoffBase time.Duration
}

func NewOpenCodeClient(base, username, password string) *OpenCodeClient {
	return &OpenCodeClient{
		Base:     strings.TrimRight(base, "/"),
		Username: username,
		Password: password,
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
		MaxRetries:  3,
		BackoffBase: 500 * time.Millisecond,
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
	return c.do(ctx, http.MethodGet, "/global/health", nil)
}

// PromptResult: Session-ID + rohe Antwort von OpenCode.
type PromptResult struct {
	SessionID string          `json:"session_id"`
	Result    json.RawMessage `json:"result"`
}

// Prompt sendet einen Prompt. Ohne SessionID wird eine neue Session
// angelegt; mit SessionID geht es im selben Gespraech weiter.
func (c *OpenCodeClient) Prompt(ctx context.Context, text, sessionID string) (*PromptResult, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("Prompt leer")
	}
	if sessionID != "" && !sessionPattern.MatchString(sessionID) {
		return nil, errors.New("Session-ID ungueltig")
	}
	if sessionID == "" {
		raw, err := c.do(ctx, http.MethodPost, "/session", map[string]any{})
		if err != nil {
			return nil, fmt.Errorf("Session anlegen: %w", err)
		}
		var s struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			// Generisch, ohne Response-Body (koennte Prompt-Inhalte
			// oder interne Details enthalten).
			return nil, errors.New("Session-Antwort ungueltig")
		}
		sessionID = s.ID
		if sessionID == "" {
			sessionID = s.SessionID
		}
		if sessionID == "" {
			return nil, errors.New("Session-Antwort ohne ID")
		}
		// Von OpenCode gelieferte ID vor jeder Weiterverwendung
		// (URL-Pfad, Queue, Rueckgabe an Muse) strikt validieren.
		if !sessionPattern.MatchString(sessionID) {
			return nil, errors.New("Session-Antwort mit ungueltiger ID")
		}
	}
	path := "/session/" + url.PathEscape(sessionID) + "/message"
	raw, err := c.do(ctx, http.MethodPost, path, map[string]any{
		"parts": []map[string]any{{"type": "text", "text": text}},
	})
	if err != nil {
		return nil, fmt.Errorf("Prompt senden: %w", classifyPromptError(err))
	}
	return &PromptResult{SessionID: sessionID, Result: raw}, nil
}
