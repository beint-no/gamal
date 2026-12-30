package docker

import (
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/beint-no/gamal/internal/config"
)

func TestProxyFlags(t *testing.T) {
	cfg := &config.Config{
		Service:       "app",
		DeployTimeout: 30 * time.Second,
		DrainTimeout:  30 * time.Second,
	}
	role := config.Role{
		Name: "web",
		Proxy: &config.Proxy{
			Enabled:         true,
			SSL:             true,
			Hosts:           []string{"example.com", "other.example"},
			AppPort:         8080,
			BufferRequests:  true,
			BufferResponses: false,
			LogRequestHdrs:  []string{"Cache-Control", "User-Agent"},
			ForwardHeaders:  new(true),
		},
	}
	args := ProxyDeploy(cfg, role, "abc")
	got := strings.Join(args, " ")
	wants := []string{
		"docker exec gamal-proxy gamal proxyd deploy app-web",
		"--target=abc:8080",
		"--host=example.com",
		"--host=other.example",
		"--tls",
		"--buffer-requests",
		"--buffer-responses=false",
		"--forward-headers",
		"--log-request-header=Cache-Control",
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Fatalf("missing %q in %s", w, got)
		}
	}
}

func TestDockerDriverBuildLoadsLocally(t *testing.T) {
	cfg := &config.Config{
		Service:  "web-app",
		Image:    "app",
		Version:  "abc",
		Registry: config.Registry{Server: "127.0.0.1:5000"},
		Builder: config.Builder{
			Driver:     "docker",
			Arches:     []string{"amd64"},
			Context:    ".",
			Dockerfile: "Dockerfile",
		},
	}
	got := strings.Join(Build(cfg, false), " ")
	wants := []string{
		"docker build",
		"--platform linux/amd64",
		"-t 127.0.0.1:5000/app:abc",
		"-t 127.0.0.1:5000/app:latest",
		"--label service=web-app",
		"--file Dockerfile",
		"--provenance false",
		"--sbom false",
	}
	if strings.Contains(got, "buildx") || strings.Contains(got, "output=type=registry") {
		t.Fatalf("docker driver should not use buildx registry export: %s", got)
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Fatalf("missing %q in %s", w, got)
		}
	}
}

func TestDockerDriverHonorsExplicitProvenance(t *testing.T) {
	p := "mode=min"
	s := "true"
	cfg := &config.Config{
		Service:  "app",
		Image:    "app",
		Version:  "abc",
		Registry: config.Registry{Server: "127.0.0.1:5000"},
		Builder: config.Builder{
			Driver:     "docker",
			Dockerfile: "Dockerfile",
			Provenance: &p,
			SBOM:       &s,
		},
	}
	got := strings.Join(Build(cfg, false), " ")
	if !strings.Contains(got, "--provenance mode=min") || !strings.Contains(got, "--sbom true") {
		t.Fatalf("%s", got)
	}
	if strings.Contains(got, "--provenance false") || strings.Contains(got, "--sbom false") {
		t.Fatalf("explicit provenance/sbom should win: %s", got)
	}
}

func TestExtraNetworks(t *testing.T) {
	roles := []config.Role{
		{Name: "web", Options: map[string]any{"network": "app-ipv6"}},
		{Name: "web", Options: map[string]any{"network": "app-ipv6"}},
		{Name: "jobs", Options: map[string]any{"network": "gamal"}},
	}
	got := ExtraNetworks(&config.Config{Network: "gamal", Roles: roles})
	if len(got) != 1 || got[0] != "app-ipv6" {
		t.Fatalf("%v", got)
	}
}

func TestExtractVersion(t *testing.T) {
	if got := ExtractVersion("app-web-abcdef", "app-web"); got != "abcdef" {
		t.Fatalf("%q", got)
	}
	if got := ExtractVersion("app-web-staging-abcdef", "app-web-staging"); got != "abcdef" {
		t.Fatalf("%q", got)
	}
}

func TestLockCommandsUseDistinctExitCodes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lock with spaces")
	details := "Locked by: test\nMessage: Automatic deploy lock"
	encoded := base64.StdEncoding.EncodeToString([]byte(details))
	if err := exec.Command("sh", "-c", AcquireLock(dir, encoded, 10*time.Minute, "tok1")).Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("sh", "-c", AcquireLock(dir, encoded, 10*time.Minute, "tok2")).Run(); commandExitCode(err) != LockHeldExitCode {
		t.Fatalf("second acquire exit code %d: %v", commandExitCode(err), err)
	}
	status := LockStatus(dir)
	out, err := exec.Command(status[0], status[1:]...).Output()
	if err != nil || string(out) != details {
		t.Fatalf("status %q, %v", out, err)
	}
	release := ReleaseLock(dir)
	if err := exec.Command(release[0], release[1:]...).Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(status[0], status[1:]...).Run(); commandExitCode(err) != LockMissingExitCode {
		t.Fatalf("missing status exit code %d: %v", commandExitCode(err), err)
	}
	if err := exec.Command(release[0], release[1:]...).Run(); commandExitCode(err) != LockMissingExitCode {
		t.Fatalf("missing release exit code %d: %v", commandExitCode(err), err)
	}
}

func TestExpiredAutomaticLockIsReplacedAndOwnedReleaseProtectsNewHolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lock with spaces")
	oldDetails := "Locked by: alice\nVersion: v1\nMessage: Automatic deploy lock"
	newDetails := "Locked by: bob\nVersion: v2\nMessage: Automatic deploy lock"
	oldEnc := base64.StdEncoding.EncodeToString([]byte(oldDetails))
	newEnc := base64.StdEncoding.EncodeToString([]byte(newDetails))

	if out, err := exec.Command("sh", "-c", AcquireLock(dir, oldEnc, 10*time.Minute, "token-a")).CombinedOutput(); err != nil {
		t.Fatalf("first acquire failed: %v\n%s", err, out)
	}
	// While unexpired, a second acquire fails with LockHeldExitCode.
	if err := exec.Command("sh", "-c", AcquireLock(dir, newEnc, 10*time.Minute, "token-b")).Run(); commandExitCode(err) != LockHeldExitCode {
		t.Fatalf("unexpired second acquire exit code %d: %v", commandExitCode(err), err)
	}

	// Expire the lock on disk and verify the next acquire replaces it and prints the old details.
	if err := os.WriteFile(filepath.Join(dir, "expires"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", AcquireLock(dir, newEnc, 10*time.Minute, "token-b"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("expired lock replacement failed: %v\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Replacing expired deploy lock:") || !strings.Contains(stderr.String(), "Locked by: alice") {
		t.Fatalf("expected expired lock details on stderr, got %q", stderr.String())
	}
	status := LockStatus(dir)
	out, err := exec.Command(status[0], status[1:]...).Output()
	if err != nil || string(out) != newDetails {
		t.Fatalf("status after replace = %q, %v", out, err)
	}

	// Stale holder releasing with token-a must NOT remove token-b's lock.
	relA := ReleaseOwnedLock(dir, "token-a")
	if out, err := exec.Command(relA[0], relA[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("stale owned release failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("stale owned release deleted active lock: %v", err)
	}

	// Active holder releasing with token-b removes the lock.
	relB := ReleaseOwnedLock(dir, "token-b")
	if out, err := exec.Command(relB[0], relB[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("active owned release failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("active owned release did not remove lock: %v", err)
	}

	// Releasing an already-missing lock with an ownership token succeeds cleanly.
	if out, err := exec.Command(relB[0], relB[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("idempotent owned release failed: %v\n%s", err, out)
	}
}

func TestManualLockNeverExpires(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lock-manual")
	details := "Locked by: admin\nMessage: maintenance"
	encoded := base64.StdEncoding.EncodeToString([]byte(details))
	if out, err := exec.Command("sh", "-c", AcquireLock(dir, encoded, 0, "")).CombinedOutput(); err != nil {
		t.Fatalf("manual acquire failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "expires")); !os.IsNotExist(err) {
		t.Fatalf("manual lock unexpectedly created expires file: %v", err)
	}
	if err := exec.Command("sh", "-c", AcquireLock(dir, encoded, 10*time.Minute, "tok")).Run(); commandExitCode(err) != LockHeldExitCode {
		t.Fatalf("auto acquire over manual lock exit code %d, want %d", commandExitCode(err), LockHeldExitCode)
	}
}

func TestReplacingExpiredLockSurvivesClosedStderr(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lock-closed-stderr")
	oldEnc := base64.StdEncoding.EncodeToString([]byte("Locked by: alice\nMessage: Automatic deploy lock"))
	newEnc := base64.StdEncoding.EncodeToString([]byte("Locked by: bob\nMessage: Automatic deploy lock"))
	if err := exec.Command("sh", "-c", AcquireLock(dir, oldEnc, 10*time.Minute, "tok1")).Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "expires"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close() // close read end so writes to w trigger SIGPIPE
	defer w.Close()

	cmd := exec.Command("sh", "-c", AcquireLock(dir, newEnc, 10*time.Minute, "tok2"))
	cmd.Stderr = w
	if err := cmd.Run(); err != nil {
		t.Fatalf("expired lock replacement failed with closed stderr: %v", err)
	}
	status := LockStatus(dir)
	out, err := exec.Command(status[0], status[1:]...).Output()
	if err != nil || !strings.Contains(string(out), "Locked by: bob") {
		t.Fatalf("unexpected lock status after closed-stderr replace: %q, %v", out, err)
	}
}

func TestAppRemovalCommandsIncludeRoleAndDestination(t *testing.T) {
	cfg := &config.Config{Service: "app", Destination: "staging"}
	role := config.Role{Name: "workers"}
	for name, args := range map[string][]string{
		"list":  PSAll(cfg),
		"prune": PruneAppContainers(cfg, role),
	} {
		joined := strings.Join(args, " ")
		filters := []string{"label=service=app", "label=destination=staging"}
		if name == "prune" {
			filters = append(filters, "label=role=workers")
		}
		for _, filter := range filters {
			if !strings.Contains(joined, filter) {
				t.Fatalf("%s missing %s: %s", name, filter, joined)
			}
		}
	}
}

func TestContainerStateQueryIncludesServiceRoleAndDestination(t *testing.T) {
	cfg := &config.Config{Service: "app", Destination: "staging"}
	role := config.Role{Name: "workers"}
	joined := strings.Join(ListContainerStates(cfg, &role), " ")
	for _, want := range []string{
		"label=service=app", "label=destination=staging", "label=role=workers",
		"{{.Names}}\t{{.State}}",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
}

func commandExitCode(err error) int {
	if err == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	return -1
}

func TestProxyRunKeepsStateAndLogsOnTheHost(t *testing.T) {
	cfg := &config.Config{RunDirectory: ".gamal", Network: "gamal"}
	want := `mkdir -p -m 700 "$PWD"/.gamal/proxy/data "$PWD"/gamal-proxy-logs && ` +
		`echo $(cat .gamal/proxy/options 2>/dev/null || echo '--publish 80:80 --publish 443:443 --log-opt max-size=10m') ` +
		config.ProxyImage() + ` | xargs docker run --name gamal-proxy --network gamal --detach --restart unless-stopped ` +
		`--user "$(id -u):$(id -g)" --label service=gamal-proxy ` +
		`--volume "$PWD"/.gamal/proxy/data:/data --volume "$PWD"/gamal-proxy-logs:/var/log/gamal-proxy`
	if got := ProxyRun(cfg); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestFractionalSecondsAndNetworkLists(t *testing.T) {
	interval := 500 * time.Millisecond
	cfg := &config.Config{Service: "app", Network: "gamal", DeployTimeout: 90 * time.Second, Roles: []config.Role{{
		Name: "web", Proxy: &config.Proxy{Enabled: true, AppPort: 80, HealthInterval: &interval},
		Options: map[string]any{"network": []any{"mail", "gamal", "ads"}},
	}}}
	command := strings.Join(ProxyDeploy(cfg, cfg.Roles[0], "id"), " ")
	for _, want := range []string{"--health-check-interval=0.5s", "--deploy-timeout=90s"} {
		if !strings.Contains(command, want) {
			t.Errorf("missing %s in %s", want, command)
		}
	}
	if got := ExtraNetworks(cfg); !slices.Equal(got, []string{"ads", "mail"}) {
		t.Errorf("networks %v", got)
	}
	if stopped := strings.Join(ListStoppedIDs(cfg), " "); !strings.Contains(stopped, "label=destination= ") {
		t.Errorf("retention spans destinations: %s", stopped)
	}
}

func TestProxyStartOrRunSkipsRunWhenStartSucceeds(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dir, "docker.log")
	dockerStub := filepath.Join(binDir, "docker")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_LOG"
if [ "$1" = "container" ] && [ "$2" = "start" ]; then
  exit "$START_EXIT"
fi
`
	if err := os.WriteFile(dockerStub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		RunDirectory: filepath.Join(dir, ".gamal"),
		Network:      "gamal",
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_LOG", logFile)

	t.Run("start succeeds", func(t *testing.T) {
		_ = os.Remove(logFile)
		t.Setenv("START_EXIT", "0")
		if out, err := exec.Command("sh", "-c", ProxyStartOrRun(cfg)).CombinedOutput(); err != nil {
			t.Fatalf("command failed: %v\n%s", err, out)
		}
		got, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), "run --name") {
			t.Fatalf("docker run executed after docker container start succeeded:\n%s", got)
		}
	})

	t.Run("start fails", func(t *testing.T) {
		_ = os.Remove(logFile)
		t.Setenv("START_EXIT", "1")
		if out, err := exec.Command("sh", "-c", ProxyStartOrRun(cfg)).CombinedOutput(); err != nil {
			t.Fatalf("command failed: %v\n%s", err, out)
		}
		got, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(got), "run --name") {
			t.Fatalf("expected docker run after docker container start failed:\n%s", got)
		}
	})
}

func TestProxyRunQuotesOptionsPathWithSpaces(t *testing.T) {
	dir := t.TempDir()
	runDir := filepath.Join(dir, "my app", ".gamal")
	proxyDir := filepath.Join(runDir, "proxy")
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "options"), []byte("--publish 8080:80\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dir, "docker.log")
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$DOCKER_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{RunDirectory: runDir, Network: "gamal"}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_LOG", logFile)

	if out, err := exec.Command("sh", "-c", ProxyRun(cfg)).CombinedOutput(); err != nil {
		t.Fatalf("ProxyRun failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "--publish 8080:80") {
		t.Fatalf("custom options file was ignored (got %q)", strings.TrimSpace(string(got)))
	}

	cfgSpacedNet := &config.Config{RunDirectory: ".gamal", Network: "my net"}
	if gotCmd := ProxyRun(cfgSpacedNet); !strings.Contains(gotCmd, "--network 'my net'") {
		t.Fatalf("network not quoted in %s", gotCmd)
	}
}

func TestContainerIDQuotesRegexMetacharacters(t *testing.T) {
	args := ContainerID("app-web-1.2.3")
	var filter string
	for i := range len(args) - 1 {
		if args[i] == "--filter" {
			filter = args[i+1]
		}
	}
	pattern, ok := strings.CutPrefix(filter, "name=")
	if !ok {
		t.Fatalf("missing name= filter in %v", args)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("invalid filter regex %q: %v", pattern, err)
	}
	if !re.MatchString("app-web-1.2.3") {
		t.Fatalf("filter %q did not match exact name", pattern)
	}
	if re.MatchString("app-web-1-2-3") {
		t.Fatalf("filter %q falsely matched different name with dashes", pattern)
	}
}

func TestRegistryCacheTrimsTrailingSlashOnServer(t *testing.T) {
	cfg := &config.Config{
		Service:  "app",
		Image:    "app",
		Version:  "v1",
		Registry: config.Registry{Server: "ghcr.io/org/"},
		Builder: config.Builder{
			Driver:     "docker-container",
			Dockerfile: "Dockerfile",
			Cache:      &config.Cache{Type: "registry"},
		},
	}
	got := strings.Join(Build(cfg, false), " ")
	want := "type=registry,ref=ghcr.io/org/app-build-cache"
	if !strings.Contains(got, "--cache-from "+want) || !strings.Contains(got, "--cache-to "+want) {
		t.Fatalf("unexpected cache flags in %s", got)
	}
}
