package bridge

import "testing"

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
		return &Config{Host: "127.0.0.1", Port: 8787, ClaudeSecret: testSecret, OpenCodeSecret: testOpenCodeSecret, MaxBodyBytes: 1024, MaxQueueItems: 100, MaxAttempts: 3, RatePerMinute: 120}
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

func TestLoadConfigFromEnv(t *testing.T) {
	t.Setenv("BRIDGE_CLAUDE_HMAC_SECRET", testSecret)
	t.Setenv("BRIDGE_OPENCODE_HMAC_SECRET", testOpenCodeSecret)
	t.Setenv("BRIDGE_HOST", "127.0.0.1")
	t.Setenv("OPENCODE_URL", "http://127.0.0.1:4096/")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || cfg.OpenCodeURL != "http://127.0.0.1:4096" {
		t.Fatalf("Config falsch: %+v", cfg)
	}
}
