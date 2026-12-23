package config

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/viper"
)

type Config struct {
	Server    ServerConfig    `mapstructure:"server"`
	Database  DatabaseConfig  `mapstructure:"database"`
	LLM       LLMConfig       `mapstructure:"llm"`
	RAG       RAGConfig       `mapstructure:"rag"`
	Agent     AgentConfig     `mapstructure:"agent"`
	Security  SecurityConfig  `mapstructure:"security"`
	Workspace WorkspaceConfig `mapstructure:"workspace"`
	Telemetry TelemetryConfig `mapstructure:"telemetry"`
	MCPClient MCPClientConfig `mapstructure:"mcp_client"`
}

type ServerConfig struct {
	Host               string   `mapstructure:"host"`
	Port               int      `mapstructure:"port"`
	Env                string   `mapstructure:"env"`
	CORSAllowedOrigins []string `mapstructure:"cors_allowed_origins"`
}

func (s ServerConfig) Addr() string {
	return fmt.Sprintf("%s:%d", s.Host, s.Port)
}

type DatabaseConfig struct {
	Driver string `mapstructure:"driver"` // sqlite | postgres
	DSN    string `mapstructure:"dsn"`
}

type LLMConfig struct {
	BaseURL        string  `mapstructure:"base_url"`
	APIKey         string  `mapstructure:"api_key"`
	Model          string  `mapstructure:"model"`
	EmbeddingModel string  `mapstructure:"embedding_model"`
	Temperature    float64 `mapstructure:"temperature"`
	TimeoutSeconds int     `mapstructure:"timeout_seconds"`
}

type RAGConfig struct {
	BaseURL        string `mapstructure:"base_url"`
	APIKey         string `mapstructure:"api_key"`
	EmbeddingModel string `mapstructure:"embedding_model"`
	RerankModel    string `mapstructure:"rerank_model"`
	TimeoutSeconds int    `mapstructure:"timeout_seconds"`
}

type AgentConfig struct {
	MaxIterations int `mapstructure:"max_iterations"`
}

const DefaultDevEncryptionKey = "dev-only-change-me-in-production-32b"

type SecurityConfig struct {
	EncryptionKey  string `mapstructure:"encryption_key"`
	AllowProdWrite bool   `mapstructure:"allow_prod_write"`
	APIToken       string `mapstructure:"api_token"`
}

type WorkspaceConfig struct {
	Dir string `mapstructure:"dir"`
}

// TelemetryConfig configures OTel GenAI tracing and optional OTLP HTTP export.
type TelemetryConfig struct {
	Enabled      bool   `mapstructure:"enabled"`
	ServiceName  string `mapstructure:"service_name"`
	OTLPEndpoint string `mapstructure:"otlp_endpoint"`
	Insecure     bool   `mapstructure:"insecure"`
}

// MCPClientConfig configures the optional read-only MCP client manager.
type MCPClientConfig struct {
	ConfigFile string `mapstructure:"config_file"`
}

const (
	DefaultTelemetryServiceName = "kubeforge-incident-agent"
	DefaultMCPConfigFile        = "mcp.yaml"
)

func Load(configPath string) (*Config, error) {
	// Auto-load local .env if present (OS env vars take precedence).
	loadDotEnv(".env")

	v := viper.New()

	// Defaults
	v.SetDefault("server.host", "127.0.0.1")
	v.SetDefault("server.port", 8080)
	v.SetDefault("server.env", "development")
	v.SetDefault("server.cors_allowed_origins", []string{
		"http://localhost:5173",
		"http://127.0.0.1:5173",
		"http://localhost:8080",
		"http://127.0.0.1:8080",
	})
	v.SetDefault("database.driver", "sqlite")
	v.SetDefault("database.dsn", "data/kubeforge.db")
	v.SetDefault("llm.base_url", "https://api.openai.com/v1")
	v.SetDefault("llm.model", "gpt-4o")
	v.SetDefault("llm.temperature", 0.2)
	v.SetDefault("llm.timeout_seconds", 120)
	v.SetDefault("rag.timeout_seconds", 30)
	v.SetDefault("agent.max_iterations", 15)
	v.SetDefault("security.encryption_key", DefaultDevEncryptionKey)
	v.SetDefault("security.allow_prod_write", false)
	v.SetDefault("security.api_token", "")
	v.SetDefault("workspace.dir", "./workspace")
	v.SetDefault("telemetry.enabled", true)
	v.SetDefault("telemetry.service_name", DefaultTelemetryServiceName)
	v.SetDefault("telemetry.otlp_endpoint", "")
	v.SetDefault("telemetry.insecure", false)
	v.SetDefault("mcp_client.config_file", DefaultMCPConfigFile)

	if configPath != "" {
		v.SetConfigFile(configPath)
	} else {
		v.SetConfigName("config")
		v.SetConfigType("yaml")
		v.AddConfigPath(".")
	}

	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok && configPath != "" {
			return nil, fmt.Errorf("read config: %w", err)
		}
	}

	// Environment variable overrides: KF_SERVER_PORT, KF_LLM_API_KEY, etc.
	v.SetEnvPrefix("KF")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	// Map convenience env aliases from .env.example
	_ = v.BindEnv("database.driver", "KF_DB_DRIVER")
	_ = v.BindEnv("database.dsn", "KF_DB_DSN")
	_ = v.BindEnv("server.env", "KF_ENV")
	_ = v.BindEnv("llm.base_url", "KF_LLM_BASE_URL")
	_ = v.BindEnv("llm.api_key", "KF_LLM_API_KEY")
	_ = v.BindEnv("llm.model", "KF_LLM_MODEL")
	_ = v.BindEnv("llm.embedding_model", "KF_EMBEDDING_MODEL")
	_ = v.BindEnv("llm.temperature", "KF_LLM_TEMPERATURE")
	_ = v.BindEnv("rag.base_url", "KF_RAG_BASE_URL")
	_ = v.BindEnv("rag.api_key", "KF_RAG_API_KEY")
	_ = v.BindEnv("rag.embedding_model", "KF_RAG_EMBEDDING_MODEL", "KF_EMBEDDING_MODEL")
	_ = v.BindEnv("rag.rerank_model", "KF_RAG_RERANK_MODEL", "KF_RERANK_MODEL")
	_ = v.BindEnv("rag.timeout_seconds", "KF_RAG_TIMEOUT_SECONDS")
	_ = v.BindEnv("security.api_token", "KF_SECURITY_API_TOKEN")
	_ = v.BindEnv("security.encryption_key", "KF_SECURITY_ENCRYPTION_KEY")
	_ = v.BindEnv("telemetry.enabled", "KF_TELEMETRY_ENABLED")
	_ = v.BindEnv("telemetry.service_name", "KF_TELEMETRY_SERVICE_NAME")
	_ = v.BindEnv("telemetry.otlp_endpoint", "KF_TELEMETRY_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_ENDPOINT")
	_ = v.BindEnv("telemetry.insecure", "KF_TELEMETRY_INSECURE")
	_ = v.BindEnv("mcp_client.config_file", "KF_MCP_CLIENT_CONFIG_FILE", "KF_MCP_CONFIG")

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate enforces fail-fast security invariants in production environments.
func (c *Config) Validate() error {
	if strings.EqualFold(strings.TrimSpace(c.Server.Env), "production") {
		key := strings.TrimSpace(c.Security.EncryptionKey)
		if key == "" || key == DefaultDevEncryptionKey || len(key) < 32 {
			return fmt.Errorf("production security violation: security.encryption_key (KF_SECURITY_ENCRYPTION_KEY) must be a non-default secret of at least 32 characters")
		}
		if strings.TrimSpace(c.Security.APIToken) == "" {
			return fmt.Errorf("production security violation: security.api_token (KF_SECURITY_API_TOKEN) must be configured in production")
		}
	}
	return nil
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, val)
		}
	}
}
