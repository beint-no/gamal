package gitinfo

import (
	"os/exec"
	"strings"
)

func Used(dir string) bool {
	cmd := exec.Command("git", "rev-parse")
	cmd.Dir = dir
	return cmd.Run() == nil
}

func Revision(dir string) (string, error) {
	return output(dir, "rev-parse", "HEAD")
}

func UserName(dir string) string {
	s, _ := output(dir, "config", "user.name")
	return s
}

func Email(dir string) string {
	s, _ := output(dir, "config", "user.email")
	return s
}

func Uncommitted(dir string) (string, error) {
	return output(dir, "status", "--porcelain")
}

func output(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
