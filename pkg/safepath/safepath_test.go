package safepath

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveBlocksTraversalAndSiblingPrefix(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	sibling := filepath.Join(parent, "workspace-evil")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}

	// Valid relative path (including non-existent nested path)
	target, rel, err := Resolve(root, "proj/sub/main.go", false)
	if err != nil {
		t.Fatalf("expected valid path, got error: %v", err)
	}
	if rel != "proj/sub/main.go" {
		t.Fatalf("rel = %q, want proj/sub/main.go", rel)
	}
	if !isWithin(target, filepath.Dir(filepath.Dir(filepath.Dir(target)))) {
		t.Fatalf("unexpected resolved target: %s", target)
	}

	// Empty path disallowed when allowRoot=false, allowed when allowRoot=true
	if _, _, err := Resolve(root, "", false); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape for empty relPath when allowRoot=false, got %v", err)
	}
	if _, _, err := Resolve(root, ".", true); err != nil {
		t.Fatalf("expected root allowed when allowRoot=true, got %v", err)
	}

	// Traversal attempts
	cases := []string{
		"../workspace-evil/secret.txt",
		"../../etc/passwd",
		"a/../../outside.txt",
		sibling,
	}
	for _, tc := range cases {
		if _, _, err := Resolve(root, tc, false); !errors.Is(err, ErrPathEscape) {
			t.Fatalf("case %q: expected ErrPathEscape, got %v", tc, err)
		}
	}
}

func TestResolveBlocksSymlinkEscape(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	outside := filepath.Join(parent, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	linkPath := filepath.Join(root, "escape-link")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Skipf("symlink creation not permitted in current environment: %v", err)
	}

	if _, _, err := Resolve(root, "escape-link/pwn.go", false); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected symlink escape to be blocked with ErrPathEscape, got %v", err)
	}
}
