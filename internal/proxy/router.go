// Package proxy is gamal-proxy: the subset of kamal-proxy that gamal deployments use.
//
// It keeps kamal-proxy's contract (command line, state file, certificate cache and access log
// format), so it replaces the kamal-proxy container in place and either one can take over from
// the other. Each service has one target; see history-and-comparison.md for what is left out.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	errServiceNotFound = errors.New("service not found")
	errHostInUse       = errors.New("host settings conflict with another service")
)

type serviceOptions struct {
	Hosts       []string // empty: serves every host no other service claims
	TLS         bool
	TLSRedirect bool
}

type service struct {
	name   string
	cfg    atomic.Pointer[serviceOptions]
	target atomic.Pointer[target]
	// stopped holds the message shown while the service is stopped; nil while it runs.
	stopped atomic.Pointer[string]
}

// acquire returns the target for one request and counts the request as in flight on it. The
// count is taken before the target and stop state are confirmed, so a drain that starts after
// the swap never misses a request. The caller must call target.release.
func (s *service) acquire() (t *target, stopMessage *string) {
	for {
		t = s.target.Load()
		if t == nil {
			return nil, s.stopped.Load()
		}
		t.inflight.Add(1)
		if msg := s.stopped.Load(); msg != nil {
			t.release()
			return nil, msg
		}
		if s.target.Load() == t {
			return t, nil
		}
		t.release()
	}
}

// routeTable is immutable; the request path reads it without locking.
type routeTable struct {
	hosts          map[string]*service
	fallback       *service
	defaultTLSHost string
}

func (t *routeTable) lookup(hostport string) *service {
	host := hostport
	if strings.IndexByte(host, ':') > 0 {
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
	}
	if s, ok := t.hosts[host]; ok {
		return s
	}
	if lower := strings.ToLower(host); lower != host {
		if s, ok := t.hosts[lower]; ok {
			return s
		}
	}
	return t.fallback
}

type Router struct {
	statePath     string
	acmeCachePath string
	acmeDirectory string
	// certificateWanted is called with the TLS hosts of a deployed or restored service.
	certificateWanted func(hosts []string)

	mu       sync.Mutex // serialises changes to services and the state file
	services map[string]*service
	table    atomic.Pointer[routeTable]
}

func NewRouter(statePath, acmeCachePath, acmeDirectory string) *Router {
	r := &Router{
		statePath:     statePath,
		acmeCachePath: acmeCachePath,
		acmeDirectory: acmeDirectory,
		services:      map[string]*service{},
	}
	r.table.Store(&routeTable{hosts: map[string]*service{}})
	return r
}

type DeployArgs struct {
	Service       string
	Target        string
	Hosts         []string
	TLS           bool
	TLSRedirect   bool
	TargetOptions targetOptions
	DeployTimeout time.Duration
	DrainTimeout  time.Duration
}

func (r *Router) Deploy(ctx context.Context, a DeployArgs) error {
	opts := serviceOptions{Hosts: normalizeHosts(a.Hosts), TLS: a.TLS, TLSRedirect: a.TLSRedirect}
	if err := validateServiceOptions(opts); err != nil {
		return err
	}
	slog.Info("Deploying", "service", a.Service, "targets", []string{a.Target}, "hosts", opts.Hosts, "tls", opts.TLS)

	r.mu.Lock()
	conflict := r.conflict(a.Service, opts)
	r.mu.Unlock()
	if conflict != nil {
		return conflict
	}

	t, err := newTarget(a.Target, a.TargetOptions)
	if err != nil {
		return err
	}
	if err := t.waitHealthy(ctx, a.DeployTimeout); err != nil {
		t.dispose()
		return err
	}

	r.mu.Lock()
	if err := r.conflict(a.Service, opts); err != nil {
		r.mu.Unlock()
		t.dispose()
		return err
	}
	svc := r.services[a.Service]
	if svc == nil {
		svc = &service{name: a.Service}
		r.services[a.Service] = svc
	}
	svc.cfg.Store(&opts)
	replaced := svc.target.Swap(t)
	r.rebuildTable()
	r.saveState()
	r.mu.Unlock()

	if opts.TLS && r.certificateWanted != nil {
		r.certificateWanted(opts.Hosts)
	}
	if replaced != nil {
		replaced.drain(a.DrainTimeout)
		replaced.dispose()
	}
	slog.Info("Deployed", "service", a.Service, "targets", []string{a.Target}, "hosts", opts.Hosts, "tls", opts.TLS)
	return nil
}

func (r *Router) Remove(name string) error {
	r.mu.Lock()
	svc := r.services[name]
	if svc == nil {
		r.mu.Unlock()
		return errServiceNotFound
	}
	delete(r.services, name)
	r.rebuildTable()
	t := svc.target.Swap(nil)
	r.saveState()
	r.mu.Unlock()

	if t != nil {
		t.dispose()
	}
	slog.Info("Removed", "service", name)
	return nil
}

func (r *Router) Stop(name string, drainTimeout time.Duration, message string) error {
	r.mu.Lock()
	svc := r.services[name]
	if svc == nil {
		r.mu.Unlock()
		return errServiceNotFound
	}
	svc.stopped.Store(&message)
	r.saveState()
	r.mu.Unlock()
	slog.Info("Service stopped", "service", name)

	if t := svc.target.Load(); t != nil {
		t.drain(drainTimeout)
		t.draining.Store(false)
	}
	slog.Info("Service drained", "service", name)
	return nil
}

func (r *Router) Resume(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	svc := r.services[name]
	if svc == nil {
		return errServiceNotFound
	}
	svc.stopped.Store(nil)
	r.saveState()
	slog.Info("Service resumed", "service", name)
	return nil
}

// ServiceDescription is one row of `list`; the JSON shape matches kamal-proxy's.
type ServiceDescription struct {
	Hosts        []string `json:"hosts"`
	PathPrefixes []string `json:"path_prefixes"`
	TLS          bool     `json:"tls"`
	Targets      []string `json:"targets"`
	State        string   `json:"state"`
}

func (r *Router) List() map[string]ServiceDescription {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]ServiceDescription, len(r.services))
	for name, svc := range r.services {
		t := svc.target.Load()
		if t == nil {
			continue
		}
		hosts := slices.Clone(svc.cfg.Load().Hosts)
		if len(hosts) == 0 {
			hosts = []string{"*"}
		}
		state := "running"
		if svc.stopped.Load() != nil {
			state = "stopped"
		}
		out[name] = ServiceDescription{
			Hosts:        hosts,
			PathPrefixes: []string{"/"},
			TLS:          svc.cfg.Load().TLS,
			Targets:      []string{t.addr},
			State:        state,
		}
	}
	return out
}

// allowsCertificate reports whether host belongs to a service that asked for TLS.
func (r *Router) allowsCertificate(host string) bool {
	svc := r.table.Load().hosts[host]
	return svc != nil && svc.cfg.Load().TLS
}

// conflict reports a host that another service already serves. Callers hold r.mu.
func (r *Router) conflict(name string, opts serviceOptions) error {
	for otherName, other := range r.services {
		if otherName == name {
			continue
		}
		otherHosts := other.cfg.Load().Hosts
		if len(opts.Hosts) == 0 && len(otherHosts) == 0 {
			slog.Error("Host settings conflict with another service", "service", otherName)
			return errHostInUse
		}
		for _, h := range opts.Hosts {
			if slices.Contains(otherHosts, h) {
				slog.Error("Host settings conflict with another service", "service", otherName)
				return errHostInUse
			}
		}
	}
	return nil
}

// rebuildTable publishes the routing table for the current services. Callers hold r.mu.
func (r *Router) rebuildTable() {
	t := &routeTable{hosts: map[string]*service{}}
	names := make([]string, 0, len(r.services))
	for name := range r.services {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		svc := r.services[name]
		cfg := svc.cfg.Load()
		if len(cfg.Hosts) == 0 {
			t.fallback = svc
		}
		for _, h := range cfg.Hosts {
			t.hosts[h] = svc
		}
		if cfg.TLS && t.defaultTLSHost == "" && len(cfg.Hosts) > 0 {
			t.defaultTLSHost = cfg.Hosts[0]
		}
	}
	r.table.Store(t)
}

func normalizeHosts(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

func validateServiceOptions(o serviceOptions) error {
	for _, h := range o.Hosts {
		if strings.Contains(h, "*") {
			return fmt.Errorf("host %q: wildcard hosts are not supported by gamal-proxy", h)
		}
	}
	if o.TLS && len(o.Hosts) == 0 {
		return errors.New("host must be set when using TLS")
	}
	return nil
}
