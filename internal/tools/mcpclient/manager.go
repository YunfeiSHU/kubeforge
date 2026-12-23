// Package mcpclient loads optional read-only MCP tool servers from mcp.yaml,
// discovers their tools through the official mcp-go client and exposes them as
// KubeForge L0 tools registered in the shared tools.Registry.
package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	einomcp "github.com/cloudwego/eino-ext/components/tool/mcp"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	"gopkg.in/yaml.v3"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

const (
	defaultTimeoutSeconds = 15
	clientName            = "kubeforge-mcp-client"
	clientVersion         = "0.4.0"
)

// Config is the mcp.yaml document.
type Config struct {
	Servers []ServerConfig `yaml:"servers"`
}

// ServerConfig describes one external MCP server.
type ServerConfig struct {
	Name           string            `yaml:"name"`
	Transport      string            `yaml:"transport"` // stdio | http
	URL            string            `yaml:"url"`
	Command        string            `yaml:"command"`
	Args           []string          `yaml:"args"`
	Headers        map[string]string `yaml:"headers"`
	ReadOnlyOnly   *bool             `yaml:"read_only_only"`
	AllowedTools   []string          `yaml:"allowed_tools"`
	TimeoutSeconds int               `yaml:"timeout_seconds"`
}

// ReadOnlyOnlyEnabled returns read_only_only, defaulting to true when omitted.
func (s ServerConfig) ReadOnlyOnlyEnabled() bool {
	if s.ReadOnlyOnly == nil {
		return true
	}
	return *s.ReadOnlyOnly
}

// Timeout returns the configured per-server timeout, defaulting to 15 seconds.
func (s ServerConfig) Timeout() time.Duration {
	secs := s.TimeoutSeconds
	if secs <= 0 {
		secs = defaultTimeoutSeconds
	}
	return time.Duration(secs) * time.Second
}

// LoadConfig reads and parses an mcp.yaml file, expanding ${ENV} references.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseConfig(raw)
}

// ParseConfig parses mcp.yaml bytes, expanding ${ENV} references in server fields.
func ParseConfig(raw []byte) (*Config, error) {
	var cfg Config
	if len(strings.TrimSpace(string(raw))) == 0 {
		return &cfg, nil
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse mcp config: %w", err)
	}
	for i := range cfg.Servers {
		srv := &cfg.Servers[i]
		srv.Name = strings.TrimSpace(srv.Name)
		srv.Transport = strings.ToLower(strings.TrimSpace(srv.Transport))
		srv.URL = strings.TrimSpace(os.ExpandEnv(srv.URL))
		srv.Command = strings.TrimSpace(os.ExpandEnv(srv.Command))
		if len(srv.Args) > 0 {
			args := make([]string, len(srv.Args))
			for j, a := range srv.Args {
				args[j] = os.ExpandEnv(a)
			}
			srv.Args = args
		}
		if len(srv.Headers) > 0 {
			headers := make(map[string]string, len(srv.Headers))
			for k, v := range srv.Headers {
				headers[k] = os.ExpandEnv(v)
			}
			srv.Headers = headers
		}
		if len(srv.AllowedTools) > 0 {
			allowed := make([]string, 0, len(srv.AllowedTools))
			for _, name := range srv.AllowedTools {
				if trimmed := strings.TrimSpace(name); trimmed != "" {
					allowed = append(allowed, trimmed)
				}
			}
			srv.AllowedTools = allowed
		}
	}
	return &cfg, nil
}

var writeToolVerbs = map[string]struct{}{
	"delete": {},
	"apply":  {},
	"patch":  {},
	"create": {},
	"update": {},
	"exec":   {},
	"scale":  {},
	"drain":  {},
	"cordon": {},
	"write":  {},
	"put":    {},
	"post":   {},
	"drop":   {},
}

// IsWriteToolName reports whether a tool name contains a mutating verb token.
// Tokens are split on non-alphanumeric characters and camelCase boundaries so
// names like "delete_pod", "apply_manifest" and "updateDeployment" are blocked
// while "query_instant" and "postgres_metrics" remain allowed.
func IsWriteToolName(name string) bool {
	for _, tok := range splitToolNameTokens(name) {
		if _, blocked := writeToolVerbs[tok]; blocked {
			return true
		}
	}
	return false
}

func splitToolNameTokens(name string) []string {
	var (
		tokens []string
		b      strings.Builder
		prev   rune
		has    bool
	)
	flush := func() {
		if b.Len() > 0 {
			tokens = append(tokens, b.String())
			b.Reset()
		}
		has = false
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			prev = r
			continue
		}
		if unicode.IsUpper(r) && has && unicode.IsLower(prev) {
			flush()
		}
		b.WriteRune(unicode.ToLower(r))
		prev = r
		has = true
	}
	flush()
	return tokens
}

// Manager owns all initialized MCP clients and the tools registered from them.
type Manager struct {
	mu       sync.Mutex
	registry *tools.Registry
	logger   *slog.Logger
	clients  []io.Closer
	tools    []tools.Tool
	closed   bool
}

// NewManager loads mcp.yaml, connects to each configured server, discovers
// read-only tools and registers them into registry as mcp__<server>__<tool>.
// A missing config file is silently skipped and yields an empty manager.
func NewManager(ctx context.Context, configPath string, registry *tools.Registry, logger *slog.Logger) (*Manager, error) {
	if logger == nil {
		logger = slog.Default()
	}
	mgr := &Manager{
		registry: registry,
		logger:   logger,
	}
	if strings.TrimSpace(configPath) == "" {
		configPath = "mcp.yaml"
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			logger.Info("mcp config not found; skipping MCP client initialization", "config_file", configPath)
			return mgr, nil
		}
		return nil, err
	}
	if registry == nil {
		return nil, fmt.Errorf("mcp client: tool registry is required")
	}
	if len(cfg.Servers) == 0 {
		logger.Info("mcp config has no servers; skipping MCP client initialization", "config_file", configPath)
		return mgr, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for _, srv := range cfg.Servers {
		if err := mgr.connectServer(ctx, srv); err != nil {
			logger.Warn("skipping MCP server after initialization error", "server", srv.Name, "error", err)
		}
	}
	return mgr, nil
}

// Tools returns the MCP-backed tools registered by this manager.
func (m *Manager) Tools() []tools.Tool {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]tools.Tool, len(m.tools))
	copy(out, m.tools)
	return out
}

// Close closes every MCP client. It is safe to call multiple times.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	clients := append([]io.Closer(nil), m.clients...)
	m.clients = nil
	m.mu.Unlock()

	var errs []error
	for _, cli := range clients {
		if cli == nil {
			continue
		}
		if err := cli.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) connectServer(ctx context.Context, srv ServerConfig) error {
	if srv.Name == "" {
		return fmt.Errorf("server name is required")
	}
	transportKind := srv.Transport
	if transportKind == "" {
		switch {
		case srv.URL != "":
			transportKind = "http"
		case srv.Command != "":
			transportKind = "stdio"
		}
	}
	timeout := srv.Timeout()
	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		cli *mcpclient.Client
		err error
	)
	switch transportKind {
	case "http":
		if srv.URL == "" {
			return fmt.Errorf("http transport requires url")
		}
		opts := []transport.StreamableHTTPCOption{
			transport.WithHTTPTimeout(timeout),
		}
		if len(srv.Headers) > 0 {
			opts = append(opts, transport.WithHTTPHeaders(srv.Headers))
		}
		cli, err = mcpclient.NewStreamableHttpClient(srv.URL, opts...)
		if err != nil {
			return fmt.Errorf("create http client: %w", err)
		}
		if err := cli.Start(connectCtx); err != nil {
			_ = cli.Close()
			return fmt.Errorf("start http client: %w", err)
		}
	case "stdio":
		if srv.Command == "" {
			return fmt.Errorf("stdio transport requires command")
		}
		cli, err = mcpclient.NewStdioMCPClient(srv.Command, os.Environ(), srv.Args...)
		if err != nil {
			return fmt.Errorf("create stdio client: %w", err)
		}
	default:
		return fmt.Errorf("unsupported transport %q", srv.Transport)
	}

	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: clientName, Version: clientVersion}
	if _, err := cli.Initialize(connectCtx, initReq); err != nil {
		_ = cli.Close()
		return fmt.Errorf("initialize MCP client: %w", err)
	}

	baseTools, err := einomcp.GetTools(connectCtx, &einomcp.Config{Cli: cli})
	if err != nil {
		_ = cli.Close()
		return fmt.Errorf("list MCP tools: %w", err)
	}

	allowed := make(map[string]struct{}, len(srv.AllowedTools))
	for _, name := range srv.AllowedTools {
		allowed[name] = struct{}{}
	}
	readOnlyOnly := srv.ReadOnlyOnlyEnabled()
	var discovered []tools.Tool
	seen := make(map[string]struct{}, len(baseTools))
	for _, bt := range baseTools {
		if bt == nil {
			continue
		}
		invokable, ok := bt.(einotool.InvokableTool)
		if !ok {
			m.logger.Warn("skipping non-invokable MCP tool", "server", srv.Name)
			continue
		}
		info, err := bt.Info(connectCtx)
		if err != nil || info == nil || strings.TrimSpace(info.Name) == "" {
			m.logger.Warn("skipping MCP tool with invalid info", "server", srv.Name, "error", err)
			continue
		}
		rawName := strings.TrimSpace(info.Name)
		if _, dup := seen[rawName]; dup {
			continue
		}
		seen[rawName] = struct{}{}
		if len(allowed) > 0 {
			if _, ok := allowed[rawName]; !ok {
				continue
			}
		}
		if readOnlyOnly && IsWriteToolName(rawName) {
			m.logger.Info("blocked mutating MCP tool by read_only_only policy", "server", srv.Name, "tool", rawName)
			continue
		}
		name := "mcp__" + srv.Name + "__" + rawName
		tool := &mcpTool{
			name:        name,
			server:      srv.Name,
			rawName:     rawName,
			description: strings.TrimSpace(info.Desc),
			parameters:  toolInfoParameters(info),
			timeout:     timeout,
			invokable:   invokable,
		}
		discovered = append(discovered, tool)
	}
	if len(discovered) == 0 {
		_ = cli.Close()
		m.logger.Info("MCP server exposed no allowed read-only tools", "server", srv.Name)
		return nil
	}
	m.mu.Lock()
	m.clients = append(m.clients, cli)
	m.tools = append(m.tools, discovered...)
	m.mu.Unlock()
	if m.registry != nil {
		for _, tool := range discovered {
			m.registry.Register(tool)
		}
	}
	return nil
}

// mcpTool adapts an Eino MCP tool to the KubeForge tools.Tool contract.
type mcpTool struct {
	name        string
	server      string
	rawName     string
	description string
	parameters  map[string]any
	timeout     time.Duration
	invokable   einotool.InvokableTool
}

var _ tools.Tool = (*mcpTool)(nil)

func (t *mcpTool) Name() string                { return t.name }
func (t *mcpTool) Description() string         { return t.description }
func (t *mcpTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *mcpTool) ParametersSchema() map[string]any {
	if t.parameters == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return t.parameters
}

func (t *mcpTool) Execute(ctx context.Context, _ *tools.ExecContext, argsJSON string) (string, error) {
	if t.invokable == nil {
		return "", fmt.Errorf("mcp tool %s: invokable tool is not initialized", t.name)
	}
	trimmed := strings.TrimSpace(argsJSON)
	if trimmed == "" {
		trimmed = "{}"
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if t.timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, t.timeout)
		defer cancel()
	}
	out, err := t.invokable.InvokableRun(callCtx, trimmed)
	if err != nil {
		return "", fmt.Errorf("mcp tool %s: %w", t.name, err)
	}
	return out, nil
}

func toolInfoParameters(info *schema.ToolInfo) map[string]any {
	fallback := map[string]any{"type": "object", "properties": map[string]any{}}
	if info == nil || info.ParamsOneOf == nil {
		return fallback
	}
	js, err := info.ParamsOneOf.ToJSONSchema()
	if err != nil || js == nil {
		return fallback
	}
	raw, err := json.Marshal(js)
	if err != nil {
		return fallback
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil || len(params) == 0 {
		return fallback
	}
	return params
}
