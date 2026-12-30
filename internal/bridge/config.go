package bridge

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config aus Umgebungsvariablen. Geheimnisse nur ueber Env/.env auf dem
// Mini-PC, niemals im Repo.
type Config struct {
	Host            string // nur Loopback (127.0.0.1/::1/localhost)
	Port            int    // Produktion fest 8787; Integrationstest nur 20000-29999, immer Loopback
	ClaudeSecret    string // HMAC-Secret der Rolle Muse (Orb)
	MuseBearerToken string // Bearer-Token nur Muse (Secure Vault), verschieden von allen Secrets
	OpenCodeSecret  string // HMAC-Secret der Rolle OpenCode, muss anders sein
	DBPath          string
	OpenCodeURL     string // leer = nur Queue, kein Forwarding
	OpenCodeUser    string
	OpenCodePass    string
	// Prompt-Metadata (Agent/Modell) wie in der OpenCode-Weboberflaeche.
	// Leer = Standardwerte (siehe Validate/OpenCodeClient).
	OpenCodeDefaultAgent      string
	OpenCodeDefaultProviderID string
	OpenCodeDefaultModelID    string
	MaxBodyBytes              int64
	MaxQueueItems             int // aktive (pending+claimed+sending) Items
	// Ressourcenbegrenzung der Queue (Review e05b94b): Gesamtzahl
	// gespeicherter Items inkl. done/delivered/dead, maximale
	// Log-Dateigroesse und Aufbewahrung fuer Dead-Letter bzw.
	// erledigte Eintraege. 0 = Standardwert (siehe Validate/Queue).
	MaxStoredQueueItems int
	MaxQueueLogBytes    int64
	DeadLetterRetention time.Duration
	DoneRetention       time.Duration
	NonceDBPath         string // leer = neben BRIDGE_DB abgeleitet
	MaxAttempts         int
	ReplayWindow        time.Duration
	RatePerMinute       int
	WorkerInterval      time.Duration
	OpenCodeWait        bool // synchron zustellen statt Worker
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) (int, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: keine Zahl: %q", key, v)
	}
	return n, nil
}

func LoadConfig() (*Config, error) {
	port, err := envInt("BRIDGE_PORT", 8787)
	if err != nil {
		return nil, err
	}
	maxBody, err := envInt("BRIDGE_MAX_BODY_BYTES", 256*1024)
	if err != nil {
		return nil, err
	}
	maxItems, err := envInt("BRIDGE_MAX_QUEUE_ITEMS", 10000)
	if err != nil {
		return nil, err
	}
	maxAttempts, err := envInt("BRIDGE_MAX_ATTEMPTS", 5)
	if err != nil {
		return nil, err
	}
	rate, err := envInt("BRIDGE_RATE_PER_MINUTE", 120)
	if err != nil {
		return nil, err
	}
	maxStored, err := envInt("BRIDGE_MAX_STORED_QUEUE_ITEMS", 20000)
	if err != nil {
		return nil, err
	}
	maxLogBytes, err := envInt("BRIDGE_MAX_QUEUE_LOG_BYTES", 64*1024*1024)
	if err != nil {
		return nil, err
	}
	deadDays, err := envInt("BRIDGE_DEAD_LETTER_RETENTION_DAYS", 30)
	if err != nil {
		return nil, err
	}
	doneDays, err := envInt("BRIDGE_DONE_RETENTION_DAYS", 7)
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		Host:                      envOr("BRIDGE_HOST", "127.0.0.1"),
		Port:                      port,
		ClaudeSecret:              os.Getenv("BRIDGE_MUSE_HMAC_SECRET"),
		MuseBearerToken:           os.Getenv("BRIDGE_MUSE_BEARER_TOKEN"),
		OpenCodeSecret:            os.Getenv("BRIDGE_OPENCODE_HMAC_SECRET"),
		DBPath:                    envOr("BRIDGE_DB", "/data/bridge-queue.jsonl"),
		OpenCodeURL:               strings.TrimRight(strings.TrimSpace(os.Getenv("OPENCODE_URL")), "/"),
		OpenCodeUser:              envOr("OPENCODE_SERVER_USERNAME", "opencode"),
		OpenCodePass:              os.Getenv("OPENCODE_SERVER_PASSWORD"),
		OpenCodeDefaultAgent:      envOr("OPENCODE_DEFAULT_AGENT", DefaultOpenCodeAgent),
		OpenCodeDefaultProviderID: envOr("OPENCODE_DEFAULT_PROVIDER_ID", DefaultOpenCodeProviderID),
		OpenCodeDefaultModelID:    envOr("OPENCODE_DEFAULT_MODEL_ID", DefaultOpenCodeModelID),
		MaxBodyBytes:              int64(maxBody),
		MaxQueueItems:             maxItems,
		MaxStoredQueueItems:       maxStored,
		MaxQueueLogBytes:          int64(maxLogBytes),
		DeadLetterRetention:       time.Duration(deadDays) * 24 * time.Hour,
		DoneRetention:             time.Duration(doneDays) * 24 * time.Hour,
		NonceDBPath:               strings.TrimSpace(os.Getenv("BRIDGE_NONCE_DB")),
		MaxAttempts:               maxAttempts,
		ReplayWindow:              5 * time.Minute,
		RatePerMinute:             rate,
		WorkerInterval:            2 * time.Second,
		OpenCodeWait:              os.Getenv("BRIDGE_OPENCODE_WAIT") == "1",
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	if len(c.ClaudeSecret) < 32 {
		return errors.New("BRIDGE_MUSE_HMAC_SECRET fehlt oder zu kurz (mind. 32 Zeichen, siehe .env.example)")
	}
	if len(c.OpenCodeSecret) < 32 {
		return errors.New("BRIDGE_OPENCODE_HMAC_SECRET fehlt oder zu kurz (mind. 32 Zeichen, siehe .env.example)")
	}
	if c.ClaudeSecret == c.OpenCodeSecret {
		return errors.New("BRIDGE_MUSE_HMAC_SECRET und BRIDGE_OPENCODE_HMAC_SECRET muessen verschieden sein (Rollentrennung)")
	}
	if err := ValidateMuseBearerToken(c.MuseBearerToken); err != nil {
		return err
	}
	if c.MuseBearerToken == c.ClaudeSecret || c.MuseBearerToken == c.OpenCodeSecret || (c.OpenCodePass != "" && c.MuseBearerToken == c.OpenCodePass) {
		return errors.New("BRIDGE_MUSE_BEARER_TOKEN muss von beiden HMAC-Secrets und OPENCODE_SERVER_PASSWORD verschieden sein")
	}
	// Produktion: fest 8787 (Tailnet extern 443 via Tailscale Serve).
	// Einzige Ausnahme ist der isolierte Docker-Integrationstest auf
	// einem dynamischen Loopback-Port 20000-29999, damit er niemals mit
	// der produktiven Bridge auf 8787 kollidiert. Bind bleibt in jedem
	// Fall Loopback (ValidateBindHost), kein LAN-/Tailnet-Listener.
	if c.Port != 8787 && (c.Port < 20000 || c.Port > 29999) {
		return fmt.Errorf("BRIDGE_PORT muss 8787 (Produktion) oder 20000-29999 (isolierter Integrationstest, nur Loopback) sein: %d", c.Port)
	}
	if c.MaxBodyBytes < 1024 || c.MaxBodyBytes > 256*1024 {
		return fmt.Errorf("BRIDGE_MAX_BODY_BYTES ausserhalb 1KiB..256KiB: %d", c.MaxBodyBytes)
	}
	if c.MaxQueueItems < 1 || c.MaxQueueItems > 100000 {
		return fmt.Errorf("BRIDGE_MAX_QUEUE_ITEMS ausserhalb 1..100000: %d", c.MaxQueueItems)
	}
	// 0 bedeutet Standardwert; negative oder absurde Werte sind Fehler.
	if c.MaxStoredQueueItems < 0 || c.MaxStoredQueueItems > 1000000 {
		return fmt.Errorf("BRIDGE_MAX_STORED_QUEUE_ITEMS ausserhalb 0..1000000: %d", c.MaxStoredQueueItems)
	}
	if c.MaxStoredQueueItems > 0 && c.MaxStoredQueueItems < c.MaxQueueItems {
		return errors.New("BRIDGE_MAX_STORED_QUEUE_ITEMS muss >= BRIDGE_MAX_QUEUE_ITEMS sein (Gesamtgrenze inkl. erledigter/dead Items)")
	}
	if c.MaxQueueLogBytes < 0 || c.MaxQueueLogBytes > 4*1024*1024*1024 {
		return fmt.Errorf("BRIDGE_MAX_QUEUE_LOG_BYTES ausserhalb 0..4GiB: %d", c.MaxQueueLogBytes)
	}
	if c.MaxQueueLogBytes > 0 && c.MaxQueueLogBytes < 16*1024 {
		return fmt.Errorf("BRIDGE_MAX_QUEUE_LOG_BYTES zu klein (mind. 16KiB): %d", c.MaxQueueLogBytes)
	}
	if c.DeadLetterRetention < 0 || c.DeadLetterRetention > 3650*24*time.Hour {
		return errors.New("BRIDGE_DEAD_LETTER_RETENTION_DAYS ausserhalb 0..3650")
	}
	if c.DoneRetention < 0 || c.DoneRetention > 3650*24*time.Hour {
		return errors.New("BRIDGE_DONE_RETENTION_DAYS ausserhalb 0..3650")
	}
	if c.MaxAttempts < 1 || c.MaxAttempts > 20 {
		return fmt.Errorf("BRIDGE_MAX_ATTEMPTS ausserhalb 1..20: %d", c.MaxAttempts)
	}
	if c.RatePerMinute < 1 || c.RatePerMinute > 10000 {
		return fmt.Errorf("BRIDGE_RATE_PER_MINUTE ausserhalb 1..10000: %d", c.RatePerMinute)
	}
	if err := ValidateBindHost(c.Host); err != nil {
		return err
	}
	if err := ValidateOpenCodeMetadata(c.OpenCodeDefaultAgent, c.OpenCodeDefaultProviderID, c.OpenCodeDefaultModelID); err != nil {
		return err
	}
	if c.OpenCodeURL != "" {
		if err := ValidateOpenCodeURL(c.OpenCodeURL); err != nil {
			return err
		}
		// Mit OpenCode-Anbindung ist Basic Auth Pflicht: ohne Passwort
		// wuerde die Bridge versehentlich unauthentifiziert mit
		// OpenCode sprechen. Fehlermeldung ohne Passwortwert.
		if strings.TrimSpace(c.OpenCodePass) == "" {
			return errors.New("OPENCODE_SERVER_PASSWORD fehlt oder leer (Pflicht, wenn OPENCODE_URL gesetzt ist)")
		}
	}
	return nil
}

// ValidateOpenCodeURL: OpenCode darf ausschliesslich lokal auf
// 127.0.0.1:4096 (bzw. ::1/localhost:4096) angesprochen werden. Kein
// anderer Host, kein anderer Port, kein Pfad/Query/Userinfo. So kann die
// Bridge nicht als SSRF-Proxy auf andere Dienste des Hosts zeigen.
func ValidateOpenCodeURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return fmt.Errorf("OPENCODE_URL ungueltig: %q (erwartet http://127.0.0.1:4096)", raw)
	}
	if u.User != nil {
		return errors.New("OPENCODE_URL darf keine Zugangsdaten enthalten (Passwort nur ueber OPENCODE_SERVER_PASSWORD)")
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("OPENCODE_URL darf keinen Pfad/Query/Fragment enthalten")
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return fmt.Errorf("OPENCODE_URL Host muss Loopback sein (127.0.0.1/::1/localhost), nicht %q", host)
	}
	if u.Port() != "4096" {
		return fmt.Errorf("OPENCODE_URL Port muss 4096 sein, nicht %q", u.Port())
	}
	return nil
}

// ValidateBindHost: Die Bridge lauscht ausschliesslich auf Loopback.
// Tailnet-Zugriff entsteht nur ueber Tailscale Serve (extern HTTPS 443,
// intern Proxy auf 127.0.0.1:8787), niemals direkt auf einer LAN-,
// Tailscale- oder 0.0.0.0-Adresse und niemals per Funnel.
func ValidateBindHost(host string) error {
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("BRIDGE_HOST ist keine IP/localhost: %q", host)
	}
	if ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("BRIDGE_HOST %s ist kein Loopback (nur 127.0.0.1/::1/localhost; Tailnet via Tailscale Serve)", host)
}

// QueueOptions liefert die Ressourcenbegrenzung der Queue mit
// Standardwerten fuer nicht gesetzte (0-)Felder.
func (c *Config) QueueOptions() QueueOptions {
	return QueueOptions{
		MaxActiveItems:      c.MaxQueueItems,
		MaxStoredItems:      c.MaxStoredQueueItems,
		MaxLogBytes:         c.MaxQueueLogBytes,
		DeadLetterRetention: c.DeadLetterRetention,
		DoneRetention:       c.DoneRetention,
	}
}

// NoncePath: persistente Nonce-Datei. Standard ist neben der
// Queue-Datei im selben dedizierten Volume; bei :memory:-Queue
// gibt es keine Persistenz (nur Tests).
func (c *Config) NoncePath() string {
	if c.NonceDBPath != "" {
		return c.NonceDBPath
	}
	if c.DBPath == "" || c.DBPath == ":memory:" {
		return ":memory:"
	}
	return c.DBPath + ".nonces.jsonl"
}

func (c *Config) Addr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// ValidateMuseBearerToken: Pflicht, fail-closed. Mind. 43 Zeichen
// Base64url/Hex-Alphabet entspricht >=32 Byte Zufallsentropie, wenn wie
// dokumentiert erzeugt (openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'
// oder openssl rand -hex 32). Entropie selbst ist nicht messbar; Laenge,
// Alphabet und Verschiedenheit werden erzwungen. Wert nie in Fehlern.
func ValidateMuseBearerToken(tok string) error {
	if len(tok) < 43 || len(tok) > 512 {
		return errors.New("BRIDGE_MUSE_BEARER_TOKEN fehlt oder zu kurz (mind. 43 Zeichen, >=32 Byte Zufall, siehe .env.example)")
	}
	for _, r := range tok {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
		if !ok {
			return errors.New("BRIDGE_MUSE_BEARER_TOKEN ungueltiges Format (nur A-Za-z0-9_- , Base64url/Hex ohne Padding)")
		}
	}
	return nil
}

// Standard-Metadata jedes Prompts (wie OpenCode-Weboberflaeche),
// per Env ueberschreibbar, niemals hardcodiert im Prompt-Pfad.
const (
	DefaultOpenCodeAgent      = "build"
	DefaultOpenCodeProviderID = "opencode"
	DefaultOpenCodeModelID    = "muse-ember-1.1-free"
)

// ValidateOpenCodeMetadata: leere Werte bedeuten Standardwerte
// (bestehende Konfigurationen ohne die neuen Env-Variablen laufen
// weiter). Gesetzte Werte muessen einfache Bezeichner sein: kein
// Whitespace/Steuerzeichen, begrenzte Laenge, damit nichts in den
// Prompt-Payload eingeschmuggelt werden kann.
func ValidateOpenCodeMetadata(agent, providerID, modelID string) error {
	for _, f := range []struct{ name, val string }{
		{"OPENCODE_DEFAULT_AGENT", agent},
		{"OPENCODE_DEFAULT_PROVIDER_ID", providerID},
		{"OPENCODE_DEFAULT_MODEL_ID", modelID},
	} {
		if f.val == "" {
			continue
		}
		if len(f.val) > 128 || strings.TrimSpace(f.val) != f.val {
			return fmt.Errorf("%s ungueltig (max 128 Zeichen, kein Whitespace)", f.name)
		}
		for _, r := range f.val {
			ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
				r == '-' || r == '_' || r == '.' || r == ':' || r == '/'
			if !ok {
				return fmt.Errorf("%s ungueltiges Format (nur A-Za-z0-9._:/-)", f.name)
			}
		}
	}
	return nil
}
