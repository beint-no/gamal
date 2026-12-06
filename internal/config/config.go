package config

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/beint-no/gamal/internal/version"
)

const (
	DefaultHTTPPort    = 80
	DefaultHTTPSPort   = 443
	DefaultLogMaxSize  = "10m"
	ProxyContainerName = "gamal-proxy"
	DockerNetwork      = "kamal"
	DefaultRetain      = 5
	DefaultDeployTO    = 30 * time.Second
	DefaultDrainTO     = 30 * time.Second
	DefaultReadiness   = 7 * time.Second
	DefaultRestart     = "unless-stopped"
	DefaultPrimaryRole = "web"
	DefaultRunDir      = ".kamal"
	DefaultHooks       = ".kamal/hooks"
	DefaultSecrets     = ".kamal/secrets"
	DefaultLogReqHdrs  = "Cache-Control,Last-Modified"
)

type Config struct {
	Root        string
	File        string
	Destination string
	Version     string
	Secrets     map[string]string

	Service            string
	Image              string
	MinimumVersion     string
	RetainContainers   int
	DeployTimeout      time.Duration
	DrainTimeout       time.Duration
	StopTimeout        *time.Duration
	ReadinessDelay     time.Duration
	RequireDestination bool
	PrimaryRole        string
	AllowEmptyRoles    bool
	HooksPath          string
	SecretsPath        string
	RunDirectory       string
	Labels             map[string]string
	Volumes            []string

	Registry Registry
	Builder  Builder
	SSH      SSH
	Proxy    Proxy
	Env      Env
	Logging  Logging
	Roles    []Role
}

type Registry struct {
	Server   string
	Username string
	Password string
}

type Builder struct {
	Arches     []string
	Driver     string
	Context    string
	Dockerfile string
	Target     string
	Args       map[string]string
	Secrets    []string
	SSH        string
	Provenance *string
	SBOM       *string
	Cache      *Cache
	Remote     string
}

type Cache struct {
	Type    string
	Image   string
	Options string
}

type SSH struct {
	User         string
	Port         int
	Proxy        string
	ProxyCommand string
	Keys         []string
	KeysOnly     bool
	Config       any
	ForwardAgent bool
}

type Proxy struct {
	Enabled         bool
	SSL             bool
	CustomSSL       bool
	Hosts           []string
	AppPort         int
	HealthPath      string
	HealthInterval  *time.Duration
	HealthTimeout   *time.Duration
	ResponseTimeout *time.Duration
	BufferRequests  bool
	BufferResponses bool
	BufferMemory    string
	MaxRequestBody  string
	MaxResponseBody string
	PathPrefixes    []string
	StripPathPrefix *bool
	ForwardHeaders  *bool
	SSLRedirect     *bool
	LogRequestHdrs  []string
	LogResponseHdrs []string
}

type Env struct {
	Clear   map[string]string
	Secrets []string // KEY or KEY:SOURCE
}

type Logging struct {
	Driver  string
	Options map[string]string
}

type Role struct {
	Name          string
	Hosts         []string
	Cmd           string
	Options       map[string]any
	RestartPolicy string
	StopTimeout   *time.Duration
	Env           Env
	Logging       Logging
	Labels        map[string]string
	Proxy         *Proxy
}

func (c *Config) ServiceAndDestination() string {
	if c.Destination == "" {
		return c.Service
	}
	return c.Service + "-" + c.Destination
}

func (c *Config) Repository() string {
	if c.Registry.Server == "" {
		return c.Image
	}
	return strings.TrimRight(c.Registry.Server, "/") + "/" + c.Image
}

func (c *Config) AbsoluteImage() string {
	return c.Repository() + ":" + c.Version
}

func (c *Config) LatestTag() string {
	if c.Destination == "" {
		return "latest"
	}
	return "latest-" + c.Destination
}

func (c *Config) LatestImage() string {
	return c.Repository() + ":" + c.LatestTag()
}

func (c *Config) AbbreviatedVersion() string {
	if strings.Contains(c.Version, "_") {
		return c.Version
	}
	if len(c.Version) > 7 {
		return c.Version[:7]
	}
	return c.Version
}

func (c *Config) AppsDirectory() string {
	return path.Join(c.RunDirectory, "apps")
}

func (c *Config) AppDirectory() string {
	return path.Join(c.AppsDirectory(), c.ServiceAndDestination())
}

func (c *Config) EnvDirectory() string {
	return path.Join(c.AppDirectory(), "env")
}

func (c *Config) RoleEnvDirectory() string {
	return path.Join(c.EnvDirectory(), "roles")
}

func (c *Config) LockDir() string {
	name := "lock-" + c.Service
	if c.Destination != "" {
		name += "-" + c.Destination
	}
	return path.Join(c.RunDirectory, name)
}

func (c *Config) AuditLog() string {
	name := c.Service
	if c.Destination != "" {
		name += "-" + c.Destination
	}
	return path.Join(c.RunDirectory, name+"-audit.log")
}

func (c *Config) ProxyHostDir() string {
	return path.Join(c.RunDirectory, "proxy")
}

// ProxyImage is the proxy image of this gamal release. It is never pushed: every host builds
// it from the gamal binary that deploys there, so proxy and gamal cannot drift apart.
func ProxyImage() string { return ProxyContainerName + ":" + version.Version }

// ProxyDataDir holds the proxy's state file and certificates on the host.
func (c *Config) ProxyDataDir() string {
	return path.Join(c.ProxyHostDir(), "data")
}

// ProxyLogsDir holds the proxy's log files on the host, beside the run directory.
func (c *Config) ProxyLogsDir() string {
	return path.Join(path.Dir(c.RunDirectory), "gamal-proxy-logs")
}

func (c *Config) Hosts() []string {
	return c.hosts(false)
}

func (c *Config) ProxyHosts() []string {
	return c.hosts(true)
}

func (c *Config) hosts(proxyOnly bool) []string {
	seen := map[string]struct{}{}
	var hosts []string
	addRole := func(r Role) {
		if proxyOnly && r.Proxy == nil {
			return
		}
		for _, h := range r.Hosts {
			if _, ok := seen[h]; ok {
				continue
			}
			seen[h] = struct{}{}
			hosts = append(hosts, h)
		}
	}
	if primary := c.RoleByName(c.PrimaryRole); primary != nil {
		addRole(*primary)
	}
	for _, r := range c.Roles {
		if r.Name != c.PrimaryRole {
			addRole(r)
		}
	}
	return hosts
}

func (c *Config) PrimaryHost() string {
	if r := c.RoleByName(c.PrimaryRole); r != nil && len(r.Hosts) > 0 {
		return r.Hosts[0]
	}
	for _, role := range c.Roles {
		if len(role.Hosts) > 0 {
			return role.Hosts[0]
		}
	}
	return ""
}

func (c *Config) RoleByName(name string) *Role {
	for i := range c.Roles {
		if c.Roles[i].Name == name {
			return &c.Roles[i]
		}
	}
	return nil
}

func (c *Config) RolesOn(host string) []*Role {
	var out []*Role
	if primary := c.RoleByName(c.PrimaryRole); primary != nil && slices.Contains(primary.Hosts, host) {
		out = append(out, primary)
	}
	for i := range c.Roles {
		if c.Roles[i].Name != c.PrimaryRole && slices.Contains(c.Roles[i].Hosts, host) {
			out = append(out, &c.Roles[i])
		}
	}
	return out
}

func (c *Config) Filter(hosts, roles []string, primary bool) error {
	if len(roles) > 0 {
		c.keepRoles(roles)
		if len(c.Roles) == 0 {
			return fmt.Errorf("no --roles match for %s", strings.Join(roles, ","))
		}
	}
	if primary {
		h := c.PrimaryHost()
		c.keepHosts([]string{h})
		c.selectPrimaryRole()
		return nil
	}
	if len(hosts) > 0 {
		c.keepHosts(hosts)
		if len(c.Hosts()) == 0 {
			return fmt.Errorf("no --hosts match for %s", strings.Join(hosts, ","))
		}
	}
	c.selectPrimaryRole()
	return nil
}

func (c *Config) selectPrimaryRole() {
	if role := c.RoleByName(c.PrimaryRole); role != nil && len(role.Hosts) > 0 {
		return
	}
	for _, role := range c.Roles {
		if len(role.Hosts) > 0 {
			c.PrimaryRole = role.Name
			return
		}
	}
}

func (c *Config) keepRoles(filters []string) {
	var kept []Role
	for _, r := range c.Roles {
		if globAny(filters, r.Name) {
			kept = append(kept, r)
		}
	}
	c.Roles = kept
}

func (c *Config) keepHosts(filters []string) {
	for i := range c.Roles {
		var hosts []string
		for _, h := range c.Roles[i].Hosts {
			if globAny(filters, h) {
				hosts = append(hosts, h)
			}
		}
		c.Roles[i].Hosts = hosts
	}
}

func (r Role) ContainerPrefix(c *Config) string {
	parts := []string{c.Service, r.Name}
	if c.Destination != "" {
		parts = append(parts, c.Destination)
	}
	return strings.Join(parts, "-")
}

func (r Role) ContainerName(c *Config, version string) string {
	return r.ContainerPrefix(c) + "-" + version
}

func (r Role) SecretsFile(c *Config) string {
	return path.Join(c.RoleEnvDirectory(), r.Name+".env")
}

func (r Role) RunningProxy() bool { return r.Proxy != nil }

func (c *Config) RegistryIsLoopbackNamed() bool {
	s := c.Registry.Server
	return strings.HasPrefix(s, "localhost:") || s == "localhost"
}

func (c *Config) DockerDriver() bool {
	return c.Builder.Driver == "docker" || c.Builder.Driver == ""
}

func (c *Config) SecretValue(name string) (string, error) {
	v, ok := c.Secrets[name]
	if !ok {
		return "", fmt.Errorf("secret %q not found", name)
	}
	return v, nil
}

func (c *Config) ResolvedSecrets(keys []string) (map[string]string, []string, error) {
	out := make(map[string]string, len(keys))
	order := make([]string, 0, len(keys))
	for _, k := range keys {
		name, src, ok := strings.Cut(k, ":")
		if !ok {
			src = k
		}
		v, err := c.SecretValue(src)
		if err != nil {
			return nil, nil, err
		}
		out[name] = v
		order = append(order, name)
	}
	return out, order, nil
}

func (c *Config) VolumeArgs() []string {
	var args []string
	for _, v := range c.Volumes {
		args = append(args, "--volume", v)
	}
	return args
}

func (c *Config) LoggingArgs(role Role) []string {
	log := role.Logging
	if log.Driver == "" && len(log.Options) == 0 {
		log = c.Logging
	}
	if log.Driver == "" && len(log.Options) == 0 {
		return []string{"--log-opt", "max-size=10m"}
	}
	var args []string
	if log.Driver != "" {
		args = append(args, "--log-driver", log.Driver)
	}
	for _, k := range slices.Sorted(maps.Keys(log.Options)) {
		args = append(args, "--log-opt", k+"="+log.Options[k])
	}
	return args
}

func (c *Config) ProtocolOK() error {
	if c.MinimumVersion == "" {
		return nil
	}
	if CompareVersions(version.Protocol, c.MinimumVersion) < 0 {
		return fmt.Errorf("gamal implements Kamal protocol %s, config requires %s", version.Protocol, c.MinimumVersion)
	}
	return nil
}
