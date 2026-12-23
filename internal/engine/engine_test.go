package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/remote"
)

type exitCodeError int

func (e exitCodeError) Error() string { return "command failed" }
func (e exitCodeError) ExitCode() int { return int(e) }

func TestLockExitCodesAreClassified(t *testing.T) {
	if !isLockHeld(exitCodeError(docker.LockHeldExitCode)) {
		t.Fatal("held lock was not classified")
	}
	if !isLockMissing(exitCodeError(docker.LockMissingExitCode)) {
		t.Fatal("missing lock was not classified")
	}
}

func TestLockIsReleasedAfterOperationContextCancellation(t *testing.T) {
	exec := &recordingExecutor{}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Version:      "v1",
			RunDirectory: ".gamal", Network: "gamal",
			PrimaryRole: "web",
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	ctx, cancel := context.WithCancel(context.Background())
	err := e.withLock(ctx, func() error {
		cancel()
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("operation error %v", err)
	}
	if len(exec.contextErrors) == 0 || exec.contextErrors[len(exec.contextErrors)-1] != nil {
		t.Fatalf("release used canceled context: %v", exec.contextErrors)
	}
}

func TestLockReleaseFailureIsReturned(t *testing.T) {
	want := errors.New("release failed")
	exec := &recordingExecutor{runError: func(cmd remote.Command) error {
		if len(cmd.Argv) == 3 && cmd.Argv[0] == "sh" && strings.Contains(cmd.Argv[2], "rmdir") {
			return want
		}
		return nil
	}}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Version:      "v1",
			RunDirectory: ".gamal", Network: "gamal",
			PrimaryRole: "web",
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.withLock(context.Background(), func() error { return nil }); !errors.Is(err, want) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSleepContextStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := sleepContext(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleep error %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("canceled sleep did not return promptly")
	}
}

func TestAppStartReturnsDockerError(t *testing.T) {
	want := errors.New("start failed")
	exec := &recordingExecutor{runError: func(cmd remote.Command) error {
		if len(cmd.Argv) > 1 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "start" {
			return want
		}
		return nil
	}}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Version:      "v1",
			RunDirectory: ".gamal", Network: "gamal",
			PrimaryRole: "web",
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.AppStart(context.Background()); !errors.Is(err, want) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestProxyBootSkipsProxyWhenDisabled(t *testing.T) {
	exec := &recordingExecutor{}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Version:      "v1",
			RunDirectory: ".gamal", Network: "gamal",
			PrimaryRole: "web",
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.ProxyBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range exec.commands {
		if len(cmd.Argv) > 0 && cmd.Argv[0] == "docker" && len(cmd.Argv) > 1 && cmd.Argv[1] == "exec" {
			t.Fatalf("unexpected proxy command: %v", cmd.Argv)
		}
		if cmd.Script != "" && cmd.Script != "docker network inspect gamal >/dev/null 2>&1 || docker network create gamal" && !strings.Contains(cmd.Script, "lock-app") {
			t.Fatalf("unexpected proxy script: %s", cmd.Script)
		}
	}
}

func TestProxyLogsRejectsDisabledProxy(t *testing.T) {
	e := &Engine{
		Cfg:  &config.Config{Roles: []config.Role{{Name: "web", Hosts: []string{"local"}}}},
		Exec: &recordingExecutor{},
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.ProxyLogs(context.Background(), "", 100, "", false, true); err == nil || !strings.Contains(err.Error(), "proxy is disabled") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestProxyRemovalSkipsHostsWithOtherApps(t *testing.T) {
	exec := &recordingExecutor{captureResult: "1"}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			RunDirectory: ".gamal", Network: "gamal",
			PrimaryRole: "web",
			Roles: []config.Role{{
				Name:  "web",
				Hosts: []string{"local"},
				Proxy: &config.Proxy{Enabled: true},
			}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	hosts, err := e.proxyRemovalHosts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 0 {
		t.Fatalf("proxy removal hosts %v", hosts)
	}
}

func TestAppRemovalKeepsSharedDataWhenContainersRemain(t *testing.T) {
	exec := &recordingExecutor{captureResult: "remaining-id"}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Destination:  "staging",
			RunDirectory: ".gamal", Network: "gamal",
			PrimaryRole: "web",
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.AppRemove(context.Background()); err != nil {
		t.Fatal(err)
	}
	foundScopedPrune := false
	for _, cmd := range exec.commands {
		joined := strings.Join(cmd.Argv, " ")
		if strings.Contains(joined, "docker container prune") {
			foundScopedPrune = strings.Contains(joined, "label=service=app") &&
				strings.Contains(joined, "label=destination=staging") &&
				strings.Contains(joined, "label=role=web")
		}
		if strings.Contains(joined, "docker image prune") || strings.Contains(joined, "rm -r .gamal/apps/app-staging") {
			t.Fatalf("removed shared data with remaining containers: %s", joined)
		}
	}
	if !foundScopedPrune {
		t.Fatal("missing destination- and role-scoped container prune")
	}
}

func TestDryRunDoesNotExecuteHooks(t *testing.T) {
	dir := t.TempDir()
	hookDir := filepath.Join(dir, ".gamal", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "hook-ran")
	hook := filepath.Join(hookDir, "pre-connect")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch \"$MARKER\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e := &Engine{
		Cfg: &config.Config{Root: dir, HooksPath: ".gamal/hooks"},
		Opt: Options{DryRun: true, Out: io.Discard, Err: io.Discard},
	}
	t.Setenv("MARKER", marker)
	if err := e.hook(context.Background(), "pre-connect", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("dry-run hook created marker: %v", err)
	}
}

func TestHostnameForIPv6IsValid(t *testing.T) {
	hostname := hostnameFor("2001:db8::1")
	if strings.ContainsAny(hostname, ":[]") {
		t.Fatalf("invalid hostname %q", hostname)
	}
	if len(hostname) > 64 {
		t.Fatalf("hostname too long: %d", len(hostname))
	}
}

func TestPullSkipsDuplicateInspectAfterLocalBuild(t *testing.T) {
	exec := &recordingExecutor{}
	e := &Engine{
		Cfg: &config.Config{
			Service:     "app",
			Image:       "app",
			Version:     "v1",
			PrimaryRole: "web",
			Registry:    config.Registry{Server: "127.0.0.1:5000"},
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec:         exec,
		Opt:          Options{Out: io.Discard, Err: io.Discard},
		builtLocally: true,
	}
	if err := e.Pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(exec.commands) != 0 {
		t.Fatalf("expected no docker calls after local build, got %v", exec.commands)
	}
}

func TestPullSkipPushUsesExistingLocalImage(t *testing.T) {
	exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
		if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "inspect" {
			return "app", nil
		}
		return "", nil
	}}
	e := &Engine{
		Cfg: &config.Config{
			Service:     "app",
			Image:       "app",
			Version:     "v1",
			PrimaryRole: "web",
			Registry:    config.Registry{Server: "127.0.0.1:5000"},
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{SkipPush: true, Out: io.Discard, Err: io.Discard},
	}
	if err := e.Pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range exec.commands {
		if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "pull" {
			t.Fatalf("unexpected docker pull for existing local image: %v", cmd.Argv)
		}
	}
}

func TestPullNeverPullsForLocalHosts(t *testing.T) {
	exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
		return "", errors.New("No such object")
	}}
	e := &Engine{
		Cfg: &config.Config{
			Service:     "app",
			Image:       "app",
			Version:     "v1",
			PrimaryRole: "web",
			Registry:    config.Registry{Server: "127.0.0.1:5000"},
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{SkipPush: true, Out: io.Discard, Err: io.Discard},
	}
	if err := e.Pull(context.Background()); err == nil {
		t.Fatal("expected error for missing local image")
	}
	for _, cmd := range exec.commands {
		if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "pull" {
			t.Fatalf("unexpected docker pull for a local host: %v", cmd.Argv)
		}
	}
}

func TestStartNewCapturesContainerIDFromDockerRun(t *testing.T) {
	fullID := "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
		if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "run" {
			return fullID + "\n", nil
		}
		return "", nil
	}}
	role := config.Role{
		Name:  "web",
		Hosts: []string{"local"},
		Proxy: &config.Proxy{Enabled: true, AppPort: 8080},
	}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Image:        "app",
			Version:      "v1",
			PrimaryRole:  "web",
			RunDirectory: ".gamal", Network: "gamal",
			Roles: []config.Role{role},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.startNew(context.Background(), "local", role); err != nil {
		t.Fatal(err)
	}
	foundProxyDeploy := false
	for _, cmd := range exec.commands {
		if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "container" && cmd.Argv[2] == "ls" {
			t.Fatalf("unexpected container ID lookup after docker run: %v", cmd.Argv)
		}
		if len(cmd.Argv) >= 4 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "exec" && cmd.Argv[3] == "gamal" {
			foundProxyDeploy = strings.Contains(strings.Join(cmd.Argv, " "), "--target=abcdef012345:8080")
		}
	}
	if !foundProxyDeploy {
		t.Fatalf("expected proxy deploy targeting short container ID, commands: %v", exec.commands)
	}
}

func TestPruneImagesRequiresBothInventories(t *testing.T) {
	for _, failingCommand := range []string{"docker container ls", "docker image ls"} {
		t.Run(failingCommand, func(t *testing.T) {
			want := errors.New("Docker inventory unavailable")
			exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
				if strings.HasPrefix(strings.Join(cmd.Argv, " "), failingCommand) {
					if cmd.IgnoreError {
						t.Fatal("inventory command suppresses errors")
					}
					return "123456789abc app:old", want
				}
				return "", nil
			}}
			if err := performanceEngine(exec).PruneImages(context.Background()); !errors.Is(err, want) {
				t.Fatalf("got %v, want %v", err, want)
			}
			for _, cmd := range exec.commands {
				if strings.HasPrefix(strings.Join(cmd.Argv, " "), "docker rmi ") {
					t.Fatalf("unexpected image removal: %v", cmd.Argv)
				}
			}
		})
	}
}

func TestPruneImagesKeepsImageReferencedByID(t *testing.T) {
	exec := &recordingExecutor{captureFunc: func(cmd remote.Command) (string, error) {
		joined := strings.Join(cmd.Argv, " ")
		if strings.Contains(joined, "docker container ls") {
			return "b60ece992707\n127.0.0.1:5000/app:v1", nil
		}
		if strings.Contains(joined, "docker image ls") {
			return strings.Join([]string{
				"b60ece992707 127.0.0.1:5000/app:v2",
				"b60ece992707 127.0.0.1:5000/app:latest",
				"4d6e6f7c7369 127.0.0.1:5000/app:v1",
				"deadbeef0000 127.0.0.1:5000/app:v0",
				"111122223333 <none>:<none>",
			}, "\n"), nil
		}
		return "", nil
	}}
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Image:        "app",
			Version:      "v2",
			PrimaryRole:  "web",
			RunDirectory: ".gamal", Network: "gamal",
			Registry: config.Registry{Server: "127.0.0.1:5000"},
			Roles:    []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.PruneImages(context.Background()); err != nil {
		t.Fatal(err)
	}
	var removed []string
	for _, cmd := range exec.commands {
		if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "rmi" {
			removed = append(removed, cmd.Argv[2:]...)
		}
	}
	if len(removed) != 1 || removed[0] != "127.0.0.1:5000/app:v0" {
		t.Fatalf("removed %v, want [127.0.0.1:5000/app:v0]", removed)
	}
}

func TestEachHostCancelsSiblingsOnError(t *testing.T) {
	want := errors.New("boom")
	e := performanceEngine(&recordingExecutor{})
	canceled := make(chan struct{})
	err := e.eachHost(context.Background(), []string{"h1", "h2"}, func(ctx context.Context, host string) error {
		if host == "h1" {
			return want
		}
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	})
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("sibling context was not canceled on error")
	}
}

func TestEngineConcurrentMultiHostOutputIsRaceFree(t *testing.T) {
	exec := &recordingExecutor{captureResult: "app-web-v2\trunning\napp-web-v1\trunning"}
	var out, errBuf bytes.Buffer
	e := &Engine{
		Cfg: &config.Config{
			Service:      "app",
			Version:      "v2",
			RunDirectory: ".gamal", Network: "gamal",
			PrimaryRole: "web",
			Roles:       []config.Role{{Name: "web", Hosts: []string{"h1", "h2", "h3", "h4"}}},
		},
		Exec: exec,
		Opt:  Options{Out: &out, Err: &errBuf},
	}
	if err := e.Stale(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := e.AppExec(context.Background(), []string{"echo", "hi"}, false, false, false, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errBuf.String(), "[h1]") || !strings.Contains(out.String(), "App Host: h1") {
		t.Fatalf("missing expected host output: out=%q err=%q", out.String(), errBuf.String())
	}
}

func TestAppLogsWithoutPrimaryRoleReturnsError(t *testing.T) {
	e := &Engine{
		Cfg:  &config.Config{Service: "app", PrimaryRole: "web"},
		Exec: &recordingExecutor{},
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.AppLogs(context.Background(), "", 10, "", "", false, true); err == nil {
		t.Fatal("expected error when no primary role exists")
	}
}

func TestPushDoesNotDuplicateEnvironment(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var streamed remote.Command
	exec := &recordingExecutor{streamFunc: func(cmd remote.Command) error {
		streamed = cmd
		return nil
	}}
	e := &Engine{
		Cfg: &config.Config{
			Root:         dir,
			Service:      "app",
			Image:        "app",
			Version:      "v1",
			PrimaryRole:  "web",
			RunDirectory: ".gamal", Network: "gamal",
			Builder: config.Builder{Driver: "docker", Dockerfile: "Dockerfile"},
			Roles:   []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{SkipHooks: true, DryRun: true, Out: io.Discard, Err: io.Discard},
	}
	if err := e.Push(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(streamed.Env) != 2 || streamed.Env[0] != "DOCKER_BUILDKIT=1" || streamed.Env[1] != "BUILDX_NO_DEFAULT_ATTESTATIONS=1" {
		t.Fatalf("unexpected build env: %v", streamed.Env)
	}
}

type recordingExecutor struct {
	mu            sync.Mutex
	contextErrors []error
	commands      []remote.Command
	captureResult string
	captureFunc   func(remote.Command) (string, error)
	runError      func(remote.Command) error
	streamFunc    func(remote.Command) error
}

func (e *recordingExecutor) Run(ctx context.Context, _ string, cmd remote.Command) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.contextErrors = append(e.contextErrors, ctx.Err())
	e.commands = append(e.commands, cmd)
	if e.runError != nil {
		return e.runError(cmd)
	}
	return nil
}
func (e *recordingExecutor) Capture(_ context.Context, _ string, cmd remote.Command) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.commands = append(e.commands, cmd)
	if e.captureFunc != nil {
		return e.captureFunc(cmd)
	}
	return e.captureResult, nil
}
func (e *recordingExecutor) Upload(context.Context, string, string, string, os.FileMode) error {
	return nil
}
func (e *recordingExecutor) Append(context.Context, string, string, string) error {
	return nil
}
func (e *recordingExecutor) Stream(_ context.Context, _ string, cmd remote.Command, _, _ io.Writer) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.commands = append(e.commands, cmd)
	if e.streamFunc != nil {
		return e.streamFunc(cmd)
	}
	return nil
}
func (e *recordingExecutor) Interactive(context.Context, string, remote.Command) error { return nil }
func (e *recordingExecutor) IsLocal(string) bool                                       { return true }
func (e *recordingExecutor) Close() error                                              { return nil }

func TestInterruptedBootStopsTheNewContainerUnlessItServes(t *testing.T) {
	const id = "abcdef012345"
	for name, tc := range map[string]struct {
		routes string
		stops  bool
	}{
		"proxy still on the old container": {`{"app-web":{"target":"999999999999:8080"}}`, true},
		"proxy already switched":           {`{"app-web":{"target":"` + id + `:8080"}}`, false},
		"service not in the proxy yet":     {`{}`, true},
		"proxy gives no answer":            {``, true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			exec := &recordingExecutor{}
			exec.captureFunc = func(cmd remote.Command) (string, error) {
				switch line := strings.Join(cmd.Argv, " "); {
				case strings.HasPrefix(line, "docker run"), strings.HasPrefix(line, "docker container ls"):
					return id, nil
				case strings.HasSuffix(line, "proxyd list --json"):
					return tc.routes, nil
				}
				return "", nil
			}
			exec.runError = func(cmd remote.Command) error {
				if strings.Contains(strings.Join(cmd.Argv, " "), "proxyd deploy") {
					cancel()
					return context.Canceled
				}
				return nil
			}
			e := &Engine{
				Cfg: &config.Config{
					Service: "app", Version: "v2", RunDirectory: ".gamal", Network: "gamal", PrimaryRole: "web",
					Roles: []config.Role{{Name: "web", Hosts: []string{"local"}, Proxy: &config.Proxy{Enabled: true, AppPort: 8080}}},
				},
				Exec: exec,
				Opt:  Options{Out: io.Discard, Err: io.Discard},
			}
			if err := e.bootRole(ctx, "local", e.Cfg.Roles[0]); !errors.Is(err, context.Canceled) {
				t.Fatalf("boot error %v", err)
			}
			stopped := false
			for _, cmd := range exec.commands {
				stopped = stopped || strings.Join(cmd.Argv, " ") == "docker stop app-web-v2"
			}
			if stopped != tc.stops {
				t.Fatalf("stopped the new container: %v, want %v", stopped, tc.stops)
			}
			if last := exec.contextErrors[len(exec.contextErrors)-1]; tc.stops && last != nil {
				t.Fatalf("stopped with a cancelled context: %v", last)
			}
		})
	}
}
