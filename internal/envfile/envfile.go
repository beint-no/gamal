package envfile

import (
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// Encode writes a Docker env-file. Values are escaped so docker run --env-file
// treats them literally. Non-ASCII is passed through unchanged.
func Encode(env map[string]string, keys []string) string {
	if len(env) == 0 {
		return "\n"
	}
	if len(keys) == 0 {
		keys = slices.Sorted(maps.Keys(env))
	}
	var b strings.Builder
	for _, k := range keys {
		v, ok := env[k]
		if !ok {
			continue
		}
		b.WriteString(k)
		b.WriteByte('=')
		writeEscaped(&b, v)
		b.WriteByte('\n')
	}
	if b.Len() == 0 {
		return "\n"
	}
	return b.String()
}

func writeEscaped(b *strings.Builder, value string) {
	b.Grow(len(value))
	for i := 0; i < len(value); {
		r, size := utf8.DecodeRuneInString(value[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			b.WriteString(`\x`)
			b.WriteByte(hex[value[i-1]>>4])
			b.WriteByte(hex[value[i-1]&0x0f])
			continue
		}
		if r > 127 {
			b.WriteRune(r)
			continue
		}
		switch r {
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\\':
			b.WriteString(`\\`)
		default:
			if r < 0x20 {
				b.WriteString(`\x`)
				b.WriteByte(hex[r>>4])
				b.WriteByte(hex[r&0x0f])
			} else {
				b.WriteRune(r)
			}
		}
	}
}

const hex = "0123456789abcdef"
