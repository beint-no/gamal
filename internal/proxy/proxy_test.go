package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/docker"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Split(strings.TrimSpace(s.b.String()), "\n")
}

type harness struct {
	t      *testing.T
	server *Server
	logs   *syncBuffer
	dir    string
}

func newHarness(t *testing.T, dir string) *harness {
	t.Helper()
	if dir == "" {
		var err error
		// Unix socket paths are short; t.TempDir() is too long on macOS.
		if dir, err = os.MkdirTemp("/tmp", "gamal-proxy-test"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
	logs := &syncBuffer{}
	server := NewServer(Config{
		Bind:               "127.0.0.1",
		DataDir:            dir,
		ReadHeaderTimeout:  10 * time.Second,
		IdleTimeout:        time.Minute,
		RequestBodyTimeout: time.Minute,
		LogOutput:          logs,
	})
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	return &harness{t: t, server: server, logs: logs, dir: dir}
}

func (h *harness) deploy(a DeployArgs) {
	h.t.Helper()
	if a.DeployTimeout == 0 {
		a.DeployTimeout = 5 * time.Second
	}
	a.TargetOptions.HealthCheckInterval = 20 * time.Millisecond
	if err := h.server.router.Deploy(context.Background(), a); err != nil {
		h.t.Fatal(err)
	}
}

// request sends one HTTP request to the proxy's plain port with the given Host.
func (h *harness) request(method, host, path string, body io.Reader, header ...string) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", h.server.HTTPPort(), path), body)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Host = host
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func backend(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/up" {
			return
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func named(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, name) }
}

func TestForwardsRequestAndWritesLogLine(t *testing.T) {
	var got *http.Request
	addr := backend(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "hello")
	})
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: addr, Hosts: []string{"app.test"}, TargetOptions: targetOptions{
		BufferRequests: true, BufferResponses: true, LogRequestHeaders: []string{"cache-control"},
	}})

	resp := h.request("GET", "APP.test:80", "/a%2Fb?x=1;y=2", nil,
		"X-Forwarded-For", "1.2.3.4", "X-Forwarded-Proto", "https", "Cache-Control", "no-cache")
	if body := readAll(t, resp); resp.StatusCode != 200 || body != "hello" {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
	if got.RequestURI != "/a%2Fb?x=1;y=2" || got.Host != "APP.test:80" {
		t.Errorf("app saw %q on host %q", got.RequestURI, got.Host)
	}
	if xff := got.Header.Get("X-Forwarded-For"); xff != "127.0.0.1" {
		t.Errorf("client-supplied X-Forwarded-For must be replaced, got %q", xff)
	}
	if proto := got.Header.Get("X-Forwarded-Proto"); proto != "http" {
		t.Errorf("X-Forwarded-Proto = %q", proto)
	}
	if id := got.Header.Get("X-Request-Id"); len(id) != 36 {
		t.Errorf("X-Request-Id = %q", id)
	}

	lines := h.logs.lines()
	line := lines[len(lines)-1]
	var keys []string
	dec := jsontext.NewDecoder(strings.NewReader(line))
	if _, err := dec.ReadToken(); err != nil {
		t.Fatalf("invalid log line %s: %v", line, err)
	}
	for dec.PeekKind() != '}' {
		key, err := dec.ReadToken()
		if err != nil {
			t.Fatalf("invalid log line %s: %v", line, err)
		}
		keys = append(keys, key.String())
		if err := dec.SkipValue(); err != nil {
			t.Fatalf("invalid log line %s: %v", line, err)
		}
	}
	want := "time level msg host port path request_id status service target duration method " +
		"req_content_length req_content_type resp_content_length resp_content_type client_addr client_port " +
		"remote_addr user_agent proto scheme query req_cache_control"
	if strings.Join(keys, " ") != want {
		t.Errorf("log keys\n got %s\nwant %s", strings.Join(keys, " "), want)
	}
	var entry map[string]any
	json.Unmarshal([]byte(line), &entry)
	for key, value := range map[string]any{
		"msg": "Request", "host": "APP.test:80", "path": "/a/b", "status": 200.0, "service": "web", "target": addr,
		"resp_content_length": 5.0, "remote_addr": "1.2.3.4", "query": "x=1;y=2", "req_cache_control": "no-cache",
	} {
		if entry[key] != value {
			t.Errorf("log %s = %v, want %v", key, entry[key], value)
		}
	}
}

func TestLogStringsAreEscapedLikeSlog(t *testing.T) {
	for _, s := range []string{"plain", `q"uo\te`, "tab\tnew\nline\r", "ctl\x01\x1f", "<html>&", "bad\xffutf8", "sep  ", "æøå 日本"} {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Info("m", "v", s)
		want := buf.String()[strings.Index(buf.String(), `"v":`)+4:]
		want = strings.TrimSuffix(want, "}\n")
		if got := string(appendJSONString(nil, s)); got != want {
			t.Errorf("%q: got %s, want %s", s, got, want)
		}
	}
}

func TestRoutingRedirectsAndErrors(t *testing.T) {
	addr := backend(t, named("app"))
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: addr, Hosts: []string{"app.test"}})
	h.deploy(DeployArgs{Service: "secure", Target: addr, Hosts: []string{"tls.test"}, TLS: true, TLSRedirect: true})

	if resp := h.request("GET", "other.test", "/", nil); resp.StatusCode != 404 {
		t.Errorf("unknown host: %d", resp.StatusCode)
	}
	resp := h.request("GET", "tls.test:80", "/a?b=c", nil)
	if resp.StatusCode != 301 || resp.Header.Get("Location") != "https://tls.test/a?b=c" {
		t.Errorf("redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := h.request("GET", "tls.test", "/.well-known/acme-challenge/unknown", nil); resp.StatusCode != 404 {
		t.Errorf("unknown ACME token: %d", resp.StatusCode)
	}

	err := h.server.router.Deploy(context.Background(), DeployArgs{Service: "thief", Target: addr, Hosts: []string{"app.test"}, DeployTimeout: time.Second})
	if err != errHostInUse {
		t.Errorf("deploying a host another service owns: %v", err)
	}
	err = h.server.router.Deploy(context.Background(), DeployArgs{Service: "dead", Target: "127.0.0.1:1", Hosts: []string{"dead.test"}, DeployTimeout: 100 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "failed to become healthy") {
		t.Errorf("deploying an unhealthy target: %v", err)
	}

	// A service without hosts serves whatever no other service claims.
	h.deploy(DeployArgs{Service: "catchall", Target: backend(t, named("catchall"))})
	if body := readAll(t, h.request("GET", "other.test", "/", nil)); body != "catchall" {
		t.Errorf("catch-all: %q", body)
	}
}

func TestDeployWaitsForRequestsOnTheOldTarget(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	oldAddr := backend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(started)
			<-release
		}
		io.WriteString(w, "old")
	})
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: oldAddr, Hosts: []string{"app.test"}})

	slow := make(chan string)
	go func() { slow <- readAll(t, h.request("GET", "app.test", "/slow", nil)) }()
	<-started

	deployed := make(chan struct{})
	go func() {
		h.deploy(DeployArgs{Service: "web", Target: backend(t, named("new")), Hosts: []string{"app.test"}, DrainTimeout: 5 * time.Second})
		close(deployed)
	}()
	// New requests reach the new target while the old one still drains.
	deadline := time.Now().Add(3 * time.Second)
	for readAll(t, h.request("GET", "app.test", "/", nil)) != "new" {
		if time.Now().After(deadline) {
			t.Fatal("new target never took over")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-deployed:
		t.Fatal("deploy returned while a request was still in flight on the old target")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if body := <-slow; body != "old" {
		t.Errorf("request in flight during the deploy got %q", body)
	}
	<-deployed
}

func TestDrainTimeoutCutsRequestsAndUpgradedConnections(t *testing.T) {
	hang := make(chan struct{})
	oldAddr := backend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "" {
			<-hang
			return
		}
		conn, rw, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: echo\r\nConnection: Upgrade\r\n\r\n")
		rw.Flush()
		io.Copy(conn, rw)
	})
	t.Cleanup(func() { close(hang) }) // before the backend closes, which waits for its handlers
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: oldAddr, Hosts: []string{"app.test"}})

	upgraded, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", h.server.HTTPPort()))
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	fmt.Fprint(upgraded, "GET /ws HTTP/1.1\r\nHost: app.test\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
	reader := bufio.NewReader(upgraded)
	if resp, err := http.ReadResponse(reader, nil); err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	fmt.Fprint(upgraded, "ping")
	echo := make([]byte, 4)
	if _, err := io.ReadFull(reader, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("upgraded connection does not echo: %q %v", echo, err)
	}

	status := make(chan int)
	go func() { status <- h.request("GET", "app.test", "/hang", nil).StatusCode }()
	for h.server.router.services["web"].target.Load().inflight.Load() < 2 {
		time.Sleep(time.Millisecond)
	}

	start := time.Now()
	h.deploy(DeployArgs{Service: "web", Target: backend(t, named("new")), Hosts: []string{"app.test"}, DrainTimeout: 200 * time.Millisecond})
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("deploy took %s with a 200ms drain timeout", took)
	}
	if code := <-status; code != http.StatusGatewayTimeout {
		t.Errorf("request cut by the drain got %d, want 504", code)
	}
	upgraded.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Errorf("upgraded connection should be closed by the drain, got %v", err)
	}
}

func TestSwappingTargetsUnderLoadLosesNoRequests(t *testing.T) {
	addrs := []string{backend(t, named("a")), backend(t, named("b"))}
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: addrs[0], Hosts: []string{"app.test"}})

	var failures, total atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				resp := h.request("POST", "app.test", "/", strings.NewReader("body"))
				body := readAll(t, resp)
				total.Add(1)
				if resp.StatusCode != 200 || (body != "a" && body != "b") {
					failures.Add(1)
				}
			}
		})
	}
	for i := range 30 {
		h.deploy(DeployArgs{Service: "web", Target: addrs[(i+1)%2], Hosts: []string{"app.test"}, DrainTimeout: 5 * time.Second,
			TargetOptions: targetOptions{BufferRequests: i%2 == 0, BufferResponses: i%3 == 0}})
	}
	close(stop)
	wg.Wait()
	if failures.Load() > 0 || total.Load() < 100 {
		t.Errorf("%d of %d requests failed across 30 target swaps", failures.Load(), total.Load())
	}
}

func TestBuffering(t *testing.T) {
	payload := strings.Repeat("0123456789", 30_000) // 300 kB, beyond the 64 kB memory buffer below
	addr := backend(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/echo":
			body, _ := io.ReadAll(r.Body) // read before writing: HTTP/1 handlers cannot interleave
			w.Write(body)
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: first\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	})
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: addr, Hosts: []string{"app.test"}, TargetOptions: targetOptions{
		BufferRequests: true, BufferResponses: true, MaxMemoryBufferSize: 64 << 10,
	}})
	h.deploy(DeployArgs{Service: "limited", Target: addr, Hosts: []string{"limited.test"}, TargetOptions: targetOptions{
		BufferRequests: true, BufferResponses: true, MaxRequestBodySize: 1000, MaxResponseBodySize: 500,
	}})

	for _, chunked := range []bool{false, true} {
		var body io.Reader = strings.NewReader(payload)
		if chunked {
			body = struct{ io.Reader }{body}
		}
		if got := readAll(t, h.request("POST", "app.test", "/echo", body)); got != payload {
			t.Errorf("chunked=%v: body spilled to disk came back changed (%d bytes)", chunked, len(got))
		}
	}
	if got := readAll(t, h.request("POST", "app.test", "/echo", strings.NewReader("small"))); got != "small" {
		t.Errorf("small body: %q", got)
	}

	// An event stream is not held back by response buffering.
	resp := h.request("GET", "app.test", "/events", nil)
	first := make([]byte, len("data: first\n\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "data: first\n\n" {
		t.Errorf("event stream: %q %v", first, err)
	}
	resp.Body.Close()

	if resp := h.request("POST", "limited.test", "/echo", strings.NewReader(strings.Repeat("x", 1001))); resp.StatusCode != 413 {
		t.Errorf("request over the limit: %d", resp.StatusCode)
	}
	if resp := h.request("POST", "limited.test", "/echo", struct{ io.Reader }{strings.NewReader(strings.Repeat("x", 1001))}); resp.StatusCode != 413 {
		t.Errorf("chunked request over the limit: %d", resp.StatusCode)
	}
	if resp := h.request("POST", "limited.test", "/echo", strings.NewReader(strings.Repeat("x", 501))); resp.StatusCode != 500 {
		t.Errorf("response over the limit: %d", resp.StatusCode)
	}
	if got := readAll(t, h.request("POST", "limited.test", "/echo", strings.NewReader(strings.Repeat("x", 500)))); len(got) != 500 {
		t.Errorf("response at the limit: %d bytes", len(got))
	}
}

func TestStopResumeAndStateSurviveRestart(t *testing.T) {
	addr := backend(t, named("app"))
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: addr, Hosts: []string{"app.test"}})
	if err := h.server.router.Stop("web", time.Second, "Back <soon>"); err != nil {
		t.Fatal(err)
	}
	resp := h.request("GET", "app.test", "/", nil)
	if body := readAll(t, resp); resp.StatusCode != 503 || !strings.Contains(body, "Back &lt;soon&gt;") {
		t.Errorf("stopped service: %d %q", resp.StatusCode, body)
	}

	h.server.Stop()
	restarted := newHarness(t, h.dir)
	if resp := restarted.request("GET", "app.test", "/", nil); resp.StatusCode != 503 {
		t.Errorf("service should still be stopped after a restart: %d", resp.StatusCode)
	}
	if err := restarted.server.router.Resume("web"); err != nil {
		t.Fatal(err)
	}
	if body := readAll(t, restarted.request("GET", "app.test", "/", nil)); body != "app" {
		t.Errorf("resumed service: %q", body)
	}
	if err := restarted.server.router.Remove("web"); err != nil {
		t.Fatal(err)
	}
	if resp := restarted.request("GET", "app.test", "/", nil); resp.StatusCode != 404 {
		t.Errorf("removed service: %d", resp.StatusCode)
	}
}

func TestDayLogWritesOneFilePerDayAndExpiresOldOnes(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"2029-12-01.jsonl", "2030-01-05.jsonl", "notes.txt"} {
		os.WriteFile(filepath.Join(dir, name), []byte("old\n"), 0o640)
	}
	now := time.Date(2030, 1, 10, 23, 59, 59, 0, time.UTC)
	log, err := openDayLog(dir, 14)
	if err != nil {
		t.Fatal(err)
	}
	log.mu.Lock()
	log.now = func() time.Time { return now }
	log.mu.Unlock()
	io.WriteString(log, "late\n")
	now = now.Add(2 * time.Second)
	io.WriteString(log, "early\n")
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	files := map[string]string{}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		data, _ := os.ReadFile(filepath.Join(dir, entry.Name()))
		files[entry.Name()] = string(data)
	}
	delete(files, time.Now().UTC().Format("2006-01-02")+".jsonl") // opened before the clock was set
	want := map[string]string{"2030-01-05.jsonl": "old\n", "notes.txt": "old\n", "2030-01-10.jsonl": "late\n", "2030-01-11.jsonl": "early\n"}
	if !maps.Equal(files, want) {
		t.Errorf("log files %q, want %q", files, want)
	}

	// A log opened again appends to the day's file.
	again, _ := openDayLog(dir, 0)
	again.Close()
	if _, err := os.Stat(filepath.Join(dir, "2030-01-11.jsonl")); err != nil {
		t.Error(err)
	}
}

func TestParsesTheDeployCommandGamalSends(t *testing.T) {
	interval, responseTimeout := 2*time.Second, 10*time.Minute
	cfg := &config.Config{Service: "shop", DeployTimeout: 3 * time.Minute, DrainTimeout: 30 * time.Second}
	role := config.Role{Name: "web", Proxy: &config.Proxy{
		Enabled: true, SSL: true, Hosts: []string{"shop.test", "www.shop.test"}, AppPort: 8080,
		HealthPath: "/actuator/health", HealthInterval: &interval, ResponseTimeout: &responseTimeout,
		BufferRequests: true, BufferResponses: false, LogRequestHdrs: []string{"Cache-Control", "Last-Modified"},
	}}
	argv := docker.ProxyDeploy(cfg, role, "0e5943db3aca")
	if strings.Join(argv[:6], " ") != "docker exec gamal-proxy gamal proxyd deploy" {
		t.Fatalf("unexpected command %v", argv)
	}
	a, err := parseDeploy(argv[6:], io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	o := a.TargetOptions
	if a.Service != "shop-web" || a.Target != "0e5943db3aca:8080" || strings.Join(a.Hosts, ",") != "shop.test,www.shop.test" ||
		!a.TLS || !a.TLSRedirect || a.DeployTimeout != 3*time.Minute || a.DrainTimeout != 30*time.Second ||
		o.HealthCheckPath != "/actuator/health" || o.HealthCheckInterval != interval || o.ResponseTimeout != responseTimeout ||
		!o.BufferRequests || o.BufferResponses || o.ForwardHeaders || strings.Join(o.LogRequestHeaders, ",") != "Cache-Control,Last-Modified" {
		t.Errorf("parsed %+v", a)
	}

	for _, unsupported := range [][]string{
		{"web", "--target=a:80", "--path-prefix=/api"},
		{"web", "--target=a:80,b:80"},
		{"web", "--target=a:80", "--tls-certificate-path=/cert.pem"},
		{"web"},
	} {
		if _, err := parseDeploy(unsupported, io.Discard); err == nil {
			t.Errorf("%v should be rejected", unsupported)
		}
	}
}

func TestServesHTTPSWithACachedCertificate(t *testing.T) {
	dir, _ := os.MkdirTemp("/tmp", "gamal-proxy-test")
	t.Cleanup(func() { os.RemoveAll(dir) })
	cacheDir := Config{DataDir: dir}.certsPath()
	// Bud's mail listeners read their certificate from this path.
	if cacheDir != filepath.Join(dir, "certs") {
		t.Fatalf("certificate cache moved to %s", cacheDir)
	}
	writeCertificate(t, cacheDir, "tls.test")

	h := newHarness(t, dir)
	h.deploy(DeployArgs{Service: "secure", Target: backend(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get("X-Forwarded-Proto"))
	}), Hosts: []string{"tls.test"}, TLS: true, TLSRedirect: true})

	client := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return net.Dial(network, fmt.Sprintf("127.0.0.1:%d", h.server.HTTPSPort()))
		},
	}}
	resp, err := client.Get("https://tls.test/")
	if err != nil {
		t.Fatal(err)
	}
	if body := readAll(t, resp); resp.ProtoMajor != 2 || body != "https" {
		t.Errorf("got HTTP/%d %q", resp.ProtoMajor, body)
	}
	if _, err := client.Get("https://unknown.test/"); err == nil {
		t.Error("a host without a service must not get a certificate")
	}
}

func writeCertificate(t *testing.T, dir, host string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	var out bytes.Buffer
	pem.Encode(&out, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, host), out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRequestsWaitForAReplacedTargetInsteadOfFailing(t *testing.T) {
	echo := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		io.WriteString(w, "new:"+string(body))
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	goneAddr := gone.Listener.Addr().String()
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: backend(t, named("old")), Hosts: []string{"app.test"}, TargetOptions: targetOptions{BufferRequests: true}})
	// The old container disappears before its replacement is deployed, as when two cannot run at once.
	h.server.router.services["web"].target.Load().addr = goneAddr
	gone.Close()

	answers := make(chan string, 2)
	go func() { answers <- readAll(t, h.request("GET", "app.test", "/", nil)) }()
	go func() { answers <- readAll(t, h.request("POST", "app.test", "/", strings.NewReader("mail"))) }()
	time.Sleep(300 * time.Millisecond)
	h.deploy(DeployArgs{Service: "web", Target: backend(t, echo), Hosts: []string{"app.test"}, TargetOptions: targetOptions{BufferRequests: true}})
	got := []string{<-answers, <-answers}
	slices.Sort(got)
	if strings.Join(got, ",") != "new:,new:mail" {
		t.Errorf("got %q", got)
	}
}

func truncatedResponse(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "10")
	io.WriteString(w, "short")
}

func TestAbortedResponseReleasesTarget(t *testing.T) {
	for _, buffered := range []bool{false, true} {
		t.Run(fmt.Sprintf("buffered=%t", buffered), func(t *testing.T) {
			h := newHarness(t, "")
			h.deploy(DeployArgs{Service: "web", Target: backend(t, truncatedResponse),
				TargetOptions: targetOptions{BufferResponses: buffered}})
			resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", h.server.HTTPPort()))
			if err == nil {
				_, err = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			if err == nil {
				t.Fatal("expected an aborted response")
			}
			target := h.server.router.services["web"].target.Load()
			if n := target.inflight.Load(); n != 0 {
				t.Fatalf("aborted response left %d requests in flight", n)
			}
		})
	}
}

func TestIncompleteHealthResponse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"truncated", truncatedResponse},
		{"stalled", func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := httptest.NewServer(tc.handler)
			defer app.Close()
			target, err := newTarget(app.Listener.Addr().String(), targetOptions{HealthCheckTimeout: 250 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			defer target.dispose()
			if err := target.checkHealth(t.Context(), app.Client(), app.URL); err == nil {
				t.Fatal("incomplete 200 response counted as healthy")
			}
		})
	}
}

func TestBufferedResponseFailedHijackDoesNotSwallowError(t *testing.T) {
	rr := httptest.NewRecorder()
	rec := &recorder{ResponseWriter: rr}
	buf := newBufferedResponse(rec, t.TempDir(), 1024, 0)
	defer buf.release()

	if _, _, err := buf.Hijack(); err != http.ErrNotSupported {
		t.Fatalf("got hijack error %v, want %v", err, http.ErrNotSupported)
	}
	writeError(buf, http.StatusBadGateway, "")
	if err := buf.send(); err != nil {
		t.Fatalf("send: %v", err)
	}
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusBadGateway)
	}
	if !strings.Contains(rr.Body.String(), "502 Bad Gateway") {
		t.Fatalf("body = %q", rr.Body.String())
	}
}

func TestBufferedResponseStreamingContentTypeCaseAndParams(t *testing.T) {
	rr := httptest.NewRecorder()
	buf := newBufferedResponse(rr, t.TempDir(), 1024, 0)
	defer buf.release()

	buf.Header().Set("Content-Type", "Text/Event-Stream ; charset=utf-8")
	buf.WriteHeader(http.StatusOK)
	if !buf.streaming {
		t.Fatal("expected streaming mode for case-variant text/event-stream with parameters")
	}
	if _, err := io.WriteString(buf, "data: hi\n\n"); err != nil {
		t.Fatal(err)
	}
	if rr.Body.String() != "data: hi\n\n" {
		t.Fatalf("expected immediate write, got %q", rr.Body.String())
	}
}

func TestServerStartClosesHTTPListenerOnFailure(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpPort := free.Addr().(*net.TCPAddr).Port
	free.Close()

	dir, err := os.MkdirTemp("/tmp", "gamal-proxy-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	srv := NewServer(Config{
		Bind:      "127.0.0.1",
		HTTPPort:  httpPort,
		HTTPSPort: busyPort,
		DataDir:   dir,
		LogOutput: io.Discard,
	})
	if err := srv.Start(); err == nil {
		srv.Stop()
		t.Fatal("expected Start to fail when HTTPS port is already bound")
	}
	rebound, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", httpPort))
	if err != nil {
		t.Fatalf("HTTP listener leaked after Start failure: %v", err)
	}
	rebound.Close()
}

func TestLongQueryIsCutInTheLogOnly(t *testing.T) {
	var got string
	addr := backend(t, func(w http.ResponseWriter, r *http.Request) { got = r.URL.RawQuery })
	h := newHarness(t, "")
	h.deploy(DeployArgs{Service: "web", Target: addr, Hosts: []string{"app.test"}})

	for _, length := range []int{maxLoggedQuery, maxLoggedQuery + 1} {
		query := strings.Repeat("q", length)
		readAll(t, h.request("GET", "app.test:80", "/?"+query, nil))
		if got != query {
			t.Errorf("app saw %d of %d query characters", len(got), length)
		}
		want := query
		if length > maxLoggedQuery {
			want = query[:maxLoggedQuery] + "..."
		}
		lines := h.logs.lines()
		var entry map[string]any
		json.Unmarshal([]byte(lines[len(lines)-1]), &entry)
		if entry["query"] != want {
			t.Errorf("query of %d characters logged as %v", length, entry["query"])
		}
	}
}

func TestAccessLogHandlesEmptyAndMultipleHeaders(t *testing.T) {
	headers := compileLoggedHeaders("req_", []string{"Cache-Control", "X-Multi", "X-Single"})
	h := http.Header{
		"X-Multi":  {"a", "b"},
		"X-Single": {"only"},
	}
	got := string(appendHeaders(nil, headers, h))
	want := `,"req_cache_control":"","req_x_multi":"a,b","req_x_single":"only"`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestDayLogKeepsLinesWhileTheFileCannotBeWritten(t *testing.T) {
	log, err := openDayLog(t.TempDir(), 14)
	if err != nil {
		t.Fatal(err)
	}
	log.mu.Lock()
	working := log.file
	log.file, _ = os.Open(working.Name()) // read-only: every write fails, as on a full disk
	log.mu.Unlock()
	io.WriteString(log, "during\n")
	log.mu.Lock()
	if err := log.flush(); err == nil {
		t.Error("writing to a read-only file succeeded")
	}
	log.file.Close()
	log.file = working
	log.mu.Unlock()
	io.WriteString(log, "after\n")
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(working.Name()); string(data) != "during\nafter\n" {
		t.Errorf("log %q", data)
	}
}

func TestDrainCancelsAnUpgradeThatArrivesDuringIt(t *testing.T) {
	target, err := newTarget("app:80", targetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	target.inflight.Add(1)
	drained := make(chan struct{})
	go func() { target.drain(time.Minute); close(drained) }()
	for !target.draining.Load() {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target.addUpgrade(&cancel)
	select {
	case <-ctx.Done():
		target.release()
	case <-time.After(5 * time.Second):
		t.Fatal("the upgraded connection was left open")
	}
	<-drained
}

func TestRestoreStateBuildsTableBeforeLoadingCertificates(t *testing.T) {
	dir := t.TempDir()
	statePath := Config{DataDir: dir}.statePath()

	r1 := NewRouter(statePath)
	if err := r1.Deploy(context.Background(), DeployArgs{
		Service:       "secure",
		Target:        backend(t, named("ok")),
		Hosts:         []string{"tls.test"},
		TLS:           true,
		DeployTimeout: 5 * time.Second,
		TargetOptions: targetOptions{HealthCheckInterval: 20 * time.Millisecond},
	}); err != nil {
		t.Fatal(err)
	}

	r2 := NewRouter(statePath)
	var called []string
	r2.certificateWanted = func(hosts []string) {
		for _, host := range hosts {
			if !r2.allowsCertificate(host) {
				t.Errorf("allowsCertificate(%q) = false during certificateWanted", host)
			}
		}
		if len(r2.List()) != 1 {
			t.Errorf("expected 1 restored service, got %d", len(r2.List()))
		}
		called = append(called, hosts...)
	}
	r2.restoreState()
	if !slices.Equal(called, []string{"tls.test"}) {
		t.Fatalf("certificateWanted got %v, want [tls.test]", called)
	}
}

func TestBufferedResponseOverflowClearsBackendHeaders(t *testing.T) {
	addr := backend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "session=secret")
		w.Header().Set("Content-Disposition", `attachment; filename="report.pdf"`)
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("X-Backend", "leaky")
		io.WriteString(w, strings.Repeat("x", 501))
	})
	h := newHarness(t, "")
	h.deploy(DeployArgs{
		Service: "limited",
		Target:  addr,
		Hosts:   []string{"limited.test"},
		TargetOptions: targetOptions{
			BufferResponses:     true,
			MaxResponseBodySize: 500,
		},
	})
	resp := h.request("GET", "limited.test", "/", nil)
	_ = readAll(t, resp)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	for _, name := range []string{"Set-Cookie", "Content-Disposition", "ETag", "X-Backend"} {
		if v := resp.Header.Get(name); v != "" {
			t.Errorf("500 overflow response leaked backend header %s: %q", name, v)
		}
	}
}

type deadlineWriter struct {
	http.ResponseWriter
	invalidated atomic.Bool
	calls       atomic.Int64
}

func (w *deadlineWriter) SetReadDeadline(time.Time) error {
	if w.invalidated.Load() {
		panic("SetReadDeadline called after handler returned")
	}
	w.calls.Add(1)
	return nil
}

func TestDeadlineBodyStopsUpdatingDeadlineAfterDone(t *testing.T) {
	w := &deadlineWriter{ResponseWriter: httptest.NewRecorder()}
	req := httptest.NewRequest("POST", "https://tls.test/", strings.NewReader("hello world"))
	req.ProtoMajor = 2
	body := newDeadlineBody(w, req, time.Minute)

	buf := make([]byte, 5)
	if _, err := body.Read(buf); err != nil {
		t.Fatal(err)
	}
	body.done()
	w.invalidated.Store(true)
	callsAfterDone := w.calls.Load()

	if _, err := body.Read(buf); err != nil {
		t.Fatal(err)
	}
	if w.calls.Load() != callsAfterDone {
		t.Fatalf("SetReadDeadline called %d times after done", w.calls.Load()-callsAfterDone)
	}
}

func TestHTTP2EarlyResponseWithRequestBody(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "gamal-proxy-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	writeCertificate(t, Config{DataDir: dir}.certsPath(), "tls.test")

	srv := NewServer(Config{
		Bind:               "127.0.0.1",
		DataDir:            dir,
		ReadHeaderTimeout:  10 * time.Second,
		IdleTimeout:        time.Minute,
		RequestBodyTimeout: time.Minute,
		LogOutput:          io.Discard,
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)

	if err := srv.router.Deploy(context.Background(), DeployArgs{
		Service: "secure",
		Target: backend(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "2")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, "no")
			w.(http.Flusher).Flush()
			time.Sleep(30 * time.Millisecond)
		}),
		Hosts:         []string{"tls.test"},
		TLS:           true,
		DeployTimeout: 5 * time.Second,
		TargetOptions: targetOptions{HealthCheckInterval: 20 * time.Millisecond},
	}); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return net.Dial(network, fmt.Sprintf("127.0.0.1:%d", srv.HTTPSPort()))
		},
	}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			chunk := make([]byte, 32<<10)
			for range 15 {
				pr, pw := io.Pipe()
				go func() {
					for range 128 {
						if _, err := pw.Write(chunk); err != nil {
							return
						}
					}
					pw.Close()
				}()
				resp, err := client.Post("https://tls.test/", "text/plain", pr)
				if err == nil {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if resp.StatusCode != http.StatusUnauthorized {
						t.Errorf("status = %d, want 401", resp.StatusCode)
					}
				}
				pw.Close()
			}
		})
	}
	wg.Wait()
}
