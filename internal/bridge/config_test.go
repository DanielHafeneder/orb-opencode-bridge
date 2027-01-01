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
			t.Errorf("%s should be allowed: %v", h, err)
		}
	}
	blocked := []string{"0.0.0.0", "::", "192.168.1.50", "8.8.8.8", "100.64.0.1", "100.127.255.254", "fd7a:115c:a1e0::1", "example.com", ""}
	for _, h := range blocked {
		if err := ValidateBindHost(h); err == nil {
			t.Errorf("%s should be blocked", h)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	base := func() *Config {
		cfg := testConfig()
		cfg.MaxBodyBytes = 1024
		cfg.MaxQueueItems = 100
		cfg.MaxAttempts = 3
		cfg.RatePerMinute = 120
		return cfg
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	c := base()
	c.MuseSecret = "too-short"
	if err := c.Validate(); err == nil {
		t.Fatal("short secret accepted")
	}
	c = base()
	c.OpenCodeURL = "http://user:pass@127.0.0.1:4096"
	if err := c.Validate(); err == nil {
		t.Fatal("credentials in OPENCODE_URL accepted")
	}
	c = base()
	c.OpenCodeURL = "ftp://127.0.0.1"
	if err := c.Validate(); err == nil {
		t.Fatal("ftp URL accepted")
	}
	c = base()
	c.Port = 70000
	if err := c.Validate(); err == nil {
		t.Fatal("invalid port accepted")
	}
}

// OPENCODE_URL set => OPENCODE_SERVER_PASSWORD required. Missing
// or empty refuses startup, present is ok, without a URL
// no password is needed (queue-only operation).
func TestOpenCodePasswordRequiredWithURL(t *testing.T) {
	base := func() *Config {
		cfg := testConfig()
		cfg.OpenCodeURL = "http://127.0.0.1:4096"
		cfg.MaxBodyBytes = 1024
		cfg.MaxQueueItems = 100
		cfg.MaxAttempts = 3
		cfg.RatePerMinute = 120
		return cfg
	}
	for _, pass := range []string{"", "   "} {
		c := base()
		c.OpenCodePass = pass
		err := c.Validate()
		if err == nil {
			t.Fatalf("OPENCODE_URL without password (%q) accepted", pass)
		}
		if !strings.Contains(err.Error(), "OPENCODE_SERVER_PASSWORD") {
			t.Fatalf("error message does not name the variable: %v", err)
		}
	}
	c := base()
	c.OpenCodePass = "test-password-marker"
	if err := c.Validate(); err != nil {
		t.Fatalf("rejected with password: %v", err)
	}
	c = base()
	c.OpenCodeURL = ""
	c.OpenCodePass = ""
	if err := c.Validate(); err != nil {
		t.Fatalf("queue operation without URL/password rejected: %v", err)
	}
}

func TestLoadConfigFromEnv(t *testing.T) {
	t.Setenv("BRIDGE_MUSE_HMAC_SECRET", testSecret)
	t.Setenv("BRIDGE_OPENCODE_HMAC_SECRET", testOpenCodeSecret)
	t.Setenv("BRIDGE_MUSE_BEARER_TOKEN", testMuseBearerToken)
	t.Setenv("BRIDGE_HOST", "127.0.0.1")
	t.Setenv("OPENCODE_URL", "http://127.0.0.1:4096/")
	t.Setenv("OPENCODE_SERVER_PASSWORD", "test-password")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || cfg.OpenCodeURL != "http://127.0.0.1:4096" {
		t.Fatalf("config wrong: %+v", cfg)
	}
}

// LoadConfig refuses startup when OPENCODE_URL is set but
// no password is in the environment.
func TestLoadConfigRejectsURLWithoutPassword(t *testing.T) {
	t.Setenv("BRIDGE_MUSE_HMAC_SECRET", testSecret)
	t.Setenv("BRIDGE_OPENCODE_HMAC_SECRET", testOpenCodeSecret)
	t.Setenv("BRIDGE_MUSE_BEARER_TOKEN", testMuseBearerToken)
	t.Setenv("OPENCODE_URL", "http://127.0.0.1:4096")
	t.Setenv("OPENCODE_SERVER_PASSWORD", "")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("LoadConfig without OpenCode password accepted")
	}
}

// Resource limits: invalid combinations are rejected,
// defaults come from the environment.
func TestConfigQueueResourceLimits(t *testing.T) {
	base := func() *Config {
		cfg := testConfig()
		cfg.MaxBodyBytes = 1024
		cfg.MaxQueueItems = 100
		cfg.MaxAttempts = 3
		cfg.RatePerMinute = 120
		return cfg
	}
	c := base()
	c.MaxStoredQueueItems = 50 // smaller than the active limit
	if err := c.Validate(); err == nil {
		t.Fatal("MaxStored < MaxQueueItems accepted")
	}
	c = base()
	c.MaxQueueLogBytes = 1024 // too small
	if err := c.Validate(); err == nil {
		t.Fatal("too small log limit accepted")
	}
	c = base()
	c.MaxStoredQueueItems = 20000
	c.MaxQueueLogBytes = 64 * 1024 * 1024
	c.DeadLetterRetention = 30 * 24 * time.Hour
	if err := c.Validate(); err != nil {
		t.Fatalf("valid limits rejected: %v", err)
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
		t.Fatalf("env limits wrong: %+v", cfg)
	}
	if cfg.DeadLetterRetention != 14*24*time.Hour {
		t.Fatalf("dead-letter retention wrong: %v", cfg.DeadLetterRetention)
	}
	if cfg.NoncePath() != cfg.DBPath+".nonces.jsonl" {
		t.Fatalf("nonce path wrong: %s", cfg.NoncePath())
	}
}
