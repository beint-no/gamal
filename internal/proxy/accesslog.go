package proxy

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxPooledLogBuffer = 64 << 10

// maxLoggedQuery cuts long lists of ids, which can otherwise make up most of a log.
const maxLoggedQuery = 1024

// recorder notes what was sent to the client, for the access log.
type recorder struct {
	http.ResponseWriter
	status     int
	bytes      int64
	resendable bool
	unreached  bool
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, rw, err := h.Hijack()
	if err == nil {
		r.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// accessLog writes one JSON line per request, with keys in a fixed order that the log audit
// tooling reads. Lines are assembled in a reused buffer and written with a single call.
type accessLog struct {
	out       io.Writer
	httpPort  int
	httpsPort int
	pool      sync.Pool
}

func newAccessLog(out io.Writer, httpPort, httpsPort int) *accessLog {
	return &accessLog{
		out:       out,
		httpPort:  httpPort,
		httpsPort: httpsPort,
		pool:      sync.Pool{New: func() any { b := make([]byte, 0, 1024); return &b }},
	}
}

type loggedHeader struct {
	name      string
	keyPrefix string
}

func compileLoggedHeaders(prefix string, names []string) []loggedHeader {
	if len(names) == 0 {
		return nil
	}
	out := make([]loggedHeader, len(names))
	for i, name := range names {
		var b strings.Builder
		b.Grow(len(prefix) + len(name) + 4)
		b.WriteString(`,"`)
		b.WriteString(prefix)
		for j := range len(name) {
			c := name[j]
			switch {
			case c == '-':
				c = '_'
			case 'A' <= c && c <= 'Z':
				c += 'a' - 'A'
			}
			if c == '"' || c == '\\' || c < 0x20 {
				c = '_'
			}
			b.WriteByte(c)
		}
		b.WriteString(`":`)
		out[i] = loggedHeader{name: name, keyPrefix: b.String()}
	}
	return out
}

type requestLog struct {
	service string
	target  string
	// Set once the request reaches a target.
	requestHeaders  []loggedHeader
	responseHeaders []loggedHeader
}

func (l *accessLog) log(start time.Time, r *http.Request, rec *recorder, info *requestLog) {
	elapsed := time.Since(start)
	port, scheme := l.httpPort, "http"
	if r.TLS != nil {
		port, scheme = l.httpsPort, "https"
	}
	clientAddr, clientPort, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		clientAddr, clientPort = r.RemoteAddr, ""
	}
	remoteAddr := r.Header.Get("X-Forwarded-For")
	if remoteAddr == "" {
		remoteAddr = clientAddr
	}
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	responseHeader := rec.Header()

	bp := l.pool.Get().(*[]byte)
	b := (*bp)[:0]
	b = append(b, `{"time":"`...)
	b = start.Add(elapsed).UTC().AppendFormat(b, time.RFC3339Nano)
	b = append(b, `","level":"INFO","msg":"Request","host":`...)
	b = appendJSONString(b, r.Host)
	b = append(b, `,"port":`...)
	b = strconv.AppendInt(b, int64(port), 10)
	b = append(b, `,"path":`...)
	b = appendJSONString(b, r.URL.Path)
	b = append(b, `,"request_id":`...)
	b = appendJSONString(b, r.Header.Get("X-Request-Id"))
	b = append(b, `,"status":`...)
	b = strconv.AppendInt(b, int64(status), 10)
	b = append(b, `,"service":`...)
	b = appendJSONString(b, info.service)
	b = append(b, `,"target":`...)
	b = appendJSONString(b, info.target)
	b = append(b, `,"duration":`...)
	b = strconv.AppendInt(b, elapsed.Nanoseconds(), 10)
	b = append(b, `,"method":`...)
	b = appendJSONString(b, r.Method)
	b = append(b, `,"req_content_length":`...)
	b = strconv.AppendInt(b, r.ContentLength, 10)
	b = append(b, `,"req_content_type":`...)
	b = appendJSONString(b, r.Header.Get("Content-Type"))
	b = append(b, `,"resp_content_length":`...)
	b = strconv.AppendInt(b, rec.bytes, 10)
	b = append(b, `,"resp_content_type":`...)
	b = appendJSONString(b, responseHeader.Get("Content-Type"))
	b = append(b, `,"client_addr":`...)
	b = appendJSONString(b, clientAddr)
	b = append(b, `,"client_port":`...)
	b = appendJSONString(b, clientPort)
	b = append(b, `,"remote_addr":`...)
	b = appendJSONString(b, remoteAddr)
	b = append(b, `,"user_agent":`...)
	b = appendJSONString(b, r.Header.Get("User-Agent"))
	b = append(b, `,"proto":`...)
	b = appendJSONString(b, r.Proto)
	b = append(b, `,"scheme":"`...)
	b = append(b, scheme...)
	b = append(b, `","query":`...)
	query := r.URL.RawQuery
	if len(query) > maxLoggedQuery {
		query = query[:maxLoggedQuery] + "..."
	}
	b = appendJSONString(b, query)
	b = appendHeaders(b, info.requestHeaders, r.Header)
	b = appendHeaders(b, info.responseHeaders, responseHeader)
	b = append(b, "}\n"...)
	_, _ = l.out.Write(b)
	if cap(b) <= maxPooledLogBuffer {
		*bp = b
		l.pool.Put(bp)
	}
}

func appendHeaders(b []byte, headers []loggedHeader, header http.Header) []byte {
	for _, h := range headers {
		b = append(b, h.keyPrefix...)
		values := header[h.name]
		switch len(values) {
		case 0:
			b = append(b, `""`...)
		case 1:
			b = appendJSONString(b, values[0])
		default:
			b = appendJSONString(b, strings.Join(values, ","))
		}
	}
	return b
}

const hexDigits = "0123456789abcdef"

// appendJSONString appends s as a JSON string, escaped the way log/slog's JSON handler does.
func appendJSONString(b []byte, s string) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' {
				i++
				continue
			}
			b = append(b, s[start:i]...)
			b = append(b, '\\')
			switch c {
			case '"', '\\':
				b = append(b, c)
			case '\n':
				b = append(b, 'n')
			case '\r':
				b = append(b, 'r')
			case '\t':
				b = append(b, 't')
			default:
				b = append(b, 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b = append(b, s[start:i]...)
			b = append(b, `�`...)
			i += size
			start = i
			continue
		}
		if r == ' ' || r == ' ' {
			b = append(b, s[start:i]...)
			b = append(b, `\u202`...)
			b = append(b, hexDigits[r&0xf])
			i += size
			start = i
			continue
		}
		i += size
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}
