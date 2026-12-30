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

type hostRecordingExecutor struct {
	mu          sync.Mutex
	commands    []hostCommand
	localHosts  map[string]bool
	respectIgn  bool
	runFunc     func(ctx context.Context, host string, cmd remote.Command) error
	captureFunc func(ctx context.Context, host string, cmd remote.Command) (string, error)
	streamFunc  func(ctx context.Context, host string, cmd remote.Command) error
}

type hostCommand struct {
	host   string
	cmd    remote.Command
	ctxErr error
}

func (e *hostRecordingExecutor) Run(ctx context.Context, host string, cmd remote.Command) error {
	e.mu.Lock()
	e.commands = append(e.commands, hostCommand{host: host, cmd: cmd, ctxErr: ctx.Err()})
	fn := e.runFunc
	respectIgn := e.respectIgn
	e.mu.Unlock()
	if fn != nil {
		err := fn(ctx, host, cmd)
		if err != nil && respectIgn && cmd.IgnoreError {
			return nil
		}
		return err
	}
	if ctx.Err() != nil && !(respectIgn && cmd.IgnoreError) {
		return ctx.Err()
	}
	return nil
}

func (e *hostRecordingExecutor) Capture(ctx context.Context, host string, cmd remote.Command) (string, error) {
	e.mu.Lock()
	e.commands = append(e.commands, hostCommand{host: host, cmd: cmd, ctxErr: ctx.Err()})
	fn := e.captureFunc
	respectIgn := e.respectIgn
	e.mu.Unlock()
	if fn != nil {
		out, err := fn(ctx, host, cmd)
		if err != nil && respectIgn && cmd.IgnoreError {
			return "", nil
		}
		return out, err
	}
	return "", nil
}

func (e *hostRecordingExecutor) Upload(context.Context, string, string, string, os.FileMode) error {
	return nil
}

func (e *hostRecordingExecutor) Append(context.Context, string, string, string) error {
	return nil
}

func (e *hostRecordingExecutor) Stream(ctx context.Context, host string, cmd remote.Command, _, _ io.Writer) error {
	e.mu.Lock()
	e.commands = append(e.commands, hostCommand{host: host, cmd: cmd, ctxErr: ctx.Err()})
	fn := e.streamFunc
	e.mu.Unlock()
	if fn != nil {
		return fn(ctx, host, cmd)
	}
	return nil
}

func (e *hostRecordingExecutor) Interactive(ctx context.Context, host string, cmd remote.Command) error {
	e.mu.Lock()
	e.commands = append(e.commands, hostCommand{host: host, cmd: cmd, ctxErr: ctx.Err()})
	e.mu.Unlock()
	return nil
}

func (e *hostRecordingExecutor) IsLocal(host string) bool {
	if e.localHosts == nil {
		return true
	}
	return e.localHosts[host]
}

func (e *hostRecordingExecutor) Close() error { return nil }

func TestNewDryRunMultiHostOutputIsRaceFree(t *testing.T) {
	var out, errBuf bytes.Buffer
	cfg := &config.Config{
		Service:      "app",
		Image:        "app",
		Version:      "v2",
		RunDirectory: ".gamal",
		Network:      "gamal",
		PrimaryRole:  "web",
		Registry:     config.Registry{Server: "registry.example.com"},
		Roles:        []config.Role{{Name: "web", Hosts: []string{"h1", "h2", "h3", "h4"}}},
	}
	e, err := New(cfg, Options{DryRun: true, Out: &out, Err: &errBuf})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if err := e.Stale(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := e.Pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errBuf.String(), "docker pull") {
		t.Fatalf("expected dry-run log output, got %q", errBuf.String())
	}
}

func TestAcquireLockWaitRetriesWhenLockDisappearsBeforeStatus(t *testing.T) {
	t.Run("lock released between acquire and status", func(t *testing.T) {
		var acquireAttempts int
		exec := &hostRecordingExecutor{
			runFunc: func(_ context.Context, _ string, cmd remote.Command) error {
				if strings.Contains(cmd.Script, "mkdir") {
					acquireAttempts++
					if acquireAttempts == 1 {
						return exitCodeError(docker.LockHeldExitCode)
					}
				}
				return nil
			},
			captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
				if len(cmd.Argv) == 3 && strings.Contains(cmd.Argv[2], "base64") {
					return "", exitCodeError(docker.LockMissingExitCode)
				}
				return "", nil
			},
		}
		e := &Engine{
			Cfg: &config.Config{
				Service:      "app",
				Version:      "v1",
				RunDirectory: ".gamal",
				Network:      "gamal",
				PrimaryRole:  "web",
				Roles:        []config.Role{{Name: "web", Hosts: []string{"local"}}},
			},
			Exec: exec,
			Opt: Options{
				LockWait:         true,
				LockWaitTimeout:  5 * time.Second,
				LockWaitInterval: time.Second,
				Out:              io.Discard,
				Err:              io.Discard,
			},
		}
		if err := e.withLock(context.Background(), func() error { return nil }); err != nil {
			t.Fatalf("expected lock wait to retry and succeed, got: %v", err)
		}
		if acquireAttempts != 2 {
			t.Fatalf("acquire attempts = %d, want 2", acquireAttempts)
		}
	})

	t.Run("manual lock still refuses to wait", func(t *testing.T) {
		exec := &hostRecordingExecutor{
			runFunc: func(_ context.Context, _ string, cmd remote.Command) error {
				if strings.Contains(cmd.Script, "mkdir") {
					return exitCodeError(docker.LockHeldExitCode)
				}
				return nil
			},
			captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
				if len(cmd.Argv) == 3 && strings.Contains(cmd.Argv[2], "base64") {
					return "Locked by: alice\nMessage: maintenance", nil
				}
				return "", nil
			},
		}
		e := &Engine{
			Cfg: &config.Config{
				Service:      "app",
				Version:      "v1",
				RunDirectory: ".gamal",
				Network:      "gamal",
				PrimaryRole:  "web",
				Roles:        []config.Role{{Name: "web", Hosts: []string{"local"}}},
			},
			Exec: exec,
			Opt: Options{
				LockWait:         true,
				LockWaitTimeout:  5 * time.Second,
				LockWaitInterval: time.Millisecond,
				Out:              io.Discard,
				Err:              io.Discard,
			},
		}
		err := e.withLock(context.Background(), func() error { return nil })
		if err == nil || !strings.Contains(err.Error(), "held manually") {
			t.Fatalf("got %v, want manual lock refusal", err)
		}
	})

	t.Run("automatic lock checks status only once across retries", func(t *testing.T) {
		var acquireAttempts, statusChecks int
		exec := &hostRecordingExecutor{
			runFunc: func(_ context.Context, _ string, cmd remote.Command) error {
				if strings.Contains(cmd.Script, "mkdir") {
					acquireAttempts++
					if acquireAttempts <= 3 {
						return exitCodeError(docker.LockHeldExitCode)
					}
				}
				return nil
			},
			captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
				if len(cmd.Argv) == 3 && strings.Contains(cmd.Argv[2], "base64") {
					statusChecks++
					return "Locked by: bot\nMessage: Automatic deploy lock", nil
				}
				return "", nil
			},
		}
		e := &Engine{
			Cfg: &config.Config{
				Service:      "app",
				Version:      "v1",
				RunDirectory: ".gamal",
				Network:      "gamal",
				PrimaryRole:  "web",
				Roles:        []config.Role{{Name: "web", Hosts: []string{"local"}}},
			},
			Exec: exec,
			Opt: Options{
				LockWait:         true,
				LockWaitTimeout:  5 * time.Second,
				LockWaitInterval: time.Millisecond,
				Out:              io.Discard,
				Err:              io.Discard,
			},
		}
		if err := e.withLock(context.Background(), func() error { return nil }); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if statusChecks != 1 {
			t.Fatalf("status checks = %d, want 1", statusChecks)
		}
	})
}

func TestBootRoleReturnsContainerListError(t *testing.T) {
	want := errors.New("docker daemon unavailable")
	exec := &hostRecordingExecutor{
		respectIgn: true,
		captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
			if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "ps" {
				return "", want
			}
			return "", nil
		},
	}
	e := performanceEngine(exec)
	err := e.bootRole(context.Background(), "local", e.Cfg.Roles[0])
	if !errors.Is(err, want) {
		t.Fatalf("bootRole error = %v, want %v", err, want)
	}
	for _, hc := range exec.commands {
		if len(hc.cmd.Argv) >= 2 && hc.cmd.Argv[0] == "docker" && (hc.cmd.Argv[1] == "run" || hc.cmd.Argv[1] == "stop") {
			t.Fatalf("unexpected command after failed container list: %v", hc.cmd.Argv)
		}
	}
}

func TestCurrentVersionPropagatesErrors(t *testing.T) {
	want := errors.New("ssh connection refused")
	newEngine := func() (*Engine, *hostRecordingExecutor) {
		exec := &hostRecordingExecutor{
			respectIgn: true,
			captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
				if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "ps" {
					return "", want
				}
				return "", nil
			},
		}
		e := performanceEngine(exec)
		e.holding = true
		return e, exec
	}

	t.Run("AppStop", func(t *testing.T) {
		e, _ := newEngine()
		if err := e.AppStop(context.Background()); !errors.Is(err, want) {
			t.Fatalf("AppStop error = %v, want %v", err, want)
		}
	})
	t.Run("AppVersion", func(t *testing.T) {
		e, _ := newEngine()
		if err := e.AppVersion(context.Background()); !errors.Is(err, want) {
			t.Fatalf("AppVersion error = %v, want %v", err, want)
		}
	})
	t.Run("AppLogs", func(t *testing.T) {
		e, _ := newEngine()
		if err := e.AppLogs(context.Background(), "", 10, "", "", false, true); !errors.Is(err, want) {
			t.Fatalf("AppLogs error = %v, want %v", err, want)
		}
	})
	t.Run("AppExec reuse", func(t *testing.T) {
		e, exec := newEngine()
		if err := e.AppExec(context.Background(), []string{"id"}, false, true, false, nil); !errors.Is(err, want) {
			t.Fatalf("AppExec error = %v, want %v", err, want)
		}
		for _, hc := range exec.commands {
			if len(hc.cmd.Argv) >= 2 && hc.cmd.Argv[0] == "docker" && hc.cmd.Argv[1] == "exec" {
				t.Fatalf("unexpected docker exec after failed version lookup: %v", hc.cmd.Argv)
			}
		}
	})
	t.Run("AppExec interactive reuse", func(t *testing.T) {
		e, exec := newEngine()
		if err := e.AppExec(context.Background(), []string{"sh"}, true, true, false, nil); !errors.Is(err, want) {
			t.Fatalf("AppExec error = %v, want %v", err, want)
		}
		for _, hc := range exec.commands {
			if len(hc.cmd.Argv) >= 2 && hc.cmd.Argv[0] == "docker" && hc.cmd.Argv[1] == "exec" {
				t.Fatalf("unexpected docker exec after failed version lookup: %v", hc.cmd.Argv)
			}
		}
	})
	t.Run("AppExec reuse without running container", func(t *testing.T) {
		for _, interactive := range []bool{false, true} {
			exec := &hostRecordingExecutor{respectIgn: true}
			e := performanceEngine(exec)
			err := e.AppExec(context.Background(), []string{"id"}, interactive, true, false, nil)
			if err == nil || !strings.Contains(err.Error(), "no running container") {
				t.Fatalf("interactive=%v: AppExec error = %v, want no running container error", interactive, err)
			}
			for _, hc := range exec.commands {
				if len(hc.cmd.Argv) >= 2 && hc.cmd.Argv[0] == "docker" && hc.cmd.Argv[1] == "exec" {
					t.Fatalf("interactive=%v: unexpected docker exec when no container is running: %v", interactive, hc.cmd.Argv)
				}
			}
		}
	})
}

func TestWaitHealthyAndSleepContextRespectCancellation(t *testing.T) {
	t.Run("sleepContext zero duration with canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for range 50 {
			if err := sleepContext(ctx, 0); !errors.Is(err, context.Canceled) {
				t.Fatalf("sleepContext(canceled, 0) = %v, want context.Canceled", err)
			}
		}
	})

	t.Run("waitHealthy returns context error even past deadline", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		exec := &hostRecordingExecutor{
			respectIgn: true,
			captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
				if len(cmd.Argv) >= 3 && cmd.Argv[2] == "inspect" {
					cancel()
					return "", context.Canceled
				}
				return "", nil
			},
		}
		e := performanceEngine(exec)
		e.Cfg.DeployTimeout = time.Nanosecond
		if err := e.waitHealthy(ctx, "local", e.Cfg.Roles[0]); !errors.Is(err, context.Canceled) {
			t.Fatalf("waitHealthy error = %v, want context.Canceled", err)
		}
	})
}

func TestRollbackReturnsContainerCheckError(t *testing.T) {
	t.Run("propagates docker/ssh error", func(t *testing.T) {
		want := errors.New("ssh failed")
		exec := &hostRecordingExecutor{
			respectIgn: true,
			captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
				if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "container" && cmd.Argv[2] == "ls" {
					return "", want
				}
				return "", nil
			},
		}
		e := performanceEngine(exec)
		e.holding = true
		if err := e.Rollback(context.Background(), "v1"); !errors.Is(err, want) {
			t.Fatalf("Rollback error = %v, want %v", err, want)
		}
	})

	t.Run("reports missing container when lookup succeeds empty", func(t *testing.T) {
		exec := &hostRecordingExecutor{respectIgn: true}
		e := performanceEngine(exec)
		e.holding = true
		err := e.Rollback(context.Background(), "v1")
		if err == nil || !strings.Contains(err.Error(), "not available as a container") {
			t.Fatalf("Rollback error = %v, want not available error", err)
		}
	})
}

func TestPushWithBuildxDriverDoesNotMarkBuiltLocally(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	pulled := map[string]bool{}
	tagged := map[string]bool{}
	exec := &hostRecordingExecutor{
		localHosts: map[string]bool{"": true, "local": true, "remote1": false},
		runFunc: func(_ context.Context, host string, cmd remote.Command) error {
			mu.Lock()
			defer mu.Unlock()
			if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" {
				switch cmd.Argv[1] {
				case "pull":
					pulled[host] = true
				case "tag":
					tagged[host] = true
				}
			}
			return nil
		},
		captureFunc: func(_ context.Context, host string, cmd remote.Command) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" {
				switch cmd.Argv[1] {
				case "inspect":
					if pulled[host] {
						return "app", nil
					}
					return "", errors.New("No such object")
				case "container":
					return "healthy", nil
				}
			}
			return "", nil
		},
	}
	// Make docker look installed even on machines without docker on PATH by creating a stub.
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	e := &Engine{
		Cfg: &config.Config{
			Root:          dir,
			Service:       "app",
			Image:         "app",
			Version:       "v2",
			PrimaryRole:   "web",
			RunDirectory:  ".gamal",
			Network:       "gamal",
			DeployTimeout: time.Second,
			Registry:      config.Registry{Server: "registry.example.com"},
			Builder:       config.Builder{Driver: "docker-container", Dockerfile: "Dockerfile"},
			Roles:         []config.Role{{Name: "web", Hosts: []string{"local", "remote1"}}},
		},
		Exec:    exec,
		Opt:     Options{SkipHooks: true, Out: io.Discard, Err: io.Discard},
		holding: true,
	}
	if err := e.Deliver(context.Background()); err != nil {
		t.Fatalf("Deliver failed: %v", err)
	}
	if !pulled["local"] {
		t.Fatal("local host skipped docker pull after buildx --output=type=registry build")
	}
	if err := e.AppBoot(context.Background()); err != nil {
		t.Fatalf("AppBoot failed: %v", err)
	}
	if !tagged["local"] {
		t.Fatal("local host skipped docker tag after buildx --output=type=registry build")
	}
}

func TestProxyRebootBuildsAllHostsBeforeStoppingAndFinishesInterruptedSwap(t *testing.T) {
	t.Run("build failure on one host leaves sibling proxy untouched", func(t *testing.T) {
		want := errors.New("proxy build failed")
		h1Checked := make(chan struct{})
		exec := &hostRecordingExecutor{
			captureFunc: func(_ context.Context, host string, cmd remote.Command) (string, error) {
				if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "image" && cmd.Argv[2] == "ls" {
					if host == "h1" {
						close(h1Checked)
						return "img123", nil
					}
					<-h1Checked
					// Give h1 a moment to wrongly proceed into stop/rm if build and swap share one fan-out.
					time.Sleep(20 * time.Millisecond)
					return "", want
				}
				return "", nil
			},
		}
		e := &Engine{
			Cfg: &config.Config{
				Service:      "app",
				RunDirectory: ".gamal",
				Network:      "gamal",
				PrimaryRole:  "web",
				Roles: []config.Role{{
					Name:  "web",
					Hosts: []string{"h1", "h2"},
					Proxy: &config.Proxy{Enabled: true},
				}},
			},
			Exec:    exec,
			Opt:     Options{SkipHooks: true, Out: io.Discard, Err: io.Discard},
			holding: true,
		}
		if err := e.ProxyReboot(context.Background()); !errors.Is(err, want) {
			t.Fatalf("ProxyReboot error = %v, want %v", err, want)
		}
		for _, hc := range exec.commands {
			if len(hc.cmd.Argv) >= 3 && hc.cmd.Argv[0] == "docker" && hc.cmd.Argv[1] == "container" && (hc.cmd.Argv[2] == "stop" || hc.cmd.Argv[2] == "rm") {
				t.Fatalf("stopped or removed proxy on %s despite build failure: %v", hc.host, hc.cmd.Argv)
			}
		}
	})

	t.Run("cancellation during stop still restarts proxy", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var ranProxy bool
		var proxyRunCtxErr error
		exec := &hostRecordingExecutor{
			respectIgn: true,
			captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
				if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "image" && cmd.Argv[2] == "ls" {
					return "img123", nil
				}
				return "", nil
			},
			runFunc: func(ctx context.Context, _ string, cmd remote.Command) error {
				if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "container" && cmd.Argv[2] == "stop" {
					cancel()
					return nil
				}
				if strings.Contains(cmd.Script, "xargs docker run --name "+config.ProxyContainerName) {
					ranProxy = true
					proxyRunCtxErr = ctx.Err()
					return ctx.Err()
				}
				return ctx.Err()
			},
		}
		e := &Engine{
			Cfg: &config.Config{
				Service:      "app",
				RunDirectory: ".gamal",
				Network:      "gamal",
				PrimaryRole:  "web",
				Roles: []config.Role{{
					Name:  "web",
					Hosts: []string{"h1"},
					Proxy: &config.Proxy{Enabled: true},
				}},
			},
			Exec:    exec,
			Opt:     Options{SkipHooks: true, Out: io.Discard, Err: io.Discard},
			holding: true,
		}
		err := e.ProxyReboot(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ProxyReboot error = %v, want context.Canceled", err)
		}
		if !ranProxy {
			t.Fatal("proxy was stopped but never restarted")
		}
		if proxyRunCtxErr != nil {
			t.Fatalf("proxy restart ran with canceled context: %v (err=%v)", proxyRunCtxErr, err)
		}
	})
}

func TestDoctorChecksProxyRunningAndPrintsFailureHints(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	exec := &hostRecordingExecutor{
		captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
			if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "inspect" && cmd.Argv[2] == config.ProxyContainerName {
				// Simulate a stopped gamal-proxy container.
				if strings.Contains(strings.Join(cmd.Argv, " "), ".State.Running") {
					return config.ProxyImage() + "\tfalse\t1", nil
				}
				return config.ProxyImage(), nil
			}
			return "", nil
		},
		runFunc: func(_ context.Context, _ string, cmd remote.Command) error {
			if len(cmd.Argv) >= 4 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "network" && cmd.Argv[2] == "inspect" && cmd.Argv[3] == "missing-net" {
				return errors.New("no such network")
			}
			return nil
		},
	}
	var out bytes.Buffer
	e := &Engine{
		Cfg: &config.Config{
			Root:         dir,
			Service:      "app",
			Image:        "app",
			Version:      "v1",
			PrimaryRole:  "web",
			RunDirectory: ".gamal",
			Network:      "gamal",
			Builder:      config.Builder{Driver: "docker", Dockerfile: "Dockerfile"},
			Roles: []config.Role{{
				Name:    "web",
				Hosts:   []string{"local"},
				Proxy:   &config.Proxy{Enabled: true},
				Options: map[string]any{"network": []any{"existing-net", "missing-net"}},
			}},
		},
		Exec: exec,
		Opt:  Options{Out: &out, Err: io.Discard},
	}
	if err := e.Doctor(context.Background()); err == nil {
		t.Fatalf("expected Doctor to fail when proxy is stopped and network is missing; output:\n%s", out.String())
	}
	got := out.String()
	if !strings.Contains(got, "fail local gamal-proxy") || !strings.Contains(got, "boot with gamal proxy boot") {
		t.Fatalf("expected stopped proxy failure with hint, got:\n%s", got)
	}
	for line := range strings.SplitSeq(got, "\n") {
		if strings.Contains(line, "ok local network existing-net") && strings.Contains(line, "create this network") {
			t.Fatalf("printed missing-network hint on passing network check: %q", line)
		}
		if strings.Contains(line, "fail local network missing-net") && !strings.Contains(line, "create this network") {
			t.Fatalf("omitted missing-network hint on failing network check: %q", line)
		}
	}

	t.Run("passes when proxy is running and networks exist", func(t *testing.T) {
		out.Reset()
		exec.captureFunc = func(_ context.Context, _ string, cmd remote.Command) (string, error) {
			if len(cmd.Argv) >= 3 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "inspect" && cmd.Argv[2] == config.ProxyContainerName {
				return config.ProxyImage() + "\ttrue\t1", nil
			}
			return "", nil
		}
		exec.runFunc = nil
		if err := e.Doctor(context.Background()); err != nil {
			t.Fatalf("unexpected Doctor error: %v\n%s", err, out.String())
		}
		if !strings.Contains(out.String(), "ok local gamal-proxy "+config.ProxyImage()) {
			t.Fatalf("missing ok proxy line:\n%s", out.String())
		}
	})
}

func TestStopStalePreservesProxyTargetOverNewerCrashLoopingContainer(t *testing.T) {
	var stopped []string
	exec := &hostRecordingExecutor{
		captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
			line := strings.Join(cmd.Argv, " ")
			switch {
			case strings.Contains(line, "{{.Names}}\t{{.State}}"):
				return "app-web-v2\trestarting\napp-web-v1\trunning", nil
			case strings.HasSuffix(line, "proxyd list --json"):
				return `{"app-web":{"target":"111111111111:8080"}}`, nil
			case strings.Contains(line, "container inspect --format {{.Name}} 111111111111"):
				return "/app-web-v1", nil
			}
			return "", nil
		},
		runFunc: func(_ context.Context, _ string, cmd remote.Command) error {
			if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "stop" {
				stopped = append(stopped, cmd.Argv[len(cmd.Argv)-1])
			}
			return nil
		},
	}
	e := &Engine{
		Cfg: &config.Config{
			Service: "app", Version: "v3", RunDirectory: ".gamal", Network: "gamal", PrimaryRole: "web",
			Roles: []config.Role{{Name: "web", Hosts: []string{"local"}, Proxy: &config.Proxy{Enabled: true, AppPort: 8080}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.StopStale(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(stopped) != 1 || stopped[0] != "app-web-v2" {
		t.Fatalf("stopped = %v, want [app-web-v2] (must not stop serving app-web-v1)", stopped)
	}
}

func TestBootRoleStopsProxyTargetOverNewerCrashLoopingContainer(t *testing.T) {
	var stopped []string
	exec := &hostRecordingExecutor{
		captureFunc: func(_ context.Context, _ string, cmd remote.Command) (string, error) {
			line := strings.Join(cmd.Argv, " ")
			switch {
			case strings.Contains(line, "{{.Names}}\t{{.State}}"):
				return "app-web-v2\trestarting\napp-web-v1\trunning", nil
			case strings.HasSuffix(line, "proxyd list --json"):
				return `{"app-web":{"target":"111111111111:8080"}}`, nil
			case strings.Contains(line, "container inspect --format {{.Name}} 111111111111"):
				return "/app-web-v1", nil
			case strings.HasPrefix(line, "docker run"):
				return "333333333333", nil
			}
			return "", nil
		},
		runFunc: func(_ context.Context, _ string, cmd remote.Command) error {
			if len(cmd.Argv) >= 2 && cmd.Argv[0] == "docker" && cmd.Argv[1] == "stop" {
				stopped = append(stopped, cmd.Argv[len(cmd.Argv)-1])
			}
			return nil
		},
	}
	e := &Engine{
		Cfg: &config.Config{
			Service: "app", Version: "v3", RunDirectory: ".gamal", Network: "gamal", PrimaryRole: "web",
			Roles: []config.Role{{Name: "web", Hosts: []string{"local"}, Proxy: &config.Proxy{Enabled: true, AppPort: 8080}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.bootRole(context.Background(), "local", e.Cfg.Roles[0]); err != nil {
		t.Fatal(err)
	}
	if len(stopped) != 1 || stopped[0] != "app-web-v1" {
		t.Fatalf("stopped = %v, want [app-web-v1]", stopped)
	}
}

func TestAutomaticLockWritesExpiryAndOwnedReleaseWhileManualLockDoesNot(t *testing.T) {
	var scripts []string
	var argvs [][]string
	exec := &hostRecordingExecutor{
		runFunc: func(_ context.Context, _ string, cmd remote.Command) error {
			if cmd.Script != "" {
				scripts = append(scripts, cmd.Script)
			}
			if len(cmd.Argv) > 0 {
				argvs = append(argvs, cmd.Argv)
			}
			return nil
		},
	}
	e := &Engine{
		Cfg: &config.Config{
			Service: "app", Version: "v1", RunDirectory: ".gamal", Network: "gamal", PrimaryRole: "web",
			LockTimeout: 7 * time.Minute,
			Roles:       []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: exec,
		Opt:  Options{Out: io.Discard, Err: io.Discard},
	}
	if err := e.withLock(context.Background(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(scripts) != 1 || !strings.Contains(scripts[0], "now + 420") || !strings.Contains(scripts[0], "token.tmp") {
		t.Fatalf("automatic acquire script missing ttl/token: %v", scripts)
	}
	if len(argvs) != 1 || !strings.Contains(argvs[0][2], "token") {
		t.Fatalf("automatic release did not check ownership token: %v", argvs)
	}

	scripts = nil
	if err := e.LockAcquire(context.Background(), "maintenance"); err != nil {
		t.Fatal(err)
	}
	if len(scripts) != 1 || strings.Contains(scripts[0], "> .gamal/lock-app/expires.tmp") || strings.Contains(scripts[0], "> .gamal/lock-app/token.tmp") {
		t.Fatalf("manual lock unexpectedly wrote expiry/token: %v", scripts)
	}
}
