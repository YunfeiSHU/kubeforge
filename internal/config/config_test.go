package config

import (
	"os"
	"path/filepath"
	"testing"
)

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

func TestLoadKeepsMinimalWorkspaceConfigWithoutSandbox(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("server:\n  env: development\nworkspace:\n  dir: ./custom-workspace\n"), 0o644); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Workspace.Dir != "./custom-workspace" {
		t.Fatalf("expected workspace.dir from config, got %q", cfg.Workspace.Dir)
	}
	if cfg.Server.Env != "development" {
		t.Fatalf("expected default server env development, got %q", cfg.Server.Env)
	}
}
