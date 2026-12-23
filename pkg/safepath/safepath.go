package safepath

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrPathEscape is returned when a requested path attempts to leave the allowed root directory.
var ErrPathEscape = errors.New("path escapes allowed root directory")

// Resolve validates that relPath stays strictly within rootDir, defending against
// parent-directory traversal, sibling prefix bypasses (e.g. root-evil), and symlink escapes.
// When allowRoot is true, an empty or "." relPath resolves to rootDir itself.
func Resolve(rootDir, relPath string, allowRoot bool) (string, string, error) {
	trimmed := strings.TrimSpace(relPath)
	cleanRel := filepath.Clean(trimmed)
	if cleanRel == "." {
		cleanRel = ""
	}
	if cleanRel == "" {
		if !allowRoot {
			return "", "", fmt.Errorf("%w: relative path is required", ErrPathEscape)
		}
	} else {
		if filepath.IsAbs(trimmed) || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, "..") || filepath.VolumeName(trimmed) != "" {
			return "", "", fmt.Errorf("%w: invalid relative path %q", ErrPathEscape, relPath)
		}
	}

	rootAbs, err := filepath.Abs(rootDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve root dir: %w", err)
	}
	if err := os.MkdirAll(rootAbs, 0o755); err != nil {
		return "", "", fmt.Errorf("ensure root dir: %w", err)
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", "", fmt.Errorf("eval root symlinks: %w", err)
	}

	target := rootAbs
	if cleanRel != "" {
		target = filepath.Join(rootAbs, cleanRel)
		if !isWithin(target, rootAbs) {
			return "", "", fmt.Errorf("%w: %q", ErrPathEscape, relPath)
		}
	}

	// Verify nearest existing ancestor after resolving symlinks cannot escape rootReal.
	existingAncestor, tailParts := findNearestExistingAncestor(target)
	ancestorReal, err := filepath.EvalSymlinks(existingAncestor)
	if err != nil {
		return "", "", fmt.Errorf("eval target symlinks: %w", err)
	}
	if ancestorReal != rootReal && !isWithin(ancestorReal, rootReal) {
		return "", "", fmt.Errorf("%w: symlink escape detected for %q", ErrPathEscape, relPath)
	}

	finalTarget := ancestorReal
	for i := len(tailParts) - 1; i >= 0; i-- {
		finalTarget = filepath.Join(finalTarget, tailParts[i])
	}
	if finalTarget != rootReal && !isWithin(finalTarget, rootReal) {
		return "", "", fmt.Errorf("%w: resolved target outside root", ErrPathEscape)
	}

	return finalTarget, filepath.ToSlash(cleanRel), nil
}

func isWithin(target, root string) bool {
	prefix := root
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	return strings.HasPrefix(target, prefix)
}

func findNearestExistingAncestor(p string) (string, []string) {
	cur := p
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			return cur, tail
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur, tail
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}
