package application

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/sandbox"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/operator"
	"github.com/kubeforge/k8s-dev-agent/pkg/safepath"
)

type WorkspaceFileEntry struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Language string `json:"language"`
}

type WorkspaceOverview struct {
	Projects []string             `json:"projects"`
	Files    []WorkspaceFileEntry `json:"files"`
}

func (s *Service) ListWorkspace(ctx context.Context) (*WorkspaceOverview, error) {
	return s.ListWorkspaceFiltered(ctx, "")
}

func (s *Service) ListWorkspaceFiltered(ctx context.Context, prefix string) (*WorkspaceOverview, error) {
	_ = ctx
	rootAbs, err := filepath.Abs(s.workspaceDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(rootAbs, 0o755); err != nil {
		return nil, err
	}

	cleanPrefix := strings.Trim(filepath.ToSlash(strings.TrimSpace(prefix)), "/")

	overview := &WorkspaceOverview{
		Projects: []string{},
		Files:    []WorkspaceFileEntry{},
	}
	projSet := make(map[string]bool)

	_ = filepath.WalkDir(rootAbs, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(rootAbs, p)
		if err != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if cleanPrefix != "" && slashRel != cleanPrefix && !strings.HasPrefix(slashRel, cleanPrefix+"/") {
			return nil
		}
		if d.Name() == "go.mod" {
			dir := filepath.ToSlash(filepath.Dir(rel))
			if dir != "." && !projSet[dir] {
				projSet[dir] = true
				overview.Projects = append(overview.Projects, dir)
			}
		}
		info, _ := d.Info()
		var size int64
		if info != nil {
			size = info.Size()
		}
		overview.Files = append(overview.Files, WorkspaceFileEntry{
			Path:     slashRel,
			Size:     size,
			Language: detectLanguage(slashRel),
		})
		return nil
	})

	sort.Strings(overview.Projects)
	sort.Slice(overview.Files, func(i, j int) bool {
		return overview.Files[i].Path < overview.Files[j].Path
	})
	return overview, nil
}

func (s *Service) ReadWorkspaceFile(relPath string) (string, error) {
	target, err := s.resolveWorkspaceFile(relPath)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "", domain.ErrNotFound
		}
		return "", err
	}
	return string(data), nil
}

func (s *Service) WriteWorkspaceFile(relPath, content string) error {
	target, err := s.resolveWorkspaceFile(relPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, []byte(content), 0o644)
}

func (s *Service) DeleteWorkspaceFile(relPath string) error {
	target, err := s.resolveWorkspaceFile(relPath)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return domain.ErrNotFound
		}
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%w: deleting directories directly is not permitted", domain.ErrForbidden)
	}
	return os.Remove(target)
}

func (s *Service) InspectOperatorAST(projectDir string) (*operator.ASTReport, error) {
	target, err := s.resolveWorkspaceFile(projectDir)
	if err != nil {
		return nil, err
	}
	return operator.InspectProjectAST(target)
}

func (s *Service) RunSandboxGoCheck(ctx context.Context, projectDir, action string) (*sandbox.RunResult, error) {
	if s.sandboxRunner == nil {
		return nil, fmt.Errorf("sandbox runner is not configured")
	}
	return s.sandboxRunner.RunGoCheck(ctx, projectDir, action)
}

func (s *Service) resolveWorkspaceFile(relPath string) (string, error) {
	target, _, err := safepath.Resolve(s.workspaceDir, relPath, false)
	if err != nil {
		return "", fmt.Errorf("%w: %v", domain.ErrForbidden, err)
	}
	return target, nil
}

func detectLanguage(path string) string {
	switch {
	case strings.HasSuffix(path, ".go"):
		return "go"
	case strings.HasSuffix(path, ".yaml"), strings.HasSuffix(path, ".yml"):
		return "yaml"
	case strings.HasSuffix(path, ".json"):
		return "json"
	case strings.HasSuffix(path, ".md"):
		return "markdown"
	default:
		return "plaintext"
	}
}
