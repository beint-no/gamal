package remote

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/beint-no/gamal/internal/config"
)

func TestUploadLocalWritesFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	m, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	dest := ".kamal/apps/app/env/roles/web.env"
	body := "EC_PRIVATE_KEY_PEM=-----BEGIN\nKEY-----\n"
	if err := m.Upload(context.Background(), "", dest, body, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, dest)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatalf("got %q", got)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
}

func TestUploadLocalTightensExistingFilePermissions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	m, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	dest := ".kamal/apps/app/env/roles/web.env"
	path := filepath.Join(home, dest)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Upload(context.Background(), "", dest, "SECRET=value\n", 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
}

func TestAppendLocalCreatesAndAppends(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	m, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	dest := ".kamal/app-audit.log"
	if err := m.Append(context.Background(), "local", dest, "line 1"); err != nil {
		t.Fatal(err)
	}
	if err := m.Append(context.Background(), "local", dest, "line 2"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(home, dest))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "line 1\nline 2\n" {
		t.Fatalf("got %q", got)
	}
}

func TestNewDoesNotCreateSSHControlDirForLocalWork(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	m, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if !m.IsLocal("127.0.0.1") {
		t.Fatal("127.0.0.1 should be local")
	}
	if _, err := os.Stat(m.control); !os.IsNotExist(err) {
		t.Fatalf("control dir created eagerly: %v", err)
	}
}

func TestSSHDestinationUsesConfiguredUserAndPort(t *testing.T) {
	m := &Manager{opt: Options{SSH: config.SSH{User: "ubuntu", Port: 2222}}}
	got := m.sshDestination("deploy.example.com")
	want := []string{"-p", "2222", "-l", "ubuntu", "deploy.example.com"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
