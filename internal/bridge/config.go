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
	Host           string // Standard 127.0.0.1; Tailscale-IP erlaubt
	Port           int
	AllowAnyBind   bool // nur im Container (Port wird auf 127.0.0.1 publiziert)
	HMACSecret     string
	DBPath         string
	OpenCodeURL    string // leer = nur Queue, kein Forwarding
	OpenCodeUser   string
	OpenCodePass   string
	MaxBodyBytes   int64
	MaxQueueItems  int
	MaxAttempts    int
	ReplayWindow   time.Duration
	RatePerMinute  int
	WorkerInterval time.Duration
	OpenCodeWait   bool // synchron zustellen statt Worker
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
	cfg := &Config{
		Host:           envOr("BRIDGE_HOST", "127.0.0.1"),
		Port:           port,
		AllowAnyBind:   os.Getenv("BRIDGE_ALLOW_ANY_BIND") == "1",
		HMACSecret:     os.Getenv("BRIDGE_HMAC_SECRET"),
		DBPath:         envOr("BRIDGE_DB", "/data/bridge-queue.jsonl"),
		OpenCodeURL:    strings.TrimRight(strings.TrimSpace(os.Getenv("OPENCODE_URL")), "/"),
		OpenCodeUser:   envOr("OPENCODE_SERVER_USERNAME", "opencode"),
		OpenCodePass:   os.Getenv("OPENCODE_SERVER_PASSWORD"),
		MaxBodyBytes:   int64(maxBody),
		MaxQueueItems:  maxItems,
		MaxAttempts:    maxAttempts,
		ReplayWindow:   5 * time.Minute,
		RatePerMinute:  rate,
		WorkerInterval: 2 * time.Second,
		OpenCodeWait:   os.Getenv("BRIDGE_OPENCODE_WAIT") == "1",
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	if len(c.HMACSecret) < 32 {
		return errors.New("BRIDGE_HMAC_SECRET fehlt oder zu kurz (mind. 32 Zeichen, siehe .env.example)")
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("BRIDGE_PORT ungueltig: %d", c.Port)
	}
	if c.MaxBodyBytes < 1024 || c.MaxBodyBytes > 16*1024*1024 {
		return fmt.Errorf("BRIDGE_MAX_BODY_BYTES ausserhalb 1KiB..16MiB: %d", c.MaxBodyBytes)
	}
	if err := ValidateBindHost(c.Host, c.AllowAnyBind); err != nil {
		return err
	}
	if c.OpenCodeURL != "" {
		u, err := url.Parse(c.OpenCodeURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("OPENCODE_URL ungueltig: %q", c.OpenCodeURL)
		}
		if u.User != nil {
			return errors.New("OPENCODE_URL darf keine Zugangsdaten enthalten (Passwort nur ueber OPENCODE_SERVER_PASSWORD)")
		}
	}
	return nil
}

// ValidateBindHost: Bridge darf nur auf Loopback oder Tailscale-Adressen
// (CGNAT 100.64.0.0/10 bzw. Tailscale-IPv6 fd7a:115c:a1e0::/48) lauschen.
// 0.0.0.0 nur mit ausdruecklichem BRIDGE_ALLOW_ANY_BIND=1 (Docker-Container,
// dessen Port nur auf 127.0.0.1 des Hosts publiziert wird).
func ValidateBindHost(host string, allowAny bool) error {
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
	if ip.IsUnspecified() {
		if allowAny {
			return nil
		}
		return errors.New("BRIDGE_HOST=0.0.0.0 verboten (nur localhost/Tailscale; im Container BRIDGE_ALLOW_ANY_BIND=1 setzen)")
	}
	if isTailscaleIP(ip) {
		return nil
	}
	return fmt.Errorf("BRIDGE_HOST %s ist weder Loopback noch Tailscale-IP", host)
}

func isTailscaleIP(ip net.IP) bool {
	if ip4 := ip.To4(); ip4 != nil {
		// 100.64.0.0/10
		return ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
	}
	// fd7a:115c:a1e0::/48
	return len(ip) == net.IPv6len && ip[0] == 0xfd && ip[1] == 0x7a && ip[2] == 0x11 && ip[3] == 0x5c && ip[4] == 0xa1 && ip[5] == 0xe0
}

func (c *Config) Addr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}
