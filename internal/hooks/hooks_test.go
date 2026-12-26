package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/beint-no/gamal/internal/config"
)

func TestAbsoluteHooksPath(t *testing.T) {
	root := t.TempDir()
	hooksDir := t.TempDir()
	marker := filepath.Join(root, "ran")
	hook := filepath.Join(hooksDir, "pre-deploy")
	script := "#!/bin/sh\npwd > " + marker + "\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Root:      root,
		HooksPath: hooksDir,
		Service:   "app",
		Version:   "v1",
	}
	if !Exists(cfg, "pre-deploy") {
		t.Fatalf("Exists returned false for absolute hooks_path %s", hooksDir)
	}
	if err := Run(context.Background(), cfg, "pre-deploy", "dev@example.com", nil); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("hook did not execute: %v", err)
	}
	wantRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		wantRoot = root
	}
	gotStr := strings.TrimSpace(string(got))
	gotRoot, err := filepath.EvalSymlinks(gotStr)
	if err != nil {
		gotRoot = gotStr
	}
	if gotRoot != wantRoot {
		t.Fatalf("hook cwd %q, want %q", gotRoot, wantRoot)
	}
}

func TestRelativeRootWithRelativeHooksPath(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)

	hookDir := filepath.Join("project", ".gamal", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(hookDir, "pre-deploy")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Root:      "project",
		HooksPath: ".gamal/hooks",
		Service:   "app",
		Version:   "v1",
	}
	if !Exists(cfg, "pre-deploy") {
		t.Fatal("Exists returned false for relative root and hooks_path")
	}
	if err := Run(context.Background(), cfg, "pre-deploy", "dev@example.com", nil); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "project", "ran")); err != nil {
		t.Fatalf("hook did not run in cfg.Root: %v", err)
	}
}
