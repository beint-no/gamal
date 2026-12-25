package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	statusClientClosedRequest = 499
	healthCheckUserAgent      = "gamal-proxy"

	defaultTargetTimeout       = 30 * time.Second
	defaultHealthCheckPath     = "/up"
	defaultHealthCheckInterval = time.Second
	defaultHealthCheckTimeout  = 5 * time.Second
	defaultMaxMemoryBufferSize = 1 << 20

	dialTimeout = 10 * time.Second
	// Shorter than the keep-alive timeout of the app servers behind the proxy (60 s in Tomcat),
	// so the proxy retires an idle connection before the app can close it under a request.
	idleConnTimeout   = 30 * time.Second
	drainPollInterval = 5 * time.Millisecond
	drainSettleTime   = time.Second
	copyBufferSize    = 32 << 10
)

var (
	errNeverHealthy  = errors.New("target failed to become healthy within configured timeout")
	targetPattern    = regexp.MustCompile(`^(\w[-_.\w+]+)(:\d+)?$`)
	copyBufferPool   = &bufferPool{pool: sync.Pool{New: func() any { return new([copyBufferSize]byte) }}}
	errHealthTimeout = errors.New("request timed out")
)

type targetOptions struct {
	HealthCheckPath     string        `json:"health_check_path"`
	HealthCheckInterval time.Duration `json:"health_check_interval"`
	HealthCheckTimeout  time.Duration `json:"health_check_timeout"`
	ResponseTimeout     time.Duration `json:"response_timeout"`
	BufferRequests      bool          `json:"buffer_requests"`
	BufferResponses     bool          `json:"buffer_responses"`
	MaxMemoryBufferSize int64         `json:"max_memory_buffer_size"`
	MaxRequestBodySize  int64         `json:"max_request_body_size"`
	MaxResponseBodySize int64         `json:"max_response_body_size"`
	LogRequestHeaders   []string      `json:"log_request_headers"`
	LogResponseHeaders  []string      `json:"log_response_headers"`
	ForwardHeaders      bool          `json:"forward_headers"`
}

func (o *targetOptions) applyDefaults() {
	if o.HealthCheckPath == "" {
		o.HealthCheckPath = defaultHealthCheckPath
	}
	if o.HealthCheckInterval <= 0 {
		o.HealthCheckInterval = defaultHealthCheckInterval
	}
	if o.HealthCheckTimeout <= 0 {
		o.HealthCheckTimeout = defaultHealthCheckTimeout
	}
	if o.ResponseTimeout <= 0 {
		o.ResponseTimeout = defaultTargetTimeout
	}
	if o.MaxMemoryBufferSize <= 0 {
		o.MaxMemoryBufferSize = defaultMaxMemoryBufferSize
	}
	o.LogRequestHeaders = slices.Clone(o.LogRequestHeaders)
	for i, h := range o.LogRequestHeaders {
		o.LogRequestHeaders[i] = http.CanonicalHeaderKey(h)
	}
	o.LogResponseHeaders = slices.Clone(o.LogResponseHeaders)
	for i, h := range o.LogResponseHeaders {
		o.LogResponseHeaders[i] = http.CanonicalHeaderKey(h)
	}
}

// target is one app container. Its transport owns every connection to the container, which is
// how a drain that runs out of time can cut the requests still in flight.
type target struct {
	addr           string
	opts           targetOptions
	logReqHeaders  []loggedHeader
	logRespHeaders []loggedHeader
	transport      *http.Transport
	proxy          *httputil.ReverseProxy

	inflight atomic.Int64
	draining atomic.Bool

	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	upgrades map[*context.CancelFunc]struct{}
}

func newTarget(addr string, opts targetOptions) (*target, error) {
	if !targetPattern.MatchString(addr) {
		return nil, fmt.Errorf("%s: invalid target", addr)
	}
	opts.applyDefaults()
	t := &target{
		addr:           addr,
		opts:           opts,
		logReqHeaders:  compileLoggedHeaders("req_", opts.LogRequestHeaders),
		logRespHeaders: compileLoggedHeaders("resp_", opts.LogResponseHeaders),
		conns:          map[net.Conn]struct{}{},
		upgrades:       map[*context.CancelFunc]struct{}{},
	}
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	t.transport = &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return t.track(c), nil
		},
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       idleConnTimeout,
		ResponseHeaderTimeout: opts.ResponseTimeout,
		// Pass the client's Accept-Encoding through; never decompress on the app's behalf.
		DisableCompression: true,
	}
	t.proxy = &httputil.ReverseProxy{
		Rewrite:      t.rewrite,
		ErrorHandler: t.proxyError,
		Transport:    t.transport,
		BufferPool:   copyBufferPool,
	}
	return t, nil
}

func (t *target) release() { t.inflight.Add(-1) }

func (t *target) rewrite(pr *httputil.ProxyRequest) {
	if t.opts.ForwardHeaders {
		pr.Out.Header["X-Forwarded-For"] = pr.In.Header["X-Forwarded-For"]
	}
	pr.SetXForwarded()
	if t.opts.ForwardHeaders {
		if v := pr.In.Header.Get("X-Forwarded-Proto"); v != "" {
			pr.Out.Header.Set("X-Forwarded-Proto", v)
		}
		if v := pr.In.Header.Get("X-Forwarded-Host"); v != "" {
			pr.Out.Header.Set("X-Forwarded-Host", v)
		}
	}
	// Out starts as a copy of In, so the path, the query (including parts Go cannot parse) and
	// the Host header reach the app exactly as the client sent them.
	pr.Out.URL.Scheme = "http"
	pr.Out.URL.Host = t.addr
	pr.Out.URL.RawQuery = pr.In.URL.RawQuery
}

func (t *target) proxyError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case isMaxBytesError(err):
		writeError(w, http.StatusRequestEntityTooLarge, "")
	case errors.Is(err, errBodyTimeout) || bodyTimedOut(r):
		slog.Info("Timed out reading request body", "target", t.addr, "path", r.URL.Path, "error", err)
		writeError(w, http.StatusRequestTimeout, "")
	case isTimeout(err):
		writeError(w, http.StatusGatewayTimeout, "")
	case errors.Is(err, context.Canceled) && r.Context().Err() != nil:
		// The client is gone and will not see this; the status is for the access log.
		w.WriteHeader(statusClientClosedRequest)
	case isDialError(err) && markUnreached(w):
		// Nothing was sent; the server decides whether to try the service's target again,
		// even if the unreachable old target is already draining for a replacement.
	case t.draining.Load():
		slog.Info("Request cancelled due to draining", "target", t.addr, "path", r.URL.Path)
		writeError(w, http.StatusGatewayTimeout, "")
	case isChunkedEncodingError(err):
		slog.Info("Malformed request", "target", t.addr, "path", r.URL.Path, "error", err)
		writeError(w, http.StatusBadRequest, "")
	default:
		slog.Error("Error while proxying", "target", t.addr, "path", r.URL.Path, "error", err)
		writeError(w, http.StatusBadGateway, "")
	}
}

func markUnreached(w http.ResponseWriter) bool {
	for {
		if rec, ok := w.(*recorder); ok {
			if !rec.resendable {
				return false
			}
			rec.unreached = true
			return true
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = u.Unwrap()
	}
}

func isMaxBytesError(err error) bool {
	_, ok := errors.AsType[*http.MaxBytesError](err)
	return ok
}

func isDialError(err error) bool {
	op, ok := errors.AsType[*net.OpError](err)
	return ok && op.Op == "dial"
}

// waitHealthy polls the health check path until it answers 2xx.
func (t *target) waitHealthy(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	url := "http://" + t.addr + t.opts.HealthCheckPath
	client := &http.Client{
		Transport:     t.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ticker := time.NewTicker(t.opts.HealthCheckInterval)
	defer ticker.Stop()
	for {
		err := t.checkHealth(ctx, client, url)
		if err == nil {
			slog.Info("Target health updated", "target", t.addr, "state", "healthy", "was", "adding")
			return nil
		}
		if ctx.Err() == nil {
			slog.Info("Healthcheck failed", "url", url, "error", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (%s)", errNeverHealthy, timeout)
		case <-ticker.C:
		}
	}
}

func (t *target) checkHealth(ctx context.Context, client *http.Client, url string) error {
	ctx, cancel := context.WithTimeout(ctx, t.opts.HealthCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", healthCheckUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errHealthTimeout
		}
		return err
	}
	defer resp.Body.Close()
	_, readErr := io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("unexpected status (%d)", resp.StatusCode)
	}
	if errors.Is(readErr, context.DeadlineExceeded) {
		return errHealthTimeout
	}
	return readErr
}

// drain waits for the requests in flight, then cuts the ones that outlast the timeout. Upgraded
// connections such as WebSockets have no natural end, so they are closed at the start.
func (t *target) drain(timeout time.Duration) {
	t.draining.Store(true)
	t.cancelUpgrades()
	if !t.waitIdle(timeout) {
		t.closeConns()
		t.waitIdle(drainSettleTime)
	}
	t.transport.CloseIdleConnections()
}

func (t *target) waitIdle(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for t.inflight.Load() > 0 {
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(drainPollInterval)
	}
	return true
}

func (t *target) dispose() { t.transport.CloseIdleConnections() }

type trackedConn struct {
	net.Conn
	target *target
}

func (c *trackedConn) Close() error {
	c.target.mu.Lock()
	delete(c.target.conns, c)
	c.target.mu.Unlock()
	return c.Conn.Close()
}

func (t *target) track(c net.Conn) net.Conn {
	tc := &trackedConn{Conn: c, target: t}
	t.mu.Lock()
	t.conns[tc] = struct{}{}
	t.mu.Unlock()
	return tc
}

func (t *target) closeConns() {
	t.mu.Lock()
	conns := make([]net.Conn, 0, len(t.conns))
	for c := range t.conns {
		conns = append(conns, c)
	}
	t.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// addUpgrade registers an upgraded connection for a drain to cancel. One that arrives after the
// drain cancelled the others is cancelled here, or the drain would wait its full timeout for it.
func (t *target) addUpgrade(cancel *context.CancelFunc) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.upgrades[cancel] = struct{}{}
	if t.draining.Load() {
		(*cancel)()
	}
}

func (t *target) removeUpgrade(cancel *context.CancelFunc) {
	t.mu.Lock()
	delete(t.upgrades, cancel)
	t.mu.Unlock()
}

func (t *target) cancelUpgrades() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for cancel := range t.upgrades {
		(*cancel)()
	}
}

type bufferPool struct{ pool sync.Pool }

func (p *bufferPool) Get() []byte { return p.pool.Get().(*[copyBufferSize]byte)[:] }
func (p *bufferPool) Put(b []byte) {
	if cap(b) == copyBufferSize {
		p.pool.Put((*[copyBufferSize]byte)(b[:copyBufferSize]))
	}
}

func isTimeout(err error) bool {
	netErr, ok := errors.AsType[net.Error](err)
	return ok && netErr.Timeout()
}

// The standard library reports chunked-encoding failures as plain errors, so they can only be
// recognised by message.
func isChunkedEncodingError(err error) bool {
	if err == nil {
		return false
	}
	switch err.Error() {
	case "invalid byte in chunk length",
		"http chunk length too large",
		"malformed chunked encoding",
		"trailer header without chunked transfer encoding",
		"too many trailers":
		return true
	}
	return false
}
