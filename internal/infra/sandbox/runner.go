package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/pkg/safepath"
)

// RunResult captures structured output from a sandboxed Go build/vet/test execution.
type RunResult struct {
	Command    string `json:"command"`
	WorkDir    string `json:"work_dir"`
	Driver     string `json:"driver"`
	Passed     bool   `json:"passed"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	Output     string `json:"output"`
}

// Runner executes allowlisted Go toolchain checks inside a constrained workspace directory
// (supporting both local subprocess isolation and hardened Docker container isolation).
type Runner struct {
	workspaceRoot string
	cfg           config.SandboxConfig
}

func NewRunner(workspaceDir string, cfg config.SandboxConfig) *Runner {
	if cfg.Driver == "" {
		cfg.Driver = "local"
	}
	if cfg.DockerImage == "" {
		cfg.DockerImage = "golang:1.26-alpine"
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 45
	}
	return &Runner{
		workspaceRoot: workspaceDir,
		cfg:           cfg,
	}
}

// RunGoCheck executes an allowlisted Go check ("vet", "test", "build", "fmt") in projectRelDir.
func (r *Runner) RunGoCheck(ctx context.Context, projectRelDir, action string) (*RunResult, error) {
	targetDir, cleanRel, err := r.resolveSafeDir(projectRelDir)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(targetDir, "go.mod")); err != nil {
		return nil, fmt.Errorf("%w: no go.mod found in workspace/%s", domain.ErrInvalidInput, filepath.ToSlash(cleanRel))
	}

	var goArgs []string
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "vet":
		goArgs = []string{"vet", "./..."}
	case "test", "":
		goArgs = []string{"test", "-v", "./..."}
	case "build":
		goArgs = []string{"build", "./..."}
	case "all":
		// Run vet first, then test.
		vetRes, err := r.RunGoCheck(ctx, projectRelDir, "vet")
		if err != nil {
			return nil, err
		}
		if !vetRes.Passed {
			return vetRes, nil
		}
		testRes, err := r.RunGoCheck(ctx, projectRelDir, "test")
		if err != nil {
			return nil, err
		}
		testRes.Command = "go vet ./... && go test -v ./..."
		testRes.Output = fmt.Sprintf("=== go vet ===\n%s\n=== go test ===\n%s",
			strings.TrimSpace(vetRes.Output), strings.TrimSpace(testRes.Output))
		testRes.DurationMs += vetRes.DurationMs
		return testRes, nil
	default:
		return nil, fmt.Errorf("%w: unsupported sandbox action %q (allowed: vet, test, build, all)", domain.ErrInvalidInput, action)
	}

	timeout := time.Duration(r.cfg.TimeoutSeconds) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if r.cfg.Driver == "docker" {
		dockerArgs := []string{
			"run", "--rm",
			"--cap-drop=ALL",
			"--security-opt=no-new-privileges",
			"--read-only",
			"--pids-limit=128",
			"--memory=512m",
			"--cpus=1",
			"--user", "65532:65532",
			"--tmpfs", "/tmp:rw,noexec,nosuid,size=64m",
			"-e", "HOME=/tmp",
			"-e", "GOCACHE=/tmp/gocache",
			"-e", "GOPATH=/tmp/gopath",
			"-e", "CGO_ENABLED=0",
			"-e", "GOTOOLCHAIN=local",
			"-v", fmt.Sprintf("%s:/work:ro", targetDir),
			"-w", "/work",
		}
		if !r.cfg.AllowNetwork {
			dockerArgs = append(dockerArgs, "--network=none")
		}
		dockerArgs = append(dockerArgs, r.cfg.DockerImage, "go")
		dockerArgs = append(dockerArgs, goArgs...)
		cmd = exec.CommandContext(runCtx, "docker", dockerArgs...)
	} else {
		cmd = exec.CommandContext(runCtx, "go", goArgs...)
		cmd.Dir = targetDir
		// Minimal environment allowlist: never leak KF_LLM_API_KEY, KF_SECURITY_ENCRYPTION_KEY, or host secrets.
		cmd.Env = buildSafeLocalEnv()
	}

	var outBuf limitedBuffer
	outBuf.limit = 64 * 1024
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf

	start := time.Now()
	err = cmd.Run()
	elapsed := time.Since(start).Milliseconds()

	res := &RunResult{
		Command:    "go " + strings.Join(goArgs, " "),
		WorkDir:    filepath.ToSlash(cleanRel),
		Driver:     r.cfg.Driver,
		Passed:     err == nil,
		ExitCode:   0,
		DurationMs: elapsed,
		Output:     strings.TrimSpace(outBuf.String()),
	}

	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			res.ExitCode = 124
			res.Output += "\n[sandbox timeout exceeded]"
		} else {
			res.ExitCode = 1
			res.Output += "\n" + err.Error()
		}
	}
	return res, nil
}

func (r *Runner) resolveSafeDir(relDir string) (string, string, error) {
	if strings.TrimSpace(relDir) == "" || strings.TrimSpace(relDir) == "." {
		return "", "", fmt.Errorf("%w: project_dir is required", domain.ErrInvalidInput)
	}
	target, cleanRel, err := safepath.Resolve(r.workspaceRoot, relDir, false)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", domain.ErrForbidden, err)
	}
	return target, cleanRel, nil
}

// buildSafeLocalEnv constructs a strictly allowlisted environment for local Go toolchain execution
// so untrusted test code cannot read KubeForge secrets (KF_*, AWS_*, OPENAI_*, etc.).
func buildSafeLocalEnv() []string {
	allowlist := []string{
		"PATH", "Path",
		"HOME", "USERPROFILE", "HOMEDRIVE", "HOMEPATH",
		"SystemRoot", "SYSTEMROOT", "WINDIR", "COMSPEC",
		"TEMP", "TMP", "TMPDIR", "LOCALAPPDATA", "APPDATA",
		"GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "GOPROXY", "GOSUMDB",
	}
	seen := make(map[string]bool, len(allowlist))
	env := make([]string, 0, len(allowlist)+4)
	for _, key := range allowlist {
		upper := strings.ToUpper(key)
		if seen[upper] {
			continue
		}
		if val, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+val)
			seen[upper] = true
		}
	}
	env = append(env, "CGO_ENABLED=0", "GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly")
	return env
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len() >= l.limit {
		l.truncated = true
		return len(p), nil
	}
	rem := l.limit - l.buf.Len()
	if len(p) > rem {
		_, _ = l.buf.Write(p[:rem])
		l.truncated = true
		return len(p), nil
	}
	return l.buf.Write(p)
}

func (l *limitedBuffer) String() string {
	if l.truncated {
		return l.buf.String() + "\n...[output truncated by sandbox limit]"
	}
	return l.buf.String()
}
