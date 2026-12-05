package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/remote"
)

func performanceEngine(exec remote.Executor) *Engine {
	return &Engine{
		Cfg: &config.Config{
			Service: "app", Version: "v2", Destination: "staging",
			PrimaryRole: "web", RunDirectory: ".kamal", DeployTimeout: time.Second,
			Roles: []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
}

func TestStaleUsesOneSnapshotAndSkipsStoppedContainers(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprint(stop), func(t *testing.T) {
			exec := &recordingExecutor{captureResult: strings.Join([]string{
				"app-web-staging-paused\tpaused",
				"app-web-staging-v2\trunning",
				"app-web-staging-v1\trestarting",
				"app-web-staging-v0\trunning",
				"app-web-staging-retained\texited",
				"app-web-staging-unstarted\tcreated",
				"app-web-staging-dead\tdead",
				"app-web-staging-removing\tremoving",
				"unrelated\trunning",
			}, "\n")}
			e := performanceEngine(exec)
			var log bytes.Buffer
			e.Opt.Err = &log
			if err := e.Stale(context.Background(), stop); err != nil {
				t.Fatal(err)
			}
			var stopped []string
			lists := 0
			for _, cmd := range exec.commands {
				if len(cmd.Argv) < 2 {
					continue
				}
				switch cmd.Argv[1] {
				case "ps":
					lists++
				case "stop":
					stopped = append(stopped, cmd.Argv[len(cmd.Argv)-1])
				}
			}
			if lists != 1 {
				t.Fatalf("got %d Docker snapshots, want 1", lists)
			}
			var want []string
			if stop {
				want = []string{"app-web-staging-paused", "app-web-staging-v1", "app-web-staging-v0"}
			}
			if !slices.Equal(stopped, want) {
				t.Fatalf("stopped %v, want %v", stopped, want)
			}
			for _, version := range []string{"v2", "retained", "unstarted", "dead", "removing"} {
				if strings.Contains(log.String(), "version "+version) {
					t.Fatalf("reported non-stale version %s", version)
				}
			}
		})
	}
}

func TestStaleKeepsNewestRestartingContainer(t *testing.T) {
	exec := &recordingExecutor{captureResult: "app-web-staging-v2\trestarting\napp-web-staging-v1\trunning"}
	e := performanceEngine(exec)
	if err := e.StopStale(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(exec.commands) != 2 || !slices.Equal(exec.commands[1].Argv, []string{"docker", "stop", "app-web-staging-v1"}) {
		t.Fatalf("commands: %v", exec.commands)
	}
}

func TestStaleListFailureDoesNotStopContainers(t *testing.T) {
	want := errors.New("Docker unavailable")
	exec := &recordingExecutor{captureFunc: func(remote.Command) (string, error) {
		return "app-web-staging-v2\trunning\napp-web-staging-v1\trunning", want
	}}
	if err := performanceEngine(exec).StopStale(context.Background()); !errors.Is(err, want) {
		t.Fatalf("error %v, want %v", err, want)
	}
	if len(exec.commands) != 1 {
		t.Fatalf("commands after failed snapshot: %v", exec.commands)
	}
}

func TestWaitHealthyInspectsByName(t *testing.T) {
	for _, status := range []string{"healthy", "running", "starting", "unhealthy", "exited", ""} {
		t.Run(status, func(t *testing.T) {
			polls := 0
			exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
				if len(cmd.Argv) >= 3 && slices.Equal(cmd.Argv[:3], []string{"docker", "container", "inspect"}) {
					polls++
					if cmd.Argv[len(cmd.Argv)-1] != "app-web-staging-v2" {
						t.Fatalf("expected container name: %v", cmd.Argv)
					}
					if status == "" {
						return "", errors.New("no such container")
					}
					return status, nil
				}
				return "", nil // No container/logs for failure diagnostics.
			}}
			e := performanceEngine(exec)
			e.Cfg.DeployTimeout = time.Nanosecond
			err := e.waitHealthy(context.Background(), "local", e.Cfg.Roles[0])
			ready := status == "healthy" || status == "running"
			if (err == nil) != ready {
				t.Fatalf("status %q, error %v", status, err)
			}
			if polls != 1 {
				t.Fatalf("got %d health polls, want 1", polls)
			}
			if ready && len(exec.commands) != 1 {
				t.Fatalf("redundant commands: %v", exec.commands)
			}
		})
	}
}

func TestWaitHealthyRechecksAfterReadinessDelay(t *testing.T) {
	polls := 0
	exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
		if len(cmd.Argv) >= 3 && cmd.Argv[2] == "inspect" {
			polls++
			if polls == 1 {
				return "running", nil
			}
			return "exited", nil
		}
		return "", nil
	}}
	e := performanceEngine(exec)
	e.Cfg.ReadinessDelay = time.Millisecond
	e.Cfg.DeployTimeout = time.Nanosecond
	if err := e.waitHealthy(context.Background(), "local", e.Cfg.Roles[0]); err == nil {
		t.Fatal("container exited during readiness delay but deployment succeeded")
	}
	if polls != 2 {
		t.Fatalf("got %d health polls, want 2", polls)
	}
}

func TestWaitHealthyCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exec := &recordingExecutor{captureFunc: func(remote.Command) (string, error) {
		cancel()
		return "starting", nil
	}}
	e := performanceEngine(exec)
	if err := e.waitHealthy(ctx, "local", e.Cfg.Roles[0]); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v, want cancellation", err)
	}
}

func TestAuditIdentityResolvedOncePerEngine(t *testing.T) {
	for _, email := range []string{"deployer@example.com", ""} {
		t.Run(email, func(t *testing.T) {
			dir := t.TempDir()
			// The fake Git records lookups, including concurrent ones.
			if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\necho lookup >> \"$AUDIT_TEST_CALLS\"\nprintf '%s' \"$AUDIT_TEST_EMAIL\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(dir, "calls")
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("AUDIT_TEST_CALLS", calls)
			t.Setenv("AUDIT_TEST_EMAIL", email)
			t.Setenv("USER", "fallback-user")
			e := performanceEngine(&recordingExecutor{})
			e.Cfg.Root = dir
			want := email
			if want == "" {
				want = "fallback-user"
			}
			var wg sync.WaitGroup
			for i := range 16 {
				wg.Go(func() {
					message := fmt.Sprintf("event %d", i)
					line := e.auditLine(message)
					if !strings.Contains(line, "["+want+"] [staging] "+message) {
						t.Errorf("audit line %q", line)
					}
				})
			}
			wg.Wait()
			data, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "lookup\n" {
				t.Fatalf("Git calls: %q", data)
			}
			// The cache must not leak between commands/engines.
			t.Setenv("AUDIT_TEST_EMAIL", "next@example.com")
			next := performanceEngine(&recordingExecutor{})
			next.Cfg.Root = dir
			if line := next.auditLine("new command"); !strings.Contains(line, "[next@example.com]") {
				t.Fatal(line)
			}
		})
	}
}

func TestProxyBootFastPathUsesOneInspect(t *testing.T) {
	exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
		if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "inspect" && cmd.Argv[2] == config.ProxyContainerName {
			return "basecamp/kamal-proxy:" + config.ProxyDefaultVersion + "\ttrue\t1", nil
		}
		return "", nil
	}}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Version:      "v1",
			RunDirectory: ".kamal",
			PrimaryRole:  "web",
			Roles: []config.Role{{
				Name:  "web",
				Hosts: []string{"local"},
				Proxy: &config.Proxy{Enabled: true},
			}},
		},
		Exec:    exec,
		Opt:     Options{Out: io.Discard, Err: io.Discard},
		holding: true,
	}
	if err := e.ProxyBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(exec.commands) != 1 {
		t.Fatalf("got %d commands on fast path, want 1 inspect: %v", len(exec.commands), exec.commands)
	}
}

func TestProxyBootRejectsOldProxyVersion(t *testing.T) {
	exec := &recordingExecutor{captureResult: "basecamp/kamal-proxy:v0.8.0\ttrue\t1"}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Version:      "v1",
			RunDirectory: ".kamal",
			PrimaryRole:  "web",
			Roles: []config.Role{{
				Name:  "web",
				Hosts: []string{"local"},
				Proxy: &config.Proxy{Enabled: true},
			}},
		},
		Exec:    exec,
		Opt:     Options{Out: io.Discard, Err: io.Discard},
		holding: true,
	}
	if err := e.ProxyBoot(context.Background()); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestBootRoleUsesOneSnapshotAndHandlesSameVersionRename(t *testing.T) {
	fullID := "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
		if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" {
			switch cmd.Argv[1] {
			case "ps":
				return "app-web-staging-v2\trunning\napp-web-staging-v1\texited\n", nil
			case "run":
				return fullID + "\n", nil
			}
		}
		return "", nil
	}}
	e := performanceEngine(exec)
	e.Cfg.Roles[0].Proxy = &config.Proxy{Enabled: true, AppPort: 8080}
	if err := e.bootRole(context.Background(), "local", e.Cfg.Roles[0]); err != nil {
		t.Fatal(err)
	}
	psCalls := 0
	var renamedTo, stoppedName string
	for _, cmd := range exec.commands {
		if len(cmd.Argv) < 2 || cmd.Argv[0] != "docker" {
			continue
		}
		switch cmd.Argv[1] {
		case "ps", "container":
			psCalls++
		case "rename":
			renamedTo = cmd.Argv[3]
		case "stop":
			stoppedName = cmd.Argv[len(cmd.Argv)-1]
		}
	}
	if psCalls != 1 {
		t.Fatalf("got %d list calls, want 1", psCalls)
	}
	if !strings.HasPrefix(renamedTo, "app-web-staging-v2_replaced_") {
		t.Fatalf("unexpected rename target %q", renamedTo)
	}
	if stoppedName != renamedTo {
		t.Fatalf("stopped %q, want renamed container %q", stoppedName, renamedTo)
	}
}

func TestAppBootSkipsRedundantTagAfterLocalBuild(t *testing.T) {
	for _, builtLocally := range []bool{true, false} {
		t.Run(fmt.Sprintf("builtLocally=%v", builtLocally), func(t *testing.T) {
			exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
				if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[2] == "inspect" {
					return "healthy", nil
				}
				return "", nil
			}}
			e := performanceEngine(exec)
			e.holding = true
			e.builtLocally = builtLocally
			if err := e.AppBoot(context.Background()); err != nil {
				t.Fatal(err)
			}
			tagged := false
			for _, cmd := range exec.commands {
				if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "tag" {
					tagged = true
				}
			}
			if tagged == builtLocally {
				t.Fatalf("builtLocally=%v: tagged=%v", builtLocally, tagged)
			}
		})
	}
}
