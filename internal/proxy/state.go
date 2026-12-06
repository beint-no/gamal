package proxy

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// The state file has kamal-proxy's format, written in full, so that gamal-proxy starts from the
// state kamal-proxy left behind and kamal-proxy can start from ours.

// durationsAsNanoseconds writes a time.Duration as kamal-proxy's encoding/json did: a count of
// nanoseconds. encoding/json/v2 gives durations no representation of their own.
var durationsAsNanoseconds = json.JoinOptions(
	json.WithMarshalers(json.MarshalToFunc(func(enc *jsontext.Encoder, d time.Duration) error {
		return enc.WriteToken(jsontext.Int(int64(d)))
	})),
	json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, d *time.Duration) error {
		var n int64
		if err := json.UnmarshalDecode(dec, &n); err != nil {
			return err
		}
		*d = time.Duration(n)
		return nil
	})),
)

type stateService struct {
	Name              string             `json:"name"`
	Options           stateOptions       `json:"options"`
	TargetOptions     stateTargetOptions `json:"target_options"`
	ActiveTargets     []string           `json:"active_targets"`
	ActiveReaders     []string           `json:"active_readers"`
	RolloutTargets    []string           `json:"rollout_targets"`
	RolloutReaders    []string           `json:"rollout_readers"`
	PauseController   statePause         `json:"pause_controller"`
	RolloutController jsontext.Value     `json:"rollout_controller"`
}

type stateOptions struct {
	Hosts                       []string      `json:"hosts"`
	PathPrefixes                []string      `json:"path_prefixes"`
	TLSEnabled                  bool          `json:"tls_enabled"`
	TLSCertificatePath          string        `json:"tls_certificate_path"`
	TLSPrivateKeyPath           string        `json:"tls_private_key_path"`
	TLSOnDemandURL              string        `json:"tls_on_demand_url"`
	TLSRedirect                 bool          `json:"tls_redirect"`
	CanonicalHost               string        `json:"canonical_host"`
	ACMEDirectory               string        `json:"acme_directory"`
	ACMECachePath               string        `json:"acme_cache_path"`
	ErrorPagePath               string        `json:"error_page_path"`
	StripPrefix                 bool          `json:"strip_prefix"`
	WriterAffinityTimeout       time.Duration `json:"writer_affinity_timeout"`
	ReadTargetsAcceptWebsockets bool          `json:"read_targets_accept_websockets"`
	ExcludeMetricsPaths         []string      `json:"exclude_metrics_paths"`
	ClientIPHeader              string        `json:"client_ip_header"`
}

type stateTargetOptions struct {
	HealthCheckConfig   stateHealthCheck `json:"health_check_config"`
	ResponseTimeout     time.Duration    `json:"response_timeout"`
	BufferRequests      bool             `json:"buffer_requests"`
	BufferResponses     bool             `json:"buffer_responses"`
	MaxMemoryBufferSize int64            `json:"max_memory_buffer_size"`
	MaxRequestBodySize  int64            `json:"max_request_body_size"`
	MaxResponseBodySize int64            `json:"max_response_body_size"`
	LogRequestHeaders   []string         `json:"log_request_headers"`
	LogResponseHeaders  []string         `json:"log_response_headers"`
	ForwardHeaders      bool             `json:"forward_headers"`
	ScopeCookiePaths    bool             `json:"scope_cookie_paths"`
}

type stateHealthCheck struct {
	Path     string        `json:"path"`
	Port     int           `json:"port"`
	Interval time.Duration `json:"interval"`
	Timeout  time.Duration `json:"timeout"`
	Host     string        `json:"host"`
}

type statePause struct {
	State       int           `json:"state"`
	StopMessage string        `json:"stop_message"`
	FailAfter   time.Duration `json:"fail_after"`
}

const (
	pauseStateRunning = 0
	pauseStateStopped = 2
)

// unsupported names the first kamal-proxy feature in a saved service that gamal-proxy lacks.
func (s stateService) unsupported() string {
	o := s.Options
	switch {
	case len(s.ActiveTargets) != 1:
		return "anything but one target"
	case len(s.ActiveReaders) > 0:
		return "read targets"
	case len(s.RolloutTargets) > 0 || len(s.RolloutReaders) > 0:
		return "rollouts"
	case len(o.PathPrefixes) > 1 || (len(o.PathPrefixes) == 1 && o.PathPrefixes[0] != "/"):
		return "path prefixes"
	case o.TLSCertificatePath != "" || o.TLSPrivateKeyPath != "":
		return "custom TLS certificates"
	case o.TLSOnDemandURL != "":
		return "on-demand TLS"
	case o.CanonicalHost != "":
		return "a canonical host"
	case o.ErrorPagePath != "":
		return "custom error pages"
	case s.TargetOptions.HealthCheckConfig.Port != 0 || s.TargetOptions.HealthCheckConfig.Host != "":
		return "a health check port or host"
	}
	return ""
}

// restoreState loads the saved services. Like kamal-proxy, it trusts saved targets to be healthy.
func (r *Router) restoreState() {
	data, err := os.ReadFile(r.statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			slog.Info("No previous state to restore", "path", r.statePath)
		} else {
			slog.Error("Failed to restore saved state", "path", r.statePath, "error", err)
		}
		return
	}
	var saved []stateService
	if err := json.Unmarshal(data, &saved, durationsAsNanoseconds); err != nil {
		slog.Error("Failed to decode saved state", "path", r.statePath, "error", err)
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range saved {
		if reason := s.unsupported(); reason != "" {
			slog.Error("Skipping saved service: gamal-proxy does not support "+reason, "service", s.Name)
			continue
		}
		opts := serviceOptions{
			Hosts:       normalizeHosts(s.Options.Hosts),
			TLS:         s.Options.TLSEnabled,
			TLSRedirect: s.Options.TLSRedirect,
		}
		if err := validateServiceOptions(opts); err != nil {
			slog.Error("Skipping saved service", "service", s.Name, "error", err)
			continue
		}
		if err := r.conflict(s.Name, opts); err != nil {
			continue
		}
		to := s.TargetOptions
		t, err := newTarget(s.ActiveTargets[0], targetOptions{
			HealthCheckPath:     to.HealthCheckConfig.Path,
			HealthCheckInterval: to.HealthCheckConfig.Interval,
			HealthCheckTimeout:  to.HealthCheckConfig.Timeout,
			ResponseTimeout:     to.ResponseTimeout,
			BufferRequests:      to.BufferRequests,
			BufferResponses:     to.BufferResponses,
			MaxMemoryBufferSize: to.MaxMemoryBufferSize,
			MaxRequestBodySize:  to.MaxRequestBodySize,
			MaxResponseBodySize: to.MaxResponseBodySize,
			LogRequestHeaders:   slices.Clone(to.LogRequestHeaders),
			LogResponseHeaders:  slices.Clone(to.LogResponseHeaders),
			ForwardHeaders:      to.ForwardHeaders,
		})
		if err != nil {
			slog.Error("Skipping saved service", "service", s.Name, "error", err)
			continue
		}
		svc := &service{name: s.Name}
		svc.cfg.Store(&opts)
		svc.target.Store(t)
		if s.PauseController.State == pauseStateStopped {
			svc.stopped.Store(&s.PauseController.StopMessage)
		}
		r.services[s.Name] = svc
		if opts.TLS && r.certificateWanted != nil {
			r.certificateWanted(opts.Hosts)
		}
	}
	r.rebuildTable()
	slog.Info("Restored saved state", "path", r.statePath, "services", len(r.services))
}

// saveState writes the state file, replacing it atomically. Callers hold r.mu.
func (r *Router) saveState() {
	saved := make([]stateService, 0, len(r.services))
	for _, svc := range r.services {
		t := svc.target.Load()
		if t == nil {
			continue
		}
		cfg := svc.cfg.Load()
		hosts := cfg.Hosts
		if len(hosts) == 0 {
			hosts = []string{""}
		}
		pause := statePause{State: pauseStateRunning}
		if msg := svc.stopped.Load(); msg != nil {
			pause = statePause{State: pauseStateStopped, StopMessage: *msg}
		}
		saved = append(saved, stateService{
			Name: svc.name,
			Options: stateOptions{
				Hosts:                 hosts,
				PathPrefixes:          []string{"/"},
				TLSEnabled:            cfg.TLS,
				TLSRedirect:           cfg.TLSRedirect,
				ACMEDirectory:         r.acmeDirectory,
				ACMECachePath:         r.acmeCachePath,
				StripPrefix:           true,
				WriterAffinityTimeout: time.Second,
			},
			TargetOptions: stateTargetOptions{
				HealthCheckConfig: stateHealthCheck{
					Path:     t.opts.HealthCheckPath,
					Interval: t.opts.HealthCheckInterval,
					Timeout:  t.opts.HealthCheckTimeout,
				},
				ResponseTimeout:     t.opts.ResponseTimeout,
				BufferRequests:      t.opts.BufferRequests,
				BufferResponses:     t.opts.BufferResponses,
				MaxMemoryBufferSize: t.opts.MaxMemoryBufferSize,
				MaxRequestBodySize:  t.opts.MaxRequestBodySize,
				MaxResponseBodySize: t.opts.MaxResponseBodySize,
				LogRequestHeaders:   t.opts.LogRequestHeaders,
				LogResponseHeaders:  t.opts.LogResponseHeaders,
				ForwardHeaders:      t.opts.ForwardHeaders,
			},
			ActiveTargets:     []string{t.addr},
			ActiveReaders:     []string{},
			PauseController:   pause,
			RolloutController: jsontext.Value("null"),
		})
	}
	slices.SortFunc(saved, func(a, b stateService) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})

	data, err := json.Marshal(saved, durationsAsNanoseconds, json.FormatNilSliceAsNull(true))
	if err == nil {
		tmp := r.statePath + ".tmp"
		if err = os.MkdirAll(filepath.Dir(r.statePath), 0o700); err == nil {
			if err = os.WriteFile(tmp, append(data, '\n'), 0o644); err == nil {
				err = os.Rename(tmp, r.statePath)
			}
		}
	}
	if err != nil {
		slog.Error("Unable to save state", "error", err, "path", r.statePath)
	}
}
