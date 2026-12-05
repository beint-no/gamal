package gitinfo

import (
	"os/exec"
	"testing"
)

func TestCommandsRunInRequestedRepository(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.name", "Repo User")
	runGit(t, dir, "config", "user.email", "repo@example.com")
	runGit(t, dir, "commit", "--allow-empty", "-q", "-m", "initial")

	if !Used(dir) {
		t.Fatal("expected git repository")
	}
	if got := UserName(dir); got != "Repo User" {
		t.Fatalf("user name %q", got)
	}
	if got := Email(dir); got != "repo@example.com" {
		t.Fatalf("email %q", got)
	}
	if got, err := Revision(dir); err != nil || got == "" {
		t.Fatalf("revision %q, %v", got, err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
