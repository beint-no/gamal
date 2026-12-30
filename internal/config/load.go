package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/beint-no/gamal/internal/gitinfo"
	"github.com/beint-no/gamal/internal/secrets"
	"go.yaml.in/yaml/v3"
)

type LoadOptions struct {
	File        string
	Destination string
	Version     string
	SkipSecrets bool
	Root        string
}

func Load(opts LoadOptions) (*Config, error) {
	if opts.File == "" {
		opts.File = "config/deploy.yml"
	}
	if opts.Root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		opts.Root = wd
	}
	file := opts.File
	if !filepath.IsAbs(file) {
		file = filepath.Join(opts.Root, file)
	} else {
		file = filepath.Clean(file)
		if !isUnder(file, opts.Root) {
			opts.Root = projectRootFromConfig(file)
		}
	}
	raw, err := loadYAML(file)
	if err != nil {
		return nil, err
	}
	if opts.Destination != "" {
		overlayPath := destinationFile(file, opts.Destination)
		overlay, err := loadYAML(overlayPath)
		if err != nil {
			return nil, err
		}
		raw = deepMerge(raw, overlay)
	}
	cfg, err := parse(raw)
	if err != nil {
		return nil, err
	}
	cfg.Root = opts.Root
	cfg.File = file
	cfg.Destination = opts.Destination

	if !opts.SkipSecrets {
		secretsPath := cfg.SecretsPath
		if !filepath.IsAbs(secretsPath) {
			secretsPath = filepath.Join(opts.Root, secretsPath)
		}
		store, err := secrets.Load(secretsPath, opts.Destination)
		if err != nil {
			return nil, err
		}
		cfg.Secrets = store.Map()
		if err := cfg.resolveSecretRefs(); err != nil {
			return nil, err
		}
	} else {
		cfg.Secrets = map[string]string{}
	}

	if opts.Version != "" {
		cfg.Version = opts.Version
	} else if v := os.Getenv("VERSION"); v != "" {
		cfg.Version = v
	} else {
		ver, err := gitVersion(cfg)
		if err != nil {
			return nil, err
		}
		cfg.Version = ver
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func loadYAML(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read configuration %s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	keepText(&doc)
	var raw map[string]any
	if err := doc.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if raw == nil {
		raw = map[string]any{}
	}
	return raw, nil
}

// keepText makes a string of every number or date that YAML would not give back as written, so a
// container gets 1.10, 0123 or 2026-01-02 rather than 1.1, 83 or a timestamp.
func keepText(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode {
		switch n.ShortTag() {
		case "!!int", "!!float", "!!timestamp":
			var v any
			if err := n.Decode(&v); err == nil && Stringify(v) != n.Value {
				n.Tag = "!!str"
			}
		}
	}
	for _, child := range n.Content {
		keepText(child)
	}
}

func deepMerge(base, over map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(over))
	maps.Copy(out, base)
	for k, v := range over {
		if bm, ok := out[k].(map[string]any); ok {
			if om, ok := v.(map[string]any); ok {
				out[k] = deepMerge(bm, om)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func projectRootFromConfig(file string) string {
	dir := filepath.Dir(file)
	if filepath.Base(dir) == "config" {
		return filepath.Dir(dir)
	}
	return dir
}

func isUnder(file, root string) bool {
	rel, err := filepath.Rel(root, file)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func gitVersion(cfg *Config) (string, error) {
	rev, err := gitinfo.Revision(cfg.Root)
	if err != nil {
		if !gitinfo.Used(cfg.Root) {
			return "", fmt.Errorf("can't use commit hash as version, no git repository found in %s", cfg.Root)
		}
		return "", fmt.Errorf("git rev-parse: %w", err)
	}
	dirty, err := gitinfo.Uncommitted(cfg.Root)
	if err == nil && dirty != "" {
		rev += "_uncommitted_" + hexN(8)
	}
	return rev, nil
}

func hexN(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func isValidServiceName(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return len(s) > 0
}

func (c *Config) Validate() error {
	if c.Service == "" {
		return fmt.Errorf("missing required configuration for service")
	}
	if !isValidServiceName(c.Service) {
		return fmt.Errorf("service name can only include alphanumeric characters, hyphens, and underscores")
	}
	if c.RequireDestination && c.Destination == "" {
		return fmt.Errorf("you must specify a destination")
	}
	if len(c.Roles) == 0 {
		return fmt.Errorf("no servers specified")
	}
	if c.RoleByName(c.PrimaryRole) == nil {
		return fmt.Errorf("the primary_role %s isn't defined", c.PrimaryRole)
	}
	if len(c.RoleByName(c.PrimaryRole).Hosts) == 0 {
		return fmt.Errorf("no servers specified for the %s primary_role", c.PrimaryRole)
	}
	if !c.AllowEmptyRoles {
		for _, r := range c.Roles {
			if len(r.Hosts) == 0 {
				return fmt.Errorf("no servers specified for the %s role", r.Name)
			}
		}
	}
	if c.RetainContainers < 1 {
		return fmt.Errorf("must retain at least 1 container")
	}
	if c.LockTimeout <= 0 {
		return fmt.Errorf("lock_timeout must be greater than zero")
	}
	if c.DockerDriver() && len(c.Builder.Arches) > 1 {
		return fmt.Errorf("the docker driver does not support multiple arches")
	}
	if c.DockerDriver() && c.Builder.Cache != nil {
		return fmt.Errorf("the docker driver does not support caching")
	}
	for _, r := range c.Roles {
		if r.Proxy != nil && r.Proxy.SSL && len(r.Proxy.Hosts) == 0 {
			return fmt.Errorf("ssl requires host or hosts")
		}
		if r.Proxy != nil && r.Proxy.SSL && len(r.Hosts) > 1 {
			return fmt.Errorf("SSL is only supported on a single server, found %d servers for role %s", len(r.Hosts), r.Name)
		}
	}
	return nil
}

func (c *Config) resolveSecretRefs() error {
	if after, ok := strings.CutPrefix(c.Registry.Username, "secret:"); ok {
		v, err := c.SecretValue(after)
		if err != nil {
			return err
		}
		c.Registry.Username = v
	}
	if after, ok := strings.CutPrefix(c.Registry.Password, "secret:"); ok {
		v, err := c.SecretValue(after)
		if err != nil {
			return err
		}
		c.Registry.Password = v
	}
	return nil
}
