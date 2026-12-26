package secrets

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"
)

// Store is a dotenv-style secrets file, loaded once.
type Store struct {
	vals map[string]string
}

// Load reads secrets-common then the destination-specific file.
// Later files override earlier keys. Missing files are skipped.
func Load(secretsPath, destination string) (*Store, error) {
	names := []string{secretsPath + "-common"}
	if destination != "" {
		names = append(names, secretsPath+"."+destination)
	} else {
		names = append(names, secretsPath)
	}
	s := &Store{vals: map[string]string{}}
	for _, name := range names {
		if _, err := os.Stat(name); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		if err := parseFile(name, s.vals); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return s, nil
}

func (s *Store) Map() map[string]string {
	return maps.Clone(s.vals)
}

func parseFile(path string, dest map[string]string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	return parse(string(data), dest)
}

func parse(src string, dest map[string]string) error {
	i, lineNo := 0, 1
	for i < len(src) {
		for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\r') {
			i++
		}
		if i >= len(src) {
			break
		}
		if src[i] == '#' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			if i < len(src) && src[i] == '\n' {
				i++
				lineNo++
			}
			continue
		}
		if src[i] == '\n' {
			i++
			lineNo++
			continue
		}
		if strings.HasPrefix(src[i:], "export ") {
			i += len("export ")
			continue
		}
		start := i
		for i < len(src) && src[i] != '=' && src[i] != '\n' {
			i++
		}
		if i >= len(src) || src[i] != '=' {
			return fmt.Errorf("line %d: expected KEY=value", lineNo)
		}
		key := strings.TrimSpace(src[start:i])
		if key == "" {
			return fmt.Errorf("line %d: empty key", lineNo)
		}
		i++ // skip =
		valueStart := i
		for valueStart < len(src) && (src[valueStart] == ' ' || src[valueStart] == '\t') {
			valueStart++
		}
		expandValue := valueStart >= len(src) || src[valueStart] != '\''
		entryLine := lineNo
		val, next, lines, err := readValue(src, i)
		if err != nil {
			return fmt.Errorf("line %d: %w", entryLine, err)
		}
		lineNo += lines
		i = next
		if expandValue {
			val, err = expand(val, dest)
			if err != nil {
				return fmt.Errorf("line %d: %w", entryLine, err)
			}
		}
		dest[key] = val
	}
	return nil
}

func readValue(src string, i int) (string, int, int, error) {
	for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	if i < len(src) && src[i] == '\r' && i+1 < len(src) && src[i+1] == '\n' {
		return "", i + 2, 1, nil
	}
	if i >= len(src) || src[i] == '\n' {
		if i < len(src) && src[i] == '\n' {
			return "", i + 1, 1, nil
		}
		return "", i, 0, nil
	}
	switch src[i] {
	case '"':
		return readQuoted(src, i+1, '"', true)
	case '\'':
		return readQuoted(src, i+1, '\'', false)
	default:
		start := i
		for i < len(src) && src[i] != '\n' {
			i++
		}
		end := start
		for end < i && (src[end] != '#' || end == 0 || src[end-1] != ' ' && src[end-1] != '\t') {
			end++
		}
		val := strings.TrimRight(src[start:end], " \t\r")
		lines := 0
		if i < len(src) && src[i] == '\n' {
			i++
			lines = 1
		}
		return val, i, lines, nil
	}
}

func readQuoted(src string, i int, quote byte, unescape bool) (string, int, int, error) {
	var b strings.Builder
	lines := 0
	for i < len(src) {
		c := src[i]
		if c == quote {
			i++
			for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\r') {
				i++
			}
			if i < len(src) && src[i] == '\n' {
				i++
				lines++
			}
			return b.String(), i, lines, nil
		}
		if unescape && c == '\\' && i+1 < len(src) {
			i++
			switch src[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '"', '\'', '\\':
				b.WriteByte(src[i])
			default:
				b.WriteByte('\\')
				b.WriteByte(src[i])
			}
			i++
			continue
		}
		if c == '\n' {
			lines++
		}
		b.WriteByte(c)
		i++
	}
	return "", i, lines, fmt.Errorf("unterminated quote")
}

func expand(v string, file map[string]string) (string, error) {
	var b strings.Builder
	i := 0
	for i < len(v) {
		if v[i] != '$' {
			b.WriteByte(v[i])
			i++
			continue
		}
		if i+1 < len(v) && v[i+1] == '(' {
			end := findCommandEnd(v[i+2:])
			if end < 0 {
				return "", fmt.Errorf("unterminated command substitution")
			}
			cmd := v[i+2 : i+2+end]
			out, err := exec.Command("sh", "-c", cmd).Output()
			if err != nil {
				return "", fmt.Errorf("command substitution %q: %w", cmd, err)
			}
			b.WriteString(strings.TrimRight(string(out), "\n"))
			i += 3 + end
			continue
		}
		if i+1 < len(v) && v[i+1] == '{' {
			end := strings.IndexByte(v[i+2:], '}')
			if end < 0 {
				return "", fmt.Errorf("unterminated ${...}")
			}
			name := v[i+2 : i+2+end]
			b.WriteString(lookup(name, file))
			i += 3 + end
			continue
		}
		j := i + 1
		for j < len(v) {
			c := v[j]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
				break
			}
			j++
		}
		if j == i+1 {
			b.WriteByte('$')
			i++
			continue
		}
		b.WriteString(lookup(v[i+1:j], file))
		i = j
	}
	return b.String(), nil
}

func lookup(name string, file map[string]string) string {
	if v, ok := file[name]; ok {
		return v
	}
	return os.Getenv(name)
}

// findCommandEnd returns the index of the ')' closing a $(...) command
// substitution, ignoring ')' inside quotes, backslash escapes, or nested (...).
func findCommandEnd(s string) int {
	depth := 1
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch quote {
		case '\'':
			if c == '\'' {
				quote = 0
			}
		case '"':
			if c == '\\' && i+1 < len(s) {
				i++
			} else if c == '$' && i+1 < len(s) && s[i+1] == '(' {
				n := findCommandEnd(s[i+2:])
				if n < 0 {
					return -1
				}
				i += 2 + n
			} else if c == '"' {
				quote = 0
			}
		default:
			switch c {
			case '\\':
				if i+1 < len(s) {
					i++
				}
			case '\'', '"':
				quote = c
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}
