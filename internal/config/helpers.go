package config

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func Stringify(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case uint64:
		return strconv.FormatUint(t, 10)
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return fmt.Sprint(t)
	}
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asList(v any) ([]any, bool) {
	switch t := v.(type) {
	case []any:
		return t, true
	default:
		return nil, false
	}
}

func asStringMap(v any) map[string]string {
	m, ok := asMap(v)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		out[k] = Stringify(val)
	}
	return out
}

func asStringSlice(v any) []string {
	list, ok := asList(v)
	if !ok {
		if s, ok := v.(string); ok {
			return []string{s}
		}
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, Stringify(item))
	}
	return out
}

func durationSeconds(v any, def time.Duration) time.Duration {
	if d, ok := parseDuration(v); ok {
		return d
	}
	return def
}

// parseDuration reads a number of seconds or a Go duration such as 1m30s.
func parseDuration(v any) (time.Duration, bool) {
	if !isScalar(v) {
		return 0, false
	}
	s := Stringify(v)
	d, err := time.ParseDuration(s)
	if err != nil {
		d, err = time.ParseDuration(s + "s")
	}
	return d, err == nil
}

func durationPtr(v any) *time.Duration {
	if v == nil {
		return nil
	}
	return new(durationSeconds(v, 0))
}

func boolVal(v any, def bool) bool {
	if b, ok := parseBool(v); ok {
		return b
	}
	return def
}

func parseBool(v any) (bool, bool) {
	switch t := v.(type) {
	case bool:
		return t, true
	case string:
		b, err := strconv.ParseBool(t)
		return b, err == nil
	}
	return false, false
}

func intVal(v any, def int) int {
	if n, ok := parseInt(v); ok {
		return n
	}
	return def
}

func parseInt(v any) (int, bool) {
	if !isScalar(v) {
		return 0, false
	}
	n, err := strconv.ParseInt(Stringify(v), 0, 0)
	return int(n), err == nil
}

func globAny(filters []string, value string) bool {
	for _, f := range filters {
		ok, err := filepath.Match(f, value)
		if err == nil && ok {
			return true
		}
	}
	return false
}

func destinationFile(base, dest string) string {
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext) + "." + dest + ext
}
