package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// rule describes a value in config/deploy.yml. A misspelt key or a value of the wrong kind is an
// error rather than a setting that silently does nothing.
type rule struct {
	keys   map[string]rule // the keys of a section; nil for a leaf
	orBool bool            // a section that true or false can stand for
	want   string
	valid  func(any) bool // nil accepts anything
}

var (
	anything = rule{}
	text     = rule{want: "a single value", valid: isScalar}
	list     = rule{want: "a value or a list of values", valid: isScalarOrList}
	table    = rule{want: "a mapping of names to values", valid: mapOf(isScalar)}
	options  = rule{want: "a mapping of options to values", valid: mapOf(isScalarOrList)}
	boolean  = rule{want: "true or false", valid: func(v any) bool { _, ok := parseBool(v); return ok }}
	whole    = rule{want: "a whole number", valid: func(v any) bool { _, ok := parseInt(v); return ok }}
	duration = rule{want: "seconds or a duration such as 1m30s", valid: func(v any) bool { _, ok := parseDuration(v); return ok }}
)

var proxyRule = rule{orBool: true, keys: map[string]rule{
	"app_port": whole, "ssl": boolean, "host": text, "hosts": list,
	"healthcheck":      {keys: map[string]rule{"path": text, "interval": duration, "timeout": duration}},
	"response_timeout": duration,
	"buffering": {keys: map[string]rule{
		"requests": boolean, "responses": boolean, "memory": whole, "max_request_body": whole, "max_response_body": whole,
	}},
	"forward_headers": boolean, "ssl_redirect": boolean,
	"logging": {keys: map[string]rule{"request_headers": list, "response_headers": list}},
}}

var loggingRule = rule{keys: map[string]rule{"driver": text, "options": table}}

var roleRule = rule{keys: map[string]rule{
	"hosts": anything, "cmd": text, "options": options, "stop_timeout": duration, "env": anything,
	"logging": loggingRule, "labels": table, "proxy": proxyRule,
}}

var topRule = rule{keys: map[string]rule{
	"service": text, "image": text, "network": text, "retain_containers": whole,
	"deploy_timeout": duration, "drain_timeout": duration, "lock_timeout": duration, "stop_timeout": duration, "readiness_delay": duration,
	"require_destination": boolean, "primary_role": text, "allow_empty_roles": boolean,
	"hooks_path": text, "secrets_path": text, "run_directory": text,
	"labels": table, "volumes": list, "env": anything, "servers": anything,
	"registry": {keys: map[string]rule{"server": text, "username": list, "password": list}},
	"builder": {keys: map[string]rule{
		"arch": list, "driver": text, "context": text, "dockerfile": text, "target": text, "args": table,
		"secrets": list, "ssh": text, "provenance": text, "sbom": text,
		"cache": {keys: map[string]rule{"type": text, "image": text, "options": text}},
	}},
	"ssh": {keys: map[string]rule{
		"user": text, "port": whole, "proxy": text, "proxy_command": text, "keys": list,
		"keys_only": boolean, "config": anything, "forward_agent": boolean,
	}},
	"proxy":   proxyRule,
	"logging": loggingRule,
}}

func checkKeys(raw map[string]any) error {
	if err := topRule.check("", raw); err != nil {
		return err
	}
	if err := checkEnv("env", raw["env"]); err != nil {
		return err
	}
	roles, _ := asMap(raw["servers"])
	for _, name := range slices.Sorted(maps.Keys(roles)) {
		role, ok := asMap(roles[name])
		if !ok {
			continue
		}
		if err := roleRule.check("servers/"+name, role); err != nil {
			return err
		}
		if err := checkEnv("servers/"+name+"/env", role["env"]); err != nil {
			return err
		}
	}
	return nil
}

func (r rule) check(path string, v any) error {
	if v == nil {
		return nil
	}
	if r.keys == nil {
		if r.valid != nil && !r.valid(v) {
			return fmt.Errorf("%s: should be %s", path, r.want)
		}
		return nil
	}
	m, ok := asMap(v)
	if !ok {
		if _, isBool := v.(bool); isBool && r.orBool {
			return nil
		}
		return fmt.Errorf("%s: should be a mapping", path)
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		at := strings.TrimPrefix(path+"/"+k, "/")
		child, ok := r.keys[k]
		if !ok {
			return fmt.Errorf("unknown key %s in config; expected one of: %s",
				at, strings.Join(slices.Sorted(maps.Keys(r.keys)), ", "))
		}
		if err := child.check(at, m[k]); err != nil {
			return err
		}
	}
	return nil
}

// checkEnv accepts either plain variables or the clear/secret form.
func checkEnv(path string, v any) error {
	m, _ := asMap(v)
	_, clear := m["clear"]
	_, secret := m["secret"]
	if clear || secret {
		return rule{keys: map[string]rule{"clear": table, "secret": list}}.check(path, m)
	}
	return table.check(path, v)
}

func isScalar(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return false
	}
	return true
}

func isScalarOrList(v any) bool {
	items, ok := asList(v)
	if !ok {
		return isScalar(v)
	}
	return !slices.ContainsFunc(items, func(item any) bool { return !isScalar(item) })
}

func mapOf(valid func(any) bool) func(any) bool {
	return func(v any) bool {
		m, ok := asMap(v)
		for _, item := range m {
			ok = ok && valid(item)
		}
		return ok
	}
}
