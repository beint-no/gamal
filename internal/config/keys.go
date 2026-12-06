package config

import (
	"fmt"
	"slices"
	"strings"
)

// keys lists what a section of config/deploy.yml may hold. A nil child is a
// leaf or a free-form map such as labels; a misspelt key is an error rather
// than a setting that silently does nothing.
type keys map[string]keys

var proxyKeys = keys{
	"app_port": nil, "ssl": nil, "host": nil, "hosts": nil,
	"healthcheck":      {"path": nil, "interval": nil, "timeout": nil},
	"response_timeout": nil,
	"buffering":        {"requests": nil, "responses": nil, "memory": nil, "max_request_body": nil, "max_response_body": nil},
	"forward_headers":  nil, "ssl_redirect": nil,
	"logging": {"request_headers": nil, "response_headers": nil},
}

var loggingKeys = keys{"driver": nil, "options": nil}

var roleKeys = keys{
	"hosts": nil, "cmd": nil, "options": nil, "stop_timeout": nil, "env": nil,
	"logging": loggingKeys, "labels": nil, "proxy": proxyKeys,
}

var topKeys = keys{
	"service": nil, "image": nil, "network": nil, "retain_containers": nil,
	"deploy_timeout": nil, "drain_timeout": nil, "stop_timeout": nil, "readiness_delay": nil,
	"require_destination": nil, "primary_role": nil, "allow_empty_roles": nil,
	"hooks_path": nil, "secrets_path": nil, "run_directory": nil,
	"labels": nil, "volumes": nil, "env": nil, "servers": nil,
	"registry": {"server": nil, "username": nil, "password": nil},
	"builder": {
		"arch": nil, "driver": nil, "context": nil, "dockerfile": nil, "target": nil, "args": nil,
		"secrets": nil, "ssh": nil, "provenance": nil, "sbom": nil,
		"cache": {"type": nil, "image": nil, "options": nil},
	},
	"ssh": {
		"user": nil, "port": nil, "proxy": nil, "proxy_command": nil, "keys": nil,
		"keys_only": nil, "config": nil, "forward_agent": nil,
	},
	"proxy":   proxyKeys,
	"logging": loggingKeys,
}

func checkKeys(raw map[string]any) error {
	if err := checkSection("", raw, topKeys); err != nil {
		return err
	}
	if err := checkEnv("env", raw["env"]); err != nil {
		return err
	}
	roles, _ := asMap(raw["servers"])
	for name, v := range roles {
		role, ok := asMap(v)
		if !ok {
			continue
		}
		if err := checkSection("servers/"+name, role, roleKeys); err != nil {
			return err
		}
		if err := checkEnv("servers/"+name+"/env", role["env"]); err != nil {
			return err
		}
	}
	return nil
}

func checkSection(path string, m map[string]any, allowed keys) error {
	for _, k := range slices.Sorted(mapKeys(m)) {
		child, ok := allowed[k]
		if !ok {
			return fmt.Errorf("unknown key %s in config; expected one of: %s",
				strings.TrimPrefix(path+"/"+k, "/"), strings.Join(slices.Sorted(mapKeys(allowed)), ", "))
		}
		if sub, isMap := asMap(m[k]); isMap && child != nil {
			if err := checkSection(path+"/"+k, sub, child); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkEnv accepts either plain variables or the clear/secret form.
func checkEnv(path string, v any) error {
	m, ok := asMap(v)
	if !ok {
		return nil
	}
	_, clear := m["clear"]
	_, secret := m["secret"]
	if !clear && !secret {
		return nil
	}
	return checkSection(path, m, keys{"clear": nil, "secret": nil})
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
