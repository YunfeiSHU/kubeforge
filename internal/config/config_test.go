package config

import "testing"

func TestConfigValidateProductionFailFast(t *testing.T) {
	cfg := &Config{
		Server: ServerConfig{Env: "production"},
		Security: SecurityConfig{
			EncryptionKey: DefaultDevEncryptionKey,
			APIToken:      "prod-token-123456",
		},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected production with default encryption key to fail validation")
	}

	cfg.Security.EncryptionKey = "a-real-production-secret-key-at-least-32-chars"
	cfg.Security.APIToken = ""
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected production with empty api_token to fail validation")
	}

	cfg.Security.APIToken = "prod-token-123456"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid production config to pass, got: %v", err)
	}
}
