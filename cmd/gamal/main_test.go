package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func buildGamal(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "gamal")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func setupFakeDeployEnv(t *testing.T) (workDir, homeDir, binDir, startedFile, gateFile, stoppedFile string) {
	t.Helper()
	root := t.TempDir()
	workDir = filepath.Join(root, "work")
	homeDir = filepath.Join(root, "home")
	binDir = filepath.Join(root, "bin")
	for _, d := range []string{filepath.Join(workDir, "config"), homeDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	deployYML := `service: app
servers:
  web:
    - 127.0.0.1
proxy:
  host: app.test
  app_port: 8080
`
	if err := os.WriteFile(filepath.Join(workDir, "config/deploy.yml"), []byte(deployYML), 0o644); err != nil {
		t.Fatal(err)
	}

	startedFile = filepath.Join(root, "deploy-started")
	gateFile = filepath.Join(root, "deploy-gate")
	stoppedFile = filepath.Join(root, "stopped-containers")

	fakeDocker := `#!/bin/sh
case "$1" in
  ps)
    exit 0
    ;;
  run)
    printf 'deadbeef0001\n'
    exit 0
    ;;
  exec)
    case "$*" in
      *"proxyd deploy"*)
        : > "$TEST_STARTED"
        while [ ! -f "$TEST_GATE" ]; do
          sleep 0.05
        done
        printf 'Error: target failed to become healthy\n' >&2
        exit 1
        ;;
      *"proxyd list"*)
        printf '{}\n'
        exit 0
        ;;
    esac
    ;;
  logs)
    i=0
    while [ "$i" -lt 40 ]; do
      printf 'boot failure log line %d\n' "$i"
      i=$((i + 1))
    done
    exit 0
    ;;
  container)
    if [ "$2" = "ls" ]; then
      printf 'deadbeef0001\n'
      exit 0
    fi
    ;;
  stop)
    for last in "$@"; do :; done
    printf '%s\n' "$last" >> "$TEST_STOPPED"
    printf '%s\n' "$last"
    exit 0
    ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	return workDir, homeDir, binDir, startedFile, gateFile, stoppedFile
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func TestBrokenPipesStillStopFailedContainerAndReleaseLock(t *testing.T) {
	bin := buildGamal(t)
	workDir, homeDir, binDir, startedFile, gateFile, stoppedFile := setupFakeDeployEnv(t)

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app", "boot", "--version=v2")
	cmd.Dir = workDir
	cmd.Stdout = outW
	cmd.Stderr = errW
	cmd.Env = append(os.Environ(),
		"HOME="+homeDir,
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TEST_STARTED="+startedFile,
		"TEST_GATE="+gateFile,
		"TEST_STOPPED="+stoppedFile,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = outW.Close()
	_ = errW.Close()

	// Drain initial output until proxyd deploy is waiting, then close both pipe readers
	// to simulate an SSH client disconnecting mid-deploy.
	waitForFile(t, startedFile, 5*time.Second)
	_ = outR.Close()
	_ = errR.Close()

	// Let proxyd deploy fail so gamal writes failure logs, stops the failed container, and unlocks.
	if err := os.WriteFile(gateFile, []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if err == nil {
		t.Fatal("expected app boot to fail")
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			t.Fatalf("gamal was killed by signal %v instead of cleaning up", ws.Signal())
		}
	}

	stopped, err := os.ReadFile(stoppedFile)
	if err != nil || !strings.Contains(string(stopped), "app-web-v2") {
		t.Fatalf("failed container was not stopped: %q, %v", stopped, err)
	}
	lockDir := filepath.Join(homeDir, ".gamal", "lock-app")
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Fatalf("deploy lock was not released after broken pipe: %v", err)
	}
}

func TestSIGHUPStopsFailedContainerAndReleasesLock(t *testing.T) {
	bin := buildGamal(t)
	workDir, homeDir, binDir, startedFile, gateFile, stoppedFile := setupFakeDeployEnv(t)

	// Non-interactive test runners often start with SIGHUP set to SIG_IGN. Installing a handler
	// causes execve to reset SIGHUP to SIG_DFL in the child, exercising interactive SSH hangup.
	if signal.Ignored(syscall.SIGHUP) {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGHUP)
		t.Cleanup(func() { signal.Stop(ch) })
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app", "boot", "--version=v2")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(),
		"HOME="+homeDir,
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TEST_STARTED="+startedFile,
		"TEST_GATE="+gateFile,
		"TEST_STOPPED="+stoppedFile,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	waitForFile(t, startedFile, 5*time.Second)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	if err == nil {
		t.Fatal("expected app boot to fail on SIGHUP")
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			t.Fatalf("gamal was killed by signal %v instead of cleaning up", ws.Signal())
		}
	}

	stopped, err := os.ReadFile(stoppedFile)
	if err != nil || !strings.Contains(string(stopped), "app-web-v2") {
		t.Fatalf("failed container was not stopped on SIGHUP: %q, %v", stopped, err)
	}
	lockDir := filepath.Join(homeDir, ".gamal", "lock-app")
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Fatalf("deploy lock was not released on SIGHUP: %v", err)
	}
}
