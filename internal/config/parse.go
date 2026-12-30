package config

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

func parse(raw map[string]any) (*Config, error) {
	if err := checkKeys(raw); err != nil {
		return nil, err
	}
	c := &Config{
		RetainContainers: DefaultRetain,
		DeployTimeout:    DefaultDeployTO,
		DrainTimeout:     DefaultDrainTO,
		LockTimeout:      DefaultLockTO,
		ReadinessDelay:   DefaultReadiness,
		PrimaryRole:      DefaultPrimaryRole,
		HooksPath:        DefaultHooks,
		SecretsPath:      DefaultSecrets,
		RunDirectory:     DefaultRunDir,
		Network:          DefaultNetwork,
		Labels:           map[string]string{},
		Secrets:          map[string]string{},
	}

	c.Service = Stringify(raw["service"])
	c.Image = Stringify(raw["image"])
	if v := Stringify(raw["network"]); v != "" {
		c.Network = v
	}
	if v, ok := raw["retain_containers"]; ok {
		c.RetainContainers = intVal(v, DefaultRetain)
	}
	if v, ok := raw["deploy_timeout"]; ok {
		c.DeployTimeout = durationSeconds(v, DefaultDeployTO)
	}
	if v, ok := raw["drain_timeout"]; ok {
		c.DrainTimeout = durationSeconds(v, DefaultDrainTO)
	}
	if v, ok := raw["lock_timeout"]; ok && v != nil {
		c.LockTimeout = durationSeconds(v, DefaultLockTO)
	} else if min := c.DeployTimeout + c.DrainTimeout + 5*time.Minute; min > c.LockTimeout {
		c.LockTimeout = min
	}
	if v, ok := raw["stop_timeout"]; ok {
		c.StopTimeout = durationPtr(v)
	}
	if v, ok := raw["readiness_delay"]; ok {
		c.ReadinessDelay = durationSeconds(v, DefaultReadiness)
	}
	c.RequireDestination = boolVal(raw["require_destination"], false)
	if v := Stringify(raw["primary_role"]); v != "" {
		c.PrimaryRole = v
	}
	c.AllowEmptyRoles = boolVal(raw["allow_empty_roles"], false)
	if v := Stringify(raw["hooks_path"]); v != "" {
		c.HooksPath = v
	}
	if v := Stringify(raw["secrets_path"]); v != "" {
		c.SecretsPath = v
	}
	if v := Stringify(raw["run_directory"]); v != "" {
		c.RunDirectory = v
	}
	if v, ok := raw["labels"]; ok {
		c.Labels = asStringMap(v)
	}
	if v, ok := raw["volumes"]; ok {
		c.Volumes = asStringSlice(v)
	}

	if err := parseRegistry(c, raw["registry"]); err != nil {
		return nil, err
	}
	parseBuilder(c, raw["builder"])
	parseSSH(c, raw["ssh"])
	c.Proxy = Proxy{
		Enabled:         true,
		AppPort:         DefaultHTTPPort,
		BufferRequests:  true,
		BufferResponses: true,
		LogRequestHdrs:  strings.Split(DefaultLogReqHdrs, ","),
	}
	if err := parseProxy(&c.Proxy, raw["proxy"]); err != nil {
		return nil, err
	}
	parseEnv(&c.Env, raw["env"])
	parseLogging(&c.Logging, raw["logging"])

	if c.Image == "" {
		c.Image = c.Service
	}

	roles, err := parseServers(c, raw["servers"])
	if err != nil {
		return nil, err
	}
	c.Roles = roles
	return c, nil
}

func parseRegistry(c *Config, v any) error {
	m, ok := asMap(v)
	if !ok {
		if v != nil {
			return fmt.Errorf("registry: should be a hash")
		}
		return nil
	}
	c.Registry.Server = Stringify(m["server"])
	switch u := m["username"].(type) {
	case []any:
		if len(u) > 0 {
			c.Registry.Username = "secret:" + Stringify(u[0])
		}
	default:
		c.Registry.Username = Stringify(m["username"])
	}
	switch p := m["password"].(type) {
	case []any:
		if len(p) > 0 {
			c.Registry.Password = "secret:" + Stringify(p[0])
		}
	default:
		c.Registry.Password = Stringify(m["password"])
	}
	return nil
}

func parseBuilder(c *Config, v any) {
	c.Builder.Driver = "docker-container"
	c.Builder.Dockerfile = "Dockerfile"
	m, ok := asMap(v)
	if !ok {
		return
	}
	if arch, ok := m["arch"]; ok {
		c.Builder.Arches = asStringSlice(arch)
		if len(c.Builder.Arches) == 0 && isScalar(arch) {
			if s := Stringify(arch); s != "" {
				c.Builder.Arches = []string{s}
			}
		}
	}
	if d := Stringify(m["driver"]); d != "" {
		c.Builder.Driver = d
	}
	if ctx, ok := m["context"]; ok {
		c.Builder.Context = Stringify(ctx)
	}
	if d := Stringify(m["dockerfile"]); d != "" {
		c.Builder.Dockerfile = d
	}
	c.Builder.Target = Stringify(m["target"])
	c.Builder.Args = asStringMap(m["args"])
	c.Builder.Secrets = asStringSlice(m["secrets"])
	c.Builder.SSH = Stringify(m["ssh"])
	if v, ok := m["provenance"]; ok && v != nil {
		c.Builder.Provenance = new(Stringify(v))
	}
	if v, ok := m["sbom"]; ok && v != nil {
		c.Builder.SBOM = new(Stringify(v))
	}
	if cm, ok := asMap(m["cache"]); ok {
		c.Builder.Cache = &Cache{
			Type:    Stringify(cm["type"]),
			Image:   Stringify(cm["image"]),
			Options: Stringify(cm["options"]),
		}
	}
}

func parseSSH(c *Config, v any) {
	c.SSH.User = "root"
	c.SSH.Port = 22
	m, ok := asMap(v)
	if !ok {
		return
	}
	if u := Stringify(m["user"]); u != "" {
		c.SSH.User = u
	}
	if _, ok := m["port"]; ok {
		c.SSH.Port = intVal(m["port"], 22)
	}
	c.SSH.Proxy = Stringify(m["proxy"])
	c.SSH.ProxyCommand = Stringify(m["proxy_command"])
	c.SSH.Keys = asStringSlice(m["keys"])
	c.SSH.KeysOnly = boolVal(m["keys_only"], false)
	c.SSH.Config = m["config"]
	c.SSH.ForwardAgent = boolVal(m["forward_agent"], false)
}

// parseProxy sets what v gives and leaves the rest of dst alone, so a role's proxy section
// overrides single settings of the shared one.
func parseProxy(dst *Proxy, v any) error {
	if v == nil {
		return nil
	}
	if b, ok := v.(bool); ok {
		dst.Enabled = b
		return nil
	}
	m, ok := asMap(v)
	if !ok {
		return fmt.Errorf("proxy: should be a hash")
	}
	dst.Enabled = true
	dst.AppPort = intVal(m["app_port"], dst.AppPort)
	if m["ssl"] != nil {
		ssl, ok := parseBool(m["ssl"])
		if !ok {
			return fmt.Errorf("proxy/ssl: should be true or false")
		}
		dst.SSL = ssl
	}
	if m["host"] != nil && m["hosts"] != nil {
		return fmt.Errorf("proxy: specify host or hosts, not both")
	}
	if h := Stringify(m["host"]); h != "" {
		dst.Hosts = splitComma(h)
	}
	if hs := asStringSlice(m["hosts"]); len(hs) > 0 {
		dst.Hosts = hs
	}
	if hc, ok := asMap(m["healthcheck"]); ok {
		if path := Stringify(hc["path"]); path != "" {
			dst.HealthPath = path
		}
		if hc["interval"] != nil {
			dst.HealthInterval = durationPtr(hc["interval"])
		}
		if hc["timeout"] != nil {
			dst.HealthTimeout = durationPtr(hc["timeout"])
		}
	}
	if m["response_timeout"] != nil {
		dst.ResponseTimeout = durationPtr(m["response_timeout"])
	}
	if buf, ok := asMap(m["buffering"]); ok {
		dst.BufferRequests = boolVal(buf["requests"], dst.BufferRequests)
		dst.BufferResponses = boolVal(buf["responses"], dst.BufferResponses)
		dst.BufferMemory = cmp.Or(Stringify(buf["memory"]), dst.BufferMemory)
		dst.MaxRequestBody = cmp.Or(Stringify(buf["max_request_body"]), dst.MaxRequestBody)
		dst.MaxResponseBody = cmp.Or(Stringify(buf["max_response_body"]), dst.MaxResponseBody)
	}
	if m["forward_headers"] != nil {
		dst.ForwardHeaders = new(boolVal(m["forward_headers"], false))
	}
	if m["ssl_redirect"] != nil {
		dst.SSLRedirect = new(boolVal(m["ssl_redirect"], true))
	}
	if log, ok := asMap(m["logging"]); ok {
		if h := asStringSlice(log["request_headers"]); len(h) > 0 {
			dst.LogRequestHdrs = h
		}
		if h := asStringSlice(log["response_headers"]); len(h) > 0 {
			dst.LogResponseHdrs = h
		}
	}
	return nil
}

func parseEnv(dst *Env, v any) {
	dst.Clear = map[string]string{}
	m, ok := asMap(v)
	if !ok {
		return
	}
	_, hasClear := m["clear"]
	_, hasSecret := m["secret"]
	if hasClear || hasSecret {
		if cl, ok := asMap(m["clear"]); ok {
			dst.Clear = asStringMap(cl)
		}
		dst.Secrets = asStringSlice(m["secret"])
		return
	}
	dst.Clear = asStringMap(m)
}

func parseLogging(dst *Logging, v any) {
	dst.Options = map[string]string{}
	m, ok := asMap(v)
	if !ok {
		return
	}
	dst.Driver = Stringify(m["driver"])
	dst.Options = asStringMap(m["options"])
}

func parseServers(c *Config, v any) ([]Role, error) {
	if v == nil {
		return nil, nil
	}
	if list, ok := asList(v); ok {
		hosts, err := parseHostList(list)
		if err != nil {
			return nil, err
		}
		role, err := newRole(c, "web", hosts, nil)
		if err != nil {
			return nil, err
		}
		return []Role{role}, nil
	}
	m, ok := asMap(v)
	if !ok {
		return nil, fmt.Errorf("servers: should be an array or hash")
	}
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	var roles []Role
	for _, name := range names {
		rv := m[name]
		if list, ok := asList(rv); ok {
			hosts, err := parseHostList(list)
			if err != nil {
				return nil, err
			}
			role, err := newRole(c, name, hosts, nil)
			if err != nil {
				return nil, fmt.Errorf("servers/%s: %w", name, err)
			}
			roles = append(roles, role)
			continue
		}
		rm, ok := asMap(rv)
		if !ok {
			return nil, fmt.Errorf("servers/%s: should be an array or hash", name)
		}
		hosts, err := parseHostList(rm["hosts"])
		if err != nil {
			return nil, err
		}
		role, err := newRole(c, name, hosts, rm)
		if err != nil {
			return nil, fmt.Errorf("servers/%s: %w", name, err)
		}
		roles = append(roles, role)
	}
	return roles, nil
}

func parseHostList(v any) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := asList(v)
	if !ok {
		if s := Stringify(v); strings.TrimSpace(s) != "" && isScalar(v) {
			return []string{s}, nil
		}
		return nil, fmt.Errorf("hosts: should be an array")
	}
	var hosts []string
	for _, item := range list {
		var h string
		switch t := item.(type) {
		case string:
			h = t
		case map[string]any:
			if len(t) != 1 {
				return nil, fmt.Errorf("hosts: tagged host must have a single key")
			}
			for k := range t {
				h = k
			}
		case []any:
			return nil, fmt.Errorf("hosts: a host should be a single value, not a list")
		default:
			h = Stringify(item)
		}
		if strings.TrimSpace(h) == "" {
			return nil, fmt.Errorf("hosts: host cannot be empty")
		}
		hosts = append(hosts, h)
	}
	return hosts, nil
}

func newRole(c *Config, name string, hosts []string, spec map[string]any) (Role, error) {
	r := Role{
		Name:          name,
		Hosts:         hosts,
		RestartPolicy: DefaultRestart,
		Options:       map[string]any{},
		Labels:        map[string]string{},
		Env:           mergeEnv(c.Env, Env{}),
		Logging:       c.Logging,
	}
	primary := name == c.PrimaryRole
	if primary && c.Proxy.Enabled {
		p := c.Proxy
		r.Proxy = &p
	}
	if spec == nil {
		return r, nil
	}
	r.Cmd = Stringify(spec["cmd"])
	if opt, ok := asMap(spec["options"]); ok {
		r.Options = opt
		if rp := Stringify(opt["restart"]); rp != "" {
			r.RestartPolicy = rp
		}
	}
	if _, ok := spec["stop_timeout"]; ok {
		r.StopTimeout = durationPtr(spec["stop_timeout"])
	}
	if v, ok := spec["env"]; ok {
		var extra Env
		parseEnv(&extra, v)
		r.Env = mergeEnv(r.Env, extra)
	}
	if v, ok := spec["logging"]; ok && v != nil {
		parseLogging(&r.Logging, v)
	}
	if v, ok := spec["labels"]; ok {
		r.Labels = asStringMap(v)
	}
	if v, ok := spec["proxy"]; ok {
		p := c.Proxy
		if err := parseProxy(&p, v); err != nil {
			return Role{}, err
		}
		r.Proxy = nil
		if v != nil && p.Enabled {
			r.Proxy = &p
		}
	}
	return r, nil
}

func mergeEnv(a, b Env) Env {
	clear := map[string]string{}
	maps.Copy(clear, a.Clear)
	maps.Copy(clear, b.Clear)
	index := map[string]int{}
	var secrets []string
	for _, s := range append(append([]string{}, a.Secrets...), b.Secrets...) {
		name, _, _ := strings.Cut(s, ":")
		if i, ok := index[name]; ok {
			secrets[i] = s
			continue
		}
		index[name] = len(secrets)
		secrets = append(secrets, s)
	}
	return Env{Clear: clear, Secrets: secrets}
}

func splitComma(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (c *Config) RoleStopTimeout(r Role) time.Duration {
	if r.StopTimeout != nil {
		return *r.StopTimeout
	}
	if c.StopTimeout != nil {
		return *c.StopTimeout
	}
	if r.RunningProxy() {
		return 0
	}
	return c.DrainTimeout
}
