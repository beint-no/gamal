package docker

import (
	"encoding/base64"
	"errors"
	"os/exec"
	"path/filepath"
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
	if err := exec.Command("sh", "-c", AcquireLock(dir, encoded)).Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("sh", "-c", AcquireLock(dir, encoded)).Run(); commandExitCode(err) != LockHeldExitCode {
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
