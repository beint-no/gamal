package config_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/envfile"
)

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func loadFixture(t *testing.T, yml, secrets string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", yml)
	if secrets != "" {
		write(t, dir, ".gamal/secrets", secrets)
	}
	cfg, err := config.Load(config.LoadOptions{
		Root:    dir,
		File:    "config/deploy.yml",
		Version: "abc123def",
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

const singleHostApp = `
service: shop
image: shop
retain_containers: 1

servers:
  web:
    - 192.0.2.10

proxy:
  ssl: true
  host: shop.example.com
  app_port: 8080
  response_timeout: 600
  buffering:
    responses: false
  healthcheck:
    path: /actuator/health

registry:
  server: 127.0.0.1:5000
  username: local
  password: local

builder:
  arch: amd64
  context: "."
  driver: docker

ssh:
  user: ubuntu

env:
  clear:
    APP_DB_URL: jdbc:postgresql://127.0.0.1:5432/shop
    APP_DB_USER: shop
  secret:
    - API_KEY
    - DB_PASSWORD_PROD
`

func TestLoadSingleHostShape(t *testing.T) {
	cfg := loadFixture(t, singleHostApp, "API_KEY=k\nDB_PASSWORD_PROD=p\n")
	if cfg.Service != "shop" {
		t.Fatalf("service %q", cfg.Service)
	}
	if cfg.SSH.User != "ubuntu" {
		t.Fatalf("ssh user %q", cfg.SSH.User)
	}
	if cfg.RetainContainers != 1 {
		t.Fatalf("retain %d", cfg.RetainContainers)
	}
	if len(cfg.Roles) != 1 || cfg.Roles[0].Name != "web" {
		t.Fatalf("roles %+v", cfg.Roles)
	}
	if cfg.PrimaryHost() != "192.0.2.10" {
		t.Fatalf("host %q", cfg.PrimaryHost())
	}
	p := cfg.Roles[0].Proxy
	if p == nil || !p.SSL || p.AppPort != 8080 || p.Hosts[0] != "shop.example.com" {
		t.Fatalf("proxy %+v", p)
	}
	if p.BufferResponses {
		t.Fatal("buffering.responses should be false")
	}
	if p.ResponseTimeout == nil || *p.ResponseTimeout != 600*time.Second {
		t.Fatalf("response timeout %+v", p.ResponseTimeout)
	}
	if cfg.Repository() != "127.0.0.1:5000/shop" {
		t.Fatalf("repo %q", cfg.Repository())
	}
	if cfg.AbsoluteImage() != "127.0.0.1:5000/shop:abc123def" {
		t.Fatalf("image %q", cfg.AbsoluteImage())
	}
}

func TestServersOptionsAndHosts(t *testing.T) {
	yml := `
service: billing
image: billing
retain_containers: 1
deploy_timeout: 180
servers:
  web:
    hosts:
      - 192.0.2.10
    options:
      network: billing-ipv6
proxy:
  ssl: true
  hosts:
    - app.example.com
    - alt.example.com
  app_port: 8080
  healthcheck:
    path: /auth/login
    interval: 2
    timeout: 15
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
builder:
  arch: amd64
  context: "."
  driver: docker
volumes:
  - /var/lib/billing-logs:/var/log/billing
ssh:
  user: ubuntu
env:
  clear:
    PRODUCTION: true
  secret:
    - DB_PASSWORD_PROD
`
	cfg := loadFixture(t, yml, "DB_PASSWORD_PROD=secret\n")
	role := cfg.Roles[0]
	if network, ok := role.Options["network"].(string); !ok || network != "billing-ipv6" {
		t.Fatalf("options %+v", role.Options)
	}
	if len(role.Proxy.Hosts) != 2 {
		t.Fatalf("hosts %v", role.Proxy.Hosts)
	}
	if role.Env.Clear["PRODUCTION"] != "true" {
		t.Fatalf("bool env %q", role.Env.Clear["PRODUCTION"])
	}
	args := docker.RunApp(cfg, role, "192.0.2.10", cfg.Version, "host-abc")
	joined := join(args)
	for _, want := range []string{
		"--name billing-web-abc123def",
		"--network gamal",
		"--network billing-ipv6",
		"--volume /var/lib/billing-logs:/var/log/billing",
		"--label service=billing",
		"--env PRODUCTION=true",
		"--env-file .gamal/apps/billing/env/roles/web.env",
		"127.0.0.1:5000/billing:abc123def",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
	proxy := docker.ProxyDeploy(cfg, role, "deadbeef")
	pj := join(proxy)
	for _, want := range []string{
		"gamal proxyd deploy billing-web",
		"--target=deadbeef:8080",
		"--host=app.example.com",
		"--host=alt.example.com",
		"--tls",
		"--deploy-timeout=180s",
		"--health-check-path=/auth/login",
		"--health-check-interval=2s",
		"--health-check-timeout=15s",
	} {
		if !strings.Contains(pj, want) {
			t.Fatalf("missing %q in %s", want, pj)
		}
	}
}

func TestDestinationMerge(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", `
service: billing
image: billing
servers:
  web:
    - 192.0.2.10
proxy:
  ssl: true
  hosts: [app.example.com]
  healthcheck:
    path: /auth/login
    timeout: 15
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
builder:
  arch: amd64
  context: "."
  driver: docker
ssh:
  user: ubuntu
env:
  clear:
    PRODUCTION: true
    API_URL: https://api.example.com
  secret: [DB_PASSWORD_PROD]
`)
	write(t, dir, "config/deploy.staging.yml", `
service: billing-test
image: billing-test
proxy:
  hosts: [app-test.example.com]
  healthcheck:
    path: /actuator/health
    timeout: 120
env:
  clear:
    PRODUCTION: false
    API_URL: https://api-test.example.com
  secret: [DB_PASSWORD_PROD]
`)
	write(t, dir, ".gamal/secrets.staging", "DB_PASSWORD_PROD=x\n")
	cfg, err := config.Load(config.LoadOptions{
		Root:        dir,
		File:        "config/deploy.yml",
		Destination: "staging",
		Version:     "v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Service != "billing-test" {
		t.Fatalf("service %q", cfg.Service)
	}
	if cfg.Roles[0].Proxy.Hosts[0] != "app-test.example.com" {
		t.Fatalf("hosts %v", cfg.Roles[0].Proxy.Hosts)
	}
	if cfg.Roles[0].Proxy.HealthPath != "/actuator/health" {
		t.Fatalf("health %q", cfg.Roles[0].Proxy.HealthPath)
	}
	if cfg.Roles[0].Env.Clear["PRODUCTION"] != "false" {
		t.Fatalf("env overlay %v", cfg.Roles[0].Env.Clear)
	}
	if cfg.LockDir() != ".gamal/lock-billing-test-staging" {
		t.Fatalf("lock dir %q", cfg.LockDir())
	}
	if cfg.Roles[0].ContainerName(cfg, "v1") != "billing-test-web-staging-v1" {
		t.Fatalf("container %q", cfg.Roles[0].ContainerName(cfg, "v1"))
	}
}

func TestEnvFile(t *testing.T) {
	got := envfile.Encode(map[string]string{"foo": "bar", "baz": "haz"}, []string{"foo", "baz"})
	if got != "foo=bar\nbaz=haz\n" {
		t.Fatalf("%q", got)
	}
	got = envfile.Encode(map[string]string{"foo": "hello\nthere"}, []string{"foo"})
	if got != "foo=hello\\nthere\n" {
		t.Fatalf("%q", got)
	}
	got = envfile.Encode(nil, nil)
	if got != "\n" {
		t.Fatalf("%q", got)
	}
}

func TestAbsoluteConfigInfersRoot(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", singleHostApp)
	write(t, dir, ".gamal/secrets", "API_KEY=k\nDB_PASSWORD_PROD=p\n")
	cfg, err := config.Load(config.LoadOptions{
		File:    filepath.Join(dir, "config/deploy.yml"),
		Version: "v",
		Root:    t.TempDir(), // unrelated cwd/root
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Root != dir {
		t.Fatalf("root %q want %q", cfg.Root, dir)
	}
	if _, err := cfg.SecretValue("API_KEY"); err != nil {
		t.Fatal(err)
	}
}

func TestSecretAlias(t *testing.T) {
	cfg := loadFixture(t, `
service: app
image: app
servers:
  web: [10.0.0.1]
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
builder:
  arch: amd64
  context: "."
  driver: docker
env:
  secret:
    - DB_PASS:DB_PASSWORD_PROD
`, "DB_PASSWORD_PROD=hunter2\n")
	vals, keys, err := cfg.ResolvedSecrets(cfg.Roles[0].Env.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	if vals["DB_PASS"] != "hunter2" || keys[0] != "DB_PASS" {
		t.Fatalf("%v %v", vals, keys)
	}
}

func TestFilterRejectsUnmatchedRolesAndHosts(t *testing.T) {
	cfg := loadFixture(t, singleHostApp, "API_KEY=k\nDB_PASSWORD_PROD=p\n")
	if err := cfg.Filter(nil, []string{"missing"}, false); err == nil || !strings.Contains(err.Error(), "no --roles match") {
		t.Fatalf("unexpected role filter error: %v", err)
	}

	cfg = loadFixture(t, singleHostApp, "API_KEY=k\nDB_PASSWORD_PROD=p\n")
	if err := cfg.Filter([]string{"192.0.2.1"}, nil, false); err == nil || !strings.Contains(err.Error(), "no --hosts match") {
		t.Fatalf("unexpected host filter error: %v", err)
	}
}

func TestFilterSelectsPrimaryRoleOnRemainingHost(t *testing.T) {
	cfg := loadFixture(t, `
service: app
image: app
servers:
  web: [10.0.0.1]
  workers: [10.0.0.2]
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
`, "")
	if err := cfg.Filter([]string{"10.0.0.2"}, nil, false); err != nil {
		t.Fatal(err)
	}
	if cfg.PrimaryRole != "workers" || cfg.PrimaryHost() != "10.0.0.2" {
		t.Fatalf("primary role/host %s/%s", cfg.PrimaryRole, cfg.PrimaryHost())
	}
}

func TestPrimaryRoleAndHostsAreOrderedFirst(t *testing.T) {
	cfg := loadFixture(t, `
service: app
image: app
servers:
  jobs:
    hosts: [10.0.0.2, 10.0.0.1]
    proxy: true
  web: [10.0.0.1]
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
`, "")
	if hosts := cfg.Hosts(); len(hosts) != 2 || hosts[0] != "10.0.0.1" {
		t.Fatalf("host order %v", hosts)
	}
	if hosts := cfg.ProxyHosts(); len(hosts) != 2 || hosts[0] != "10.0.0.1" {
		t.Fatalf("proxy host order %v", hosts)
	}
	roles := cfg.RolesOn("10.0.0.1")
	if len(roles) != 2 || roles[0].Name != "web" {
		t.Fatalf("role order %v", roles)
	}
}

func TestInvalidRoleProxyIsRejected(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", `
service: app
image: app
servers:
  web:
    hosts: [10.0.0.1]
    proxy: invalid
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
`)
	_, err := config.Load(config.LoadOptions{Root: dir, Version: "v1"})
	if err == nil || !strings.Contains(err.Error(), "servers/web") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCustomTLSIsRejected(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", `
service: app
image: app
servers: [10.0.0.1]
proxy:
  host: app.example.com
  ssl:
    certificate_pem: CERT
    private_key_pem: KEY
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
`)
	_, err := config.Load(config.LoadOptions{Root: dir, Version: "v1", SkipSecrets: true})
	if err == nil || !strings.Contains(err.Error(), "proxy/ssl: should be true or false") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDisabledProxyHasNoProxyHosts(t *testing.T) {
	cfg := loadFixture(t, `
service: app
image: app
servers: [10.0.0.1]
proxy: false
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
`, "")
	if hosts := cfg.ProxyHosts(); len(hosts) != 0 {
		t.Fatalf("proxy hosts %v", hosts)
	}
}

func TestGitVersionMarksDefaultBuildContextDirty(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", `
service: app
image: app
servers: [127.0.0.1]
registry:
  server: 127.0.0.1:5000
  username: local
  password: local
`)
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.name", "Test User")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "initial")
	write(t, dir, "uncommitted.txt", "dirty\n")

	cfg, err := config.Load(config.LoadOptions{Root: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfg.Version, "_uncommitted_") {
		t.Fatalf("dirty version %q", cfg.Version)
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

func join(args []string) string {
	return strings.Join(args, " ")
}

func TestUnknownKeysAreRejectedAndTheRegistryIsOptional(t *testing.T) {
	cfg := loadFixture(t, "service: shop\nservers: [127.0.0.1]\nenv:\n  PLAIN: \"1\"\n", "")
	if cfg.AbsoluteImage() != "shop:abc123def" {
		t.Errorf("image %s", cfg.AbsoluteImage())
	}
	for yml, want := range map[string]string{
		"service: shop\nservers: [127.0.0.1]\nnetwrok: x\n":                           "unknown key netwrok",
		"service: shop\nservers: [127.0.0.1]\nproxy:\n  healthcheck:\n    pth: /up\n": "unknown key proxy/healthcheck/pth",
		"service: shop\nservers:\n  web:\n    hosts: [127.0.0.1]\n    optons: {}\n":   "unknown key servers/web/optons",
		"service: shop\nservers: [127.0.0.1]\nenv:\n  clear: {}\n  tags: {}\n":        "unknown key env/tags",
	} {
		dir := t.TempDir()
		write(t, dir, "config/deploy.yml", yml)
		_, err := config.Load(config.LoadOptions{Root: dir, Version: "v1", SkipSecrets: true})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %s", yml, err, want)
		}
	}
}

func TestValuesOfTheWrongKindAreRejected(t *testing.T) {
	for yml, want := range map[string]string{
		"deploy_timeout: 3min":                      "deploy_timeout: should be seconds or a duration",
		"retain_containers: many":                   "retain_containers: should be a whole number",
		"builder: docker":                           "builder: should be a mapping",
		"proxy: {forward_headers: yes}":             "proxy/forward_headers: should be true or false",
		"proxy: {buffering: {requests: no}}":        "proxy/buffering/requests: should be true or false",
		"proxy: {healthcheck: /up}":                 "proxy/healthcheck: should be a mapping",
		"proxy: {response_timeout: 90x}":            "proxy/response_timeout: should be seconds or a duration",
		"env: {LIST: [a, b]}":                       "env: should be a mapping of names to values",
		"env: {clear: {LIST: [a, b]}, secret: KEY}": "env/clear: should be a mapping of names to values",
		"env: [KEY]":                                "env: should be a mapping of names to values",
	} {
		dir := t.TempDir()
		write(t, dir, "config/deploy.yml", "service: shop\nservers: [127.0.0.1]\n"+yml+"\n")
		_, err := config.Load(config.LoadOptions{Root: dir, Version: "v1", SkipSecrets: true})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %s", yml, err, want)
		}
	}
}

func TestEnvValuesReachTheContainerAsWritten(t *testing.T) {
	cfg := loadFixture(t, `
service: shop
servers: [127.0.0.1]
deploy_timeout: 1.50
drain_timeout: 1m30s
env: {DATE: 2026-01-02, VERSION: 1.10, CODE: 0123, BIG: 1384972375796519, PORT: 8080, ON: true, QUOTED: "007", EMPTY: }
`, "")
	want := map[string]string{
		"DATE": "2026-01-02", "VERSION": "1.10", "CODE": "0123", "BIG": "1384972375796519",
		"PORT": "8080", "ON": "true", "QUOTED": "007", "EMPTY": "",
	}
	if !maps.Equal(cfg.Env.Clear, want) {
		t.Errorf("env %v, want %v", cfg.Env.Clear, want)
	}
	if cfg.DeployTimeout != 1500*time.Millisecond || cfg.DrainTimeout != 90*time.Second {
		t.Errorf("timeouts %s, %s", cfg.DeployTimeout, cfg.DrainTimeout)
	}
}

func TestRoleProxyOverridesSingleSettings(t *testing.T) {
	cfg := loadFixture(t, `
service: shop
servers:
  web: [127.0.0.1]
  api:
    hosts: [127.0.0.1]
    proxy:
      host: api.example.com
      ssl: false
      app_port: 80
      ssl_redirect: false
      buffering: {requests: false, max_response_body: 5}
      logging: {request_headers: [X-Api]}
  worker:
    hosts: [127.0.0.1]
    proxy: false
proxy:
  host: shop.example.com
  ssl: true
  app_port: 8080
  healthcheck: {path: /health, interval: 2}
`, "")
	web, api := cfg.RoleByName("web").Proxy, cfg.RoleByName("api").Proxy
	if !web.SSL || web.AppPort != 8080 || !web.BufferRequests || web.Hosts[0] != "shop.example.com" || web.SSLRedirect != nil {
		t.Errorf("web proxy %+v", web)
	}
	if api.SSL || api.AppPort != 80 || api.BufferRequests || !api.BufferResponses || api.MaxResponseBody != "5" ||
		api.SSLRedirect == nil || *api.SSLRedirect || !slices.Equal(api.LogRequestHdrs, []string{"X-Api"}) ||
		!slices.Equal(api.Hosts, []string{"api.example.com"}) {
		t.Errorf("api proxy did not override: %+v", api)
	}
	if api.HealthPath != "/health" || *api.HealthInterval != 2*time.Second {
		t.Errorf("api proxy did not inherit: %+v", api)
	}
	if cfg.RoleByName("worker").Proxy != nil {
		t.Error("worker has a proxy")
	}
}

func TestEmptyClearSectionIsNotAVariable(t *testing.T) {
	cfg := loadFixture(t, "service: shop\nservers: [127.0.0.1]\nenv:\n  clear:\n    # PORT: 8080\n", "")
	if len(cfg.Env.Clear) != 0 {
		t.Errorf("env %q, want none", cfg.Env.Clear)
	}
}

func TestDestinationCanReplaceHostWithHosts(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", "service: shop\nservers: [127.0.0.1]\nproxy:\n  host: shop.example.com\n")
	write(t, dir, "config/deploy.staging.yml", "proxy:\n  host:\n  hosts: [a.example.com, b.example.com]\n")
	cfg, err := config.Load(config.LoadOptions{Root: dir, Destination: "staging", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.example.com", "b.example.com"}; !slices.Equal(cfg.Proxy.Hosts, want) {
		t.Errorf("hosts %q, want %q", cfg.Proxy.Hosts, want)
	}
}

func TestServerHostsOfTheWrongKindAreRejected(t *testing.T) {
	for _, servers := range []string{
		"{web: {hosts: {10.0.0.1: primary}}}",
		"{web: {hosts: [[10.0.0.1, 10.0.0.2], 10.0.0.3]}}",
		"[[10.0.0.1, 10.0.0.2], 10.0.0.3]",
		"[null]",
		"[\"\"]",
		"{web: [10.0.0.1, null]}",
		"{web: [{\"\": primary}]}",
	} {
		dir := t.TempDir()
		write(t, dir, "config/deploy.yml", "service: shop\nservers: "+servers+"\n")
		cfg, err := config.Load(config.LoadOptions{Root: dir, Version: "v1"})
		if err == nil {
			t.Errorf("%s: accepted as hosts %q", servers, cfg.Hosts())
		} else if !strings.Contains(err.Error(), "hosts: ") {
			t.Errorf("%s: got %v", servers, err)
		}
	}
}

func TestProxySSLAcceptsNullClearAndStringBool(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", "service: shop\nservers: [127.0.0.1]\nproxy:\n  host: shop.example.com\n  ssl: true\n")
	write(t, dir, "config/deploy.staging.yml", "proxy:\n  ssl:\n")
	cfg, err := config.Load(config.LoadOptions{Root: dir, Destination: "staging", Version: "v1"})
	if err != nil {
		t.Fatalf("null ssl overlay: %v", err)
	}
	if cfg.Proxy.SSL {
		t.Error("null ssl overlay left SSL enabled")
	}

	cfg = loadFixture(t, "service: shop\nservers: [127.0.0.1]\nproxy:\n  host: shop.example.com\n  ssl: \"true\"\n", "")
	if !cfg.Proxy.SSL {
		t.Error("string ssl \"true\" did not enable SSL")
	}
}

func TestBuilderEmptyArchAndNullAttestations(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", `
service: shop
servers: [127.0.0.1]
builder:
  driver: docker
  arch: amd64
  provenance: mode=min
  sbom: true
`)
	write(t, dir, "config/deploy.staging.yml", `
builder:
  arch: []
  provenance:
  sbom:
`)
	cfg, err := config.Load(config.LoadOptions{Root: dir, Destination: "staging", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Builder.Arches) != 0 {
		t.Errorf("arches %q, want empty", cfg.Builder.Arches)
	}
	if cfg.Builder.Provenance != nil {
		t.Errorf("provenance %q, want nil", *cfg.Builder.Provenance)
	}
	if cfg.Builder.SBOM != nil {
		t.Errorf("sbom %q, want nil", *cfg.Builder.SBOM)
	}
	cmd := join(docker.Build(cfg, false))
	if strings.Contains(cmd, "--platform") {
		t.Errorf("unexpected --platform in %s", cmd)
	}
	if !strings.Contains(cmd, "--provenance false") || !strings.Contains(cmd, "--sbom false") {
		t.Errorf("missing default docker-driver attestation flags in %s", cmd)
	}
}

func TestRoleNullLoggingInheritsTopLevel(t *testing.T) {
	cfg := loadFixture(t, `
service: shop
logging:
  driver: syslog
  options:
    syslog-address: tcp://127.0.0.1:514
servers:
  web:
    hosts: [127.0.0.1]
    logging:
      # driver: json-file
`, "")
	want := []string{"--log-driver", "syslog", "--log-opt", "syslog-address=tcp://127.0.0.1:514"}
	if got := cfg.LoggingArgs(cfg.Roles[0]); !slices.Equal(got, want) {
		t.Errorf("logging args %q, want %q", got, want)
	}
}

func TestRoleSecretAliasOverridesTopLevelWithoutDuplicates(t *testing.T) {
	cfg := loadFixture(t, `
service: shop
servers:
  web: [127.0.0.1]
  worker:
    hosts: [127.0.0.1]
    env:
      secret:
        - DB_PASS:DB_PASS_WORKER
env:
  secret:
    - API_KEY
    - DB_PASS:DB_PASS_WEB
`, "API_KEY=k\nDB_PASS_WEB=web\nDB_PASS_WORKER=worker\n")
	worker := cfg.RoleByName("worker")
	if want := []string{"API_KEY", "DB_PASS:DB_PASS_WORKER"}; !slices.Equal(worker.Env.Secrets, want) {
		t.Fatalf("worker secrets %q, want %q", worker.Env.Secrets, want)
	}
	vals, keys, err := cfg.ResolvedSecrets(worker.Env.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := envfile.Encode(vals, keys), "API_KEY=k\nDB_PASS=worker\n"; got != want {
		t.Errorf("envfile %q, want %q", got, want)
	}

	// Duplicate target keys passed directly to ResolvedSecrets should not repeat in order.
	vals, keys, err = cfg.ResolvedSecrets([]string{"DB_PASS:DB_PASS_WEB", "DB_PASS:DB_PASS_WORKER"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"DB_PASS"}; !slices.Equal(keys, want) || vals["DB_PASS"] != "worker" {
		t.Errorf("resolved %v %q, want [DB_PASS]=worker", vals, keys)
	}
}

func TestProxyLogsDirWithTrailingSlashRunDirectory(t *testing.T) {
	cfg := loadFixture(t, "service: shop\nservers: [127.0.0.1]\nrun_directory: .gamal/\n", "")
	if got := cfg.ProxyLogsDir(); got != "gamal-proxy-logs" {
		t.Errorf("ProxyLogsDir = %q, want gamal-proxy-logs", got)
	}
}

func TestLockTimeoutDefaultsAndValidation(t *testing.T) {
	cfg := loadFixture(t, "service: shop\nservers: [127.0.0.1]\n", "")
	if cfg.LockTimeout != config.DefaultLockTO {
		t.Fatalf("default LockTimeout = %s, want %s", cfg.LockTimeout, config.DefaultLockTO)
	}

	cfg = loadFixture(t, "service: shop\nservers: [127.0.0.1]\ndeploy_timeout: 180\ndrain_timeout: 30\n", "")
	if cfg.LockTimeout != config.DefaultLockTO {
		t.Fatalf("reai-sized LockTimeout = %s, want %s", cfg.LockTimeout, config.DefaultLockTO)
	}

	cfg = loadFixture(t, "service: shop\nservers: [127.0.0.1]\ndeploy_timeout: 10m\ndrain_timeout: 1m\n", "")
	if want := 16 * time.Minute; cfg.LockTimeout != want {
		t.Fatalf("scaled LockTimeout = %s, want %s", cfg.LockTimeout, want)
	}

	cfg = loadFixture(t, "service: shop\nservers: [127.0.0.1]\nlock_timeout: 5m\n", "")
	if want := 5 * time.Minute; cfg.LockTimeout != want {
		t.Fatalf("explicit LockTimeout = %s, want %s", cfg.LockTimeout, want)
	}

	for _, yml := range []string{
		"service: shop\nservers: [127.0.0.1]\nlock_timeout: 0\n",
		"service: shop\nservers: [127.0.0.1]\nlock_timeout: -5s\n",
	} {
		dir := t.TempDir()
		write(t, dir, "config/deploy.yml", yml)
		_, err := config.Load(config.LoadOptions{Root: dir, Version: "v1", SkipSecrets: true})
		if err == nil || !strings.Contains(err.Error(), "lock_timeout must be greater than zero") {
			t.Fatalf("%q: got %v, want positive lock_timeout error", yml, err)
		}
	}

	dir := t.TempDir()
	write(t, dir, "config/deploy.yml", "service: shop\nservers: [127.0.0.1]\nlock_timeout: 5m\n")
	write(t, dir, "config/deploy.staging.yml", "lock_timeout:\n")
	cfg, err := config.Load(config.LoadOptions{Root: dir, Destination: "staging", Version: "v1", SkipSecrets: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LockTimeout != config.DefaultLockTO {
		t.Fatalf("null overlay LockTimeout = %s, want %s", cfg.LockTimeout, config.DefaultLockTO)
	}
}
