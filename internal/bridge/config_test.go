package bridge

import (
	"strings"
	"testing"
	"time"
)

func TestValidateBindHost(t *testing.T) {
	ok := []string{"127.0.0.1", "::1", "localhost"}
	for _, h := range ok {
		if err := ValidateBindHost(h); err != nil {
			t.Errorf("%s sollte erlaubt sein: %v", h, err)
		}
	}
	blocked := []string{"0.0.0.0", "::", "192.168.1.50", "8.8.8.8", "100.64.0.1", "100.127.255.254", "fd7a:115c:a1e0::1", "example.com", ""}
	for _, h := range blocked {
		if err := ValidateBindHost(h); err == nil {
			t.Errorf("%s sollte verboten sein", h)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	base := func() *Config {
		return &Config{Host: "127.0.0.1", Port: 8787, ClaudeSecret: testSecret, OpenCodeSecret: testOpenCodeSecret, MuseBearerToken: testMuseBearerToken, MaxBodyBytes: 1024, MaxQueueItems: 100, MaxAttempts: 3, RatePerMinute: 120}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	c := base()
	c.ClaudeSecret = "zu-kurz"
	if err := c.Validate(); err == nil {
		t.Fatal("kurzes Secret akzeptiert")
	}
	c = base()
	c.OpenCodeURL = "http://user:pass@127.0.0.1:4096"
	if err := c.Validate(); err == nil {
		t.Fatal("Zugangsdaten in OPENCODE_URL akzeptiert")
	}
	c = base()
	c.OpenCodeURL = "ftp://127.0.0.1"
	if err := c.Validate(); err == nil {
		t.Fatal("ftp-URL akzeptiert")
	}
	c = base()
	c.Port = 70000
	if err := c.Validate(); err == nil {
		t.Fatal("ungueltiger Port akzeptiert")
	}
}

// OPENCODE_URL gesetzt => OPENCODE_SERVER_PASSWORD Pflicht. Fehlend
// oder leer verweigert den Start, vorhanden ist ok, ohne URL ist
// kein Passwort noetig (reiner Queue-Betrieb).
func TestOpenCodePasswordRequiredWithURL(t *testing.T) {
	base := func() *Config {
		return &Config{Host: "127.0.0.1", Port: 8787, ClaudeSecret: testSecret, OpenCodeSecret: testOpenCodeSecret, MuseBearerToken: testMuseBearerToken, MaxBodyBytes: 1024, MaxQueueItems: 100, MaxAttempts: 3, RatePerMinute: 120, OpenCodeURL: "http://127.0.0.1:4096"}
	}
	for _, pass := range []string{"", "   "} {
		c := base()
		c.OpenCodePass = pass
		err := c.Validate()
		if err == nil {
			t.Fatalf("OPENCODE_URL ohne Passwort (%q) akzeptiert", pass)
		}
		if !strings.Contains(err.Error(), "OPENCODE_SERVER_PASSWORD") {
			t.Fatalf("Fehlermeldung nennt Variable nicht: %v", err)
		}
	}
	c := base()
	c.OpenCodePass = "test-passwort-marker"
	if err := c.Validate(); err != nil {
		t.Fatalf("mit Passwort abgelehnt: %v", err)
	}
	c = base()
	c.OpenCodeURL = ""
	c.OpenCodePass = ""
	if err := c.Validate(); err != nil {
		t.Fatalf("Queue-Betrieb ohne URL/Passwort abgelehnt: %v", err)
	}
}

func TestLoadConfigFromEnv(t *testing.T) {
	t.Setenv("BRIDGE_MUSE_HMAC_SECRET", testSecret)
	t.Setenv("BRIDGE_OPENCODE_HMAC_SECRET", testOpenCodeSecret)
	t.Setenv("BRIDGE_MUSE_BEARER_TOKEN", testMuseBearerToken)
	t.Setenv("BRIDGE_HOST", "127.0.0.1")
	t.Setenv("OPENCODE_URL", "http://127.0.0.1:4096/")
	t.Setenv("OPENCODE_SERVER_PASSWORD", "test-passwort")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || cfg.OpenCodeURL != "http://127.0.0.1:4096" {
		t.Fatalf("Config falsch: %+v", cfg)
	}
}

// LoadConfig verweigert den Start, wenn OPENCODE_URL gesetzt, aber
// kein Passwort in der Umgebung ist.
func TestLoadConfigRejectsURLWithoutPassword(t *testing.T) {
	t.Setenv("BRIDGE_MUSE_HMAC_SECRET", testSecret)
	t.Setenv("BRIDGE_OPENCODE_HMAC_SECRET", testOpenCodeSecret)
	t.Setenv("BRIDGE_MUSE_BEARER_TOKEN", testMuseBearerToken)
	t.Setenv("OPENCODE_URL", "http://127.0.0.1:4096")
	t.Setenv("OPENCODE_SERVER_PASSWORD", "")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("LoadConfig ohne OpenCode-Passwort akzeptiert")
	}
}

// Ressourcenbegrenzung: ungueltige Kombinationen werden abgelehnt,
// Defaults kommen aus der Umgebung.
func TestConfigQueueResourceLimits(t *testing.T) {
	base := func() *Config {
		return &Config{Host: "127.0.0.1", Port: 8787, ClaudeSecret: testSecret, OpenCodeSecret: testOpenCodeSecret, MuseBearerToken: testMuseBearerToken, MaxBodyBytes: 1024, MaxQueueItems: 100, MaxAttempts: 3, RatePerMinute: 120}
	}
	c := base()
	c.MaxStoredQueueItems = 50 // kleiner als aktive Grenze
	if err := c.Validate(); err == nil {
		t.Fatal("MaxStored < MaxQueueItems akzeptiert")
	}
	c = base()
	c.MaxQueueLogBytes = 1024 // zu klein
	if err := c.Validate(); err == nil {
		t.Fatal("zu kleine Log-Grenze akzeptiert")
	}
	c = base()
	c.MaxStoredQueueItems = 20000
	c.MaxQueueLogBytes = 64 * 1024 * 1024
	c.DeadLetterRetention = 30 * 24 * time.Hour
	if err := c.Validate(); err != nil {
		t.Fatalf("gueltige Grenzen abgelehnt: %v", err)
	}
	t.Setenv("BRIDGE_MUSE_HMAC_SECRET", testSecret)
	t.Setenv("BRIDGE_OPENCODE_HMAC_SECRET", testOpenCodeSecret)
	t.Setenv("BRIDGE_MUSE_BEARER_TOKEN", testMuseBearerToken)
	t.Setenv("OPENCODE_URL", "")
	t.Setenv("BRIDGE_MAX_STORED_QUEUE_ITEMS", "12345")
	t.Setenv("BRIDGE_MAX_QUEUE_LOG_BYTES", "33554432")
	t.Setenv("BRIDGE_DEAD_LETTER_RETENTION_DAYS", "14")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxStoredQueueItems != 12345 || cfg.MaxQueueLogBytes != 33554432 {
		t.Fatalf("Env-Grenzen falsch: %+v", cfg)
	}
	if cfg.DeadLetterRetention != 14*24*time.Hour {
		t.Fatalf("Dead-Letter-Retention falsch: %v", cfg.DeadLetterRetention)
	}
	if cfg.NoncePath() != cfg.DBPath+".nonces.jsonl" {
		t.Fatalf("Nonce-Pfad falsch: %s", cfg.NoncePath())
	}
}
