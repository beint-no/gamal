package proxy

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"uuid"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

const (
	acmeChallengePrefix = "/.well-known/acme-challenge/"
	shutdownTimeout     = 8 * time.Second
)

type Config struct {
	Bind      string
	HTTPPort  int
	HTTPSPort int
	// ConfigDir holds the state file and the certificate cache.
	ConfigDir  string
	SocketPath string
	// ACMEDirectory is the certificate authority; empty means Let's Encrypt.
	ACMEDirectory string

	ReadHeaderTimeout  time.Duration
	IdleTimeout        time.Duration
	RequestBodyTimeout time.Duration

	LogOutput io.Writer
}

func (c Config) statePath() string { return filepath.Join(c.ConfigDir, "kamal-proxy.state") }
func (c Config) certsPath() string { return filepath.Join(c.ConfigDir, "certs") }

// certCachePath scopes the cache by certificate authority, with the layout kamal-proxy uses.
func (c Config) certCachePath() string {
	sum := sha256.Sum256([]byte(c.ACMEDirectory))
	return filepath.Join(c.certsPath(), hex.EncodeToString(sum[:]))
}

type Server struct {
	cfg    Config
	router *Router
	log    *accessLog
	certs  *autocert.Manager
	cache  autocert.Cache
	// acmeHTTP answers HTTP-01 challenges.
	acmeHTTP http.Handler

	httpListener    net.Listener
	httpsListener   net.Listener
	controlListener net.Listener
	httpServer      *http.Server
	httpsServer     *http.Server
	controlServer   *http.Server
}

func NewServer(cfg Config) *Server {
	if cfg.LogOutput == nil {
		cfg.LogOutput = os.Stdout
	}
	s := &Server{
		cfg:    cfg,
		router: NewRouter(cfg.statePath(), cfg.certsPath(), cfg.ACMEDirectory),
		log:    newAccessLog(cfg.LogOutput, cfg.HTTPPort, cfg.HTTPSPort),
		cache:  autocert.DirCache(cfg.certCachePath()),
	}
	s.certs = &autocert.Manager{
		Prompt: autocert.AcceptTOS,
		Cache:  s.cache,
		Client: &acme.Client{DirectoryURL: cfg.ACMEDirectory},
		HostPolicy: func(_ context.Context, host string) error {
			// An HTTP-01 validator may name the port in its Host header.
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			if !s.router.allowsCertificate(strings.ToLower(host)) {
				return fmt.Errorf("unknown server name %q", host)
			}
			return nil
		},
	}
	s.acmeHTTP = s.certs.HTTPHandler(http.NotFoundHandler())
	s.router.certificateWanted = s.keepRenewed
	return s
}

func (s *Server) Start() error {
	s.router.restoreState()

	var err error
	if s.httpListener, err = net.Listen("tcp", net.JoinHostPort(s.cfg.Bind, strconv.Itoa(s.cfg.HTTPPort))); err != nil {
		return err
	}
	if s.httpsListener, err = net.Listen("tcp", net.JoinHostPort(s.cfg.Bind, strconv.Itoa(s.cfg.HTTPSPort))); err != nil {
		return err
	}
	s.httpServer = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout,
		IdleTimeout:       s.cfg.IdleTimeout,
	}
	s.httpsServer = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout,
		IdleTimeout:       s.cfg.IdleTimeout,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			CipherSuites: []uint16{
				tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
				tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
			},
			NextProtos:     []string{"h2", "http/1.1", acme.ALPNProto},
			GetCertificate: s.getCertificate,
		},
	}
	if err := s.startControl(); err != nil {
		return err
	}
	go s.httpServer.Serve(s.httpListener)
	go s.httpsServer.ServeTLS(s.httpsListener, "", "")
	slog.Info("Server started", "http", s.HTTPPort(), "https", s.HTTPSPort())
	return nil
}

func (s *Server) Stop() {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	done := make(chan struct{}, 2)
	for _, srv := range []*http.Server{s.httpServer, s.httpsServer} {
		go func() {
			if err := srv.Shutdown(ctx); errors.Is(err, context.DeadlineExceeded) {
				slog.Warn("Closing active connections")
				srv.Close()
			}
			done <- struct{}{}
		}()
	}
	s.controlServer.Close()
	<-done
	<-done
	slog.Info("Server stopped")
}

func (s *Server) HTTPPort() int  { return s.httpListener.Addr().(*net.TCPAddr).Port }
func (s *Server) HTTPSPort() int { return s.httpsListener.Addr().(*net.TCPAddr).Port }

func (s *Server) getCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if hello.ServerName == "" {
		hello.ServerName = s.router.table.Load().defaultTLSHost
		if hello.ServerName == "" {
			return nil, errors.New("no server name provided")
		}
	}
	return s.certs.GetCertificate(hello)
}

// keepRenewed loads the certificates already issued for hosts, which starts their renewal
// timers. Without it a certificate is renewed only if HTTPS requests keep arriving for its
// host, and Bud's mail listeners reuse a certificate whose host sees little web traffic.
func (s *Server) keepRenewed(hosts []string) {
	for _, host := range hosts {
		go func() {
			if _, err := s.cache.Get(context.Background(), host); err != nil {
				return
			}
			hello := &tls.ClientHelloInfo{
				ServerName:       host,
				CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
				SupportedCurves:  []tls.CurveID{tls.CurveP256},
				SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
			}
			if _, err := s.certs.GetCertificate(hello); err != nil {
				slog.Warn("Unable to load certificate", "host", host, "error", err)
			}
		}()
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Header.Get("X-Request-Id") == "" {
		r.Header.Set("X-Request-Id", uuid.New().String())
	}
	rec := &recorder{ResponseWriter: w}
	var info requestLog
	completed := false
	defer func() {
		if !completed && rec.status == 0 {
			// The handler was aborted before anything reached the client.
			rec.status = http.StatusBadGateway
		}
		s.log.log(start, r, rec, &info)
	}()
	s.serve(rec, r, &info)
	completed = true
}

func (s *Server) serve(rec *recorder, r *http.Request, info *requestLog) {
	if s.cfg.RequestBodyTimeout > 0 && hasBody(r) {
		r.Body = newDeadlineBody(rec, r, s.cfg.RequestBodyTimeout)
	}

	svc := s.router.table.Load().lookup(r.Host)
	if svc == nil {
		writeError(rec, http.StatusNotFound, "")
		return
	}
	cfg := svc.cfg.Load()
	if r.TLS == nil && cfg.TLS && strings.HasPrefix(r.URL.Path, acmeChallengePrefix) {
		s.acmeHTTP.ServeHTTP(rec, r)
		return
	}
	info.service = svc.name
	if r.TLS != nil && !cfg.TLS {
		writeError(rec, http.StatusServiceUnavailable, "")
		return
	}
	if r.TLS == nil && cfg.TLS && cfg.TLSRedirect {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		rec.Header().Set("Connection", "close")
		http.Redirect(rec, r, "https://"+host+r.URL.RequestURI(), http.StatusMovedPermanently)
		return
	}

	t, stopMessage := svc.acquire()
	if t == nil {
		message := ""
		if stopMessage != nil {
			message = *stopMessage
		}
		writeError(rec, http.StatusServiceUnavailable, message)
		return
	}
	defer t.release()
	info.target = t.addr
	info.requestHeaders = t.opts.LogRequestHeaders
	info.responseHeaders = t.opts.LogResponseHeaders
	s.forward(rec, r, t)
}

func (s *Server) forward(rec *recorder, r *http.Request, t *target) {
	if r.Header.Get("Upgrade") != "" {
		// A drain closes upgraded connections by cancelling them.
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		t.addUpgrade(&cancel)
		defer t.removeUpgrade(&cancel)
		r = r.WithContext(ctx)
	}

	if t.opts.BufferRequests && hasBody(r) {
		body, err := bufferRequestBody(r, t.opts.MaxMemoryBufferSize, t.opts.MaxRequestBodySize)
		if err != nil {
			s.requestBodyError(rec, r, err)
			return
		}
		defer body.Close()
		r.Body = body
	}

	if !t.opts.BufferResponses {
		t.proxy.ServeHTTP(rec, r)
		return
	}
	buffered := newBufferedResponse(rec, t.opts.MaxMemoryBufferSize, t.opts.MaxResponseBodySize)
	defer buffered.release()
	t.proxy.ServeHTTP(buffered, r)
	if err := buffered.send(); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			slog.Info("Response exceeded max response limit", "path", r.URL.Path)
		} else {
			slog.Error("Error sending response", "path", r.URL.Path, "error", err)
		}
		header := rec.Header()
		header.Del("Content-Length")
		header.Del("Content-Encoding")
		writeError(rec, http.StatusInternalServerError, "")
	}
}

func (s *Server) requestBodyError(rec *recorder, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, errBodyTooLarge) || errors.As(err, &tooLarge):
		writeError(rec, http.StatusRequestEntityTooLarge, "")
	case errors.Is(err, errBodyTimeout):
		slog.Info("Timed out reading request body", "path", r.URL.Path, "error", err)
		writeError(rec, http.StatusRequestTimeout, "")
	case isChunkedEncodingError(err):
		slog.Info("Malformed chunked request", "path", r.URL.Path, "error", err)
		writeError(rec, http.StatusBadRequest, "")
	case r.Context().Err() != nil:
		// The client gave up mid-upload and will not see this; the status is for the access log.
		rec.WriteHeader(statusClientClosedRequest)
	default:
		slog.Error("Error buffering request", "path", r.URL.Path, "error", err)
		writeError(rec, http.StatusInternalServerError, "")
	}
}

// writeError sends the proxy's own error page. message is shown as given, for a stopped service.
func writeError(w http.ResponseWriter, status int, message string) {
	title := strconv.Itoa(status) + " " + http.StatusText(status)
	page := `<!doctype html><html lang="en"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width, initial-scale=1">` +
		`<meta name="robots" content="noindex, nofollow"><title>` + title + `</title>` +
		`<style>body{font:1.125rem/1.5 system-ui,sans-serif;margin:15vh auto;max-width:32rem;padding:0 1.5rem;color:#1b1b1b}` +
		`h1{font-size:1.5rem}</style></head><body><h1>` + title + `</h1>`
	if message != "" {
		page += `<p>` + html.EscapeString(message) + `</p>`
	}
	page += "</body></html>\n"
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Length", strconv.Itoa(len(page)))
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, page)
}
