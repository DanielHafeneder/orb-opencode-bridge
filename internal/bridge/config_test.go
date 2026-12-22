package bridge

import "testing"

func TestValidateBindHost(t *testing.T) {
	ok := []string{"127.0.0.1", "::1", "localhost", "100.64.0.1", "100.127.255.254", "fd7a:115c:a1e0::1"}
	for _, h := range ok {
		if err := ValidateBindHost(h, false); err != nil {
			t.Errorf("%s sollte erlaubt sein: %v", h, err)
		}
	}
	blocked := []string{"0.0.0.0", "::", "192.168.1.50", "8.8.8.8", "100.63.0.1", "100.128.0.1", "example.com", ""}
	for _, h := range blocked {
		if err := ValidateBindHost(h, false); err == nil {
			t.Errorf("%s sollte verboten sein", h)
		}
	}
	// Container-Ausnahme nur ausdruecklich.
	if err := ValidateBindHost("0.0.0.0", true); err != nil {
		t.Errorf("0.0.0.0 mit AllowAny sollte gehen: %v", err)
	}
}

func TestConfigValidate(t *testing.T) {
	base := func() *Config {
		return &Config{Host: "127.0.0.1", Port: 8787, HMACSecret: testSecret, MaxBodyBytes: 1024}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	c := base()
	c.HMACSecret = "zu-kurz"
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
	t.Setenv("BRIDGE_HMAC_SECRET", testSecret)
	t.Setenv("BRIDGE_HOST", "100.100.1.2")
	t.Setenv("OPENCODE_URL", "http://127.0.0.1:4096/")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "100.100.1.2" || cfg.OpenCodeURL != "http://127.0.0.1:4096" {
		t.Fatalf("Config falsch: %+v", cfg)
	}
}
