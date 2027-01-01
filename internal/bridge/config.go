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

// Config from environment variables. Secrets only via env/.env on the
// mini PC, never in the repo.
type Config struct {
	Host            string // loopback only (127.0.0.1/::1/localhost)
	Port            int    // production fixed at 8787; integration test only 20000-29999, always loopback
	MuseSecret      string // HMAC secret of the Muse role
	MuseBearerToken string // bearer token for Muse only (Secure Vault), different from all secrets
	OpenCodeSecret  string // HMAC secret of the OpenCode role, must be different
	DBPath          string
	OpenCodeURL     string // empty = queue only, no forwarding
	OpenCodeUser    string
	OpenCodePass    string
	// Agent/model defaults for newly created OpenCode sessions.
	// Empty = default values (see Validate/OpenCodeClient).
	OpenCodeDefaultAgent      string
	OpenCodeDefaultProviderID string
	OpenCodeDefaultModelID    string
	MaxBodyBytes              int64
	MaxQueueItems             int // active (pending+claimed+sending) items
	// Queue resource limits (review e05b94b): total number of
	// stored items incl. done/delivered/dead, maximum
	// log file size and retention for dead-letter and
	// finished entries. 0 = default value (see Validate/Queue).
	MaxStoredQueueItems int
	MaxQueueLogBytes    int64
	DeadLetterRetention time.Duration
	DoneRetention       time.Duration
	NonceDBPath         string // empty = derived next to BRIDGE_DB
	MaxAttempts         int
	ReplayWindow        time.Duration
	RatePerMinute       int
	WorkerInterval      time.Duration
	OpenCodeWait        bool // deliver synchronously instead of via the worker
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
		return 0, fmt.Errorf("%s: not a number: %q", key, v)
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
		MuseSecret:                os.Getenv("BRIDGE_MUSE_HMAC_SECRET"),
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
	if len(c.MuseSecret) < 32 {
		return errors.New("BRIDGE_MUSE_HMAC_SECRET is missing or too short (at least 32 characters, see .env.example)")
	}
	if len(c.OpenCodeSecret) < 32 {
		return errors.New("BRIDGE_OPENCODE_HMAC_SECRET is missing or too short (at least 32 characters, see .env.example)")
	}
	if c.MuseSecret == c.OpenCodeSecret {
		return errors.New("BRIDGE_MUSE_HMAC_SECRET and BRIDGE_OPENCODE_HMAC_SECRET must be different (role separation)")
	}
	if err := ValidateMuseBearerToken(c.MuseBearerToken); err != nil {
		return err
	}
	if c.MuseBearerToken == c.MuseSecret || c.MuseBearerToken == c.OpenCodeSecret || (c.OpenCodePass != "" && c.MuseBearerToken == c.OpenCodePass) {
		return errors.New("BRIDGE_MUSE_BEARER_TOKEN must be different from both HMAC secrets and OPENCODE_SERVER_PASSWORD")
	}
	// Production: fixed at 8787 (tailnet external 443 via Tailscale Serve).
	// The only exception is the isolated Docker integration test on
	// a dynamic loopback port 20000-29999, so it never collides with
	// the production bridge on 8787. The bind stays loopback in every
	// case (ValidateBindHost), no LAN/tailnet listener.
	if c.Port != 8787 && (c.Port < 20000 || c.Port > 29999) {
		return fmt.Errorf("BRIDGE_PORT must be 8787 (production) or 20000-29999 (isolated integration test, loopback only): %d", c.Port)
	}
	if c.MaxBodyBytes < 1024 || c.MaxBodyBytes > 256*1024 {
		return fmt.Errorf("BRIDGE_MAX_BODY_BYTES outside 1KiB..256KiB: %d", c.MaxBodyBytes)
	}
	if c.MaxQueueItems < 1 || c.MaxQueueItems > 100000 {
		return fmt.Errorf("BRIDGE_MAX_QUEUE_ITEMS outside 1..100000: %d", c.MaxQueueItems)
	}
	// 0 means default value; negative or absurd values are errors.
	if c.MaxStoredQueueItems < 0 || c.MaxStoredQueueItems > 1000000 {
		return fmt.Errorf("BRIDGE_MAX_STORED_QUEUE_ITEMS outside 0..1000000: %d", c.MaxStoredQueueItems)
	}
	if c.MaxStoredQueueItems > 0 && c.MaxStoredQueueItems < c.MaxQueueItems {
		return errors.New("BRIDGE_MAX_STORED_QUEUE_ITEMS must be >= BRIDGE_MAX_QUEUE_ITEMS (total limit incl. finished/dead items)")
	}
	if c.MaxQueueLogBytes < 0 || c.MaxQueueLogBytes > 4*1024*1024*1024 {
		return fmt.Errorf("BRIDGE_MAX_QUEUE_LOG_BYTES outside 0..4GiB: %d", c.MaxQueueLogBytes)
	}
	if c.MaxQueueLogBytes > 0 && c.MaxQueueLogBytes < 16*1024 {
		return fmt.Errorf("BRIDGE_MAX_QUEUE_LOG_BYTES too small (at least 16KiB): %d", c.MaxQueueLogBytes)
	}
	if c.DeadLetterRetention < 0 || c.DeadLetterRetention > 3650*24*time.Hour {
		return errors.New("BRIDGE_DEAD_LETTER_RETENTION_DAYS outside 0..3650")
	}
	if c.DoneRetention < 0 || c.DoneRetention > 3650*24*time.Hour {
		return errors.New("BRIDGE_DONE_RETENTION_DAYS outside 0..3650")
	}
	if c.MaxAttempts < 1 || c.MaxAttempts > 20 {
		return fmt.Errorf("BRIDGE_MAX_ATTEMPTS outside 1..20: %d", c.MaxAttempts)
	}
	if c.RatePerMinute < 1 || c.RatePerMinute > 10000 {
		return fmt.Errorf("BRIDGE_RATE_PER_MINUTE outside 1..10000: %d", c.RatePerMinute)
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
		// With an OpenCode connection, basic auth is mandatory: without a password
		// the bridge would accidentally talk to OpenCode
		// unauthenticated. Error message without the password value.
		if strings.TrimSpace(c.OpenCodePass) == "" {
			return errors.New("OPENCODE_SERVER_PASSWORD is missing or empty (required when OPENCODE_URL is set)")
		}
	}
	return nil
}

// ValidateOpenCodeURL: OpenCode may only be addressed locally at
// 127.0.0.1:4096 (or ::1/localhost:4096). No
// other host, no other port, no path/query/userinfo. That way the
// bridge cannot point at other host services as an SSRF proxy.
func ValidateOpenCodeURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return fmt.Errorf("OPENCODE_URL invalid: %q (expected http://127.0.0.1:4096)", raw)
	}
	if u.User != nil {
		return errors.New("OPENCODE_URL must not contain credentials (password only via OPENCODE_SERVER_PASSWORD)")
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("OPENCODE_URL must not contain a path/query/fragment")
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return fmt.Errorf("OPENCODE_URL host must be loopback (127.0.0.1/::1/localhost), not %q", host)
	}
	if u.Port() != "4096" {
		return fmt.Errorf("OPENCODE_URL port must be 4096, not %q", u.Port())
	}
	return nil
}

// ValidateBindHost: the bridge listens on loopback only.
// Tailnet access arises only via Tailscale Serve (external HTTPS 443,
// internal proxy to 127.0.0.1:8787), never directly on a LAN,
// Tailscale or 0.0.0.0 address and never via Funnel.
func ValidateBindHost(host string) error {
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("BRIDGE_HOST is not an IP/localhost: %q", host)
	}
	if ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("BRIDGE_HOST %s is not loopback (only 127.0.0.1/::1/localhost; tailnet via Tailscale Serve)", host)
}

// QueueOptions returns the queue resource limits with
// default values for unset (0) fields.
func (c *Config) QueueOptions() QueueOptions {
	return QueueOptions{
		MaxActiveItems:      c.MaxQueueItems,
		MaxStoredItems:      c.MaxStoredQueueItems,
		MaxLogBytes:         c.MaxQueueLogBytes,
		DeadLetterRetention: c.DeadLetterRetention,
		DoneRetention:       c.DoneRetention,
	}
}

// NoncePath: persistent nonce file. The default is next to the
// queue file in the same dedicated volume; with a :memory: queue
// there is no persistence (tests only).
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

// ValidateMuseBearerToken: mandatory, fail-closed. At least 43 characters
// of base64url/hex alphabet equals >=32 bytes of random entropy when generated as
// documented (openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'
// or openssl rand -hex 32). Entropy itself cannot be measured; length,
// alphabet and distinctness are enforced. The value never appears in errors.
func ValidateMuseBearerToken(tok string) error {
	if len(tok) < 43 || len(tok) > 512 {
		return errors.New("BRIDGE_MUSE_BEARER_TOKEN is missing or too short (at least 43 characters, >=32 random bytes, see .env.example)")
	}
	for _, r := range tok {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
		if !ok {
			return errors.New("BRIDGE_MUSE_BEARER_TOKEN invalid format (only A-Za-z0-9_- , base64url/hex without padding)")
		}
	}
	return nil
}

// Default metadata of every prompt (like the OpenCode web UI),
// overridable via env, never hardcoded in the prompt path.
const (
	DefaultOpenCodeAgent      = "build"
	DefaultOpenCodeProviderID = "opencode"
	DefaultOpenCodeModelID    = "muse-ember-1.1-free"
)

// ValidateOpenCodeMetadata: empty values mean default values
// (existing configurations without the new env variables keep
// running). Set values must be simple identifiers: no
// whitespace/control characters, bounded length, so nothing can be smuggled
// into the prompt payload.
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
			return fmt.Errorf("%s invalid (max 128 characters, no whitespace)", f.name)
		}
		for _, r := range f.val {
			ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
				r == '-' || r == '_' || r == '.' || r == ':' || r == '/'
			if !ok {
				return fmt.Errorf("%s invalid format (only A-Za-z0-9._:/-)", f.name)
			}
		}
	}
	return nil
}
