package proxy

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// durationsAsNanoseconds gives time.Duration a JSON form, a count of nanoseconds, which
// encoding/json/v2 leaves undefined.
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

// savedService is one service in the state file, from which a restarted proxy resumes routing.
type savedService struct {
	Service     string        `json:"service"`
	Hosts       []string      `json:"hosts"`
	TLS         bool          `json:"tls"`
	TLSRedirect bool          `json:"tls_redirect"`
	Target      string        `json:"target"`
	Options     targetOptions `json:"options"`
	// StopMessage is set while the service is stopped; it may be empty.
	StopMessage *string `json:"stop_message,omitzero"`
}

// restoreState loads the saved services. Saved targets are trusted to be healthy: after a
// restart the fastest way back to serving is to route at once.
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
	var saved []savedService
	if err := json.Unmarshal(data, &saved, durationsAsNanoseconds); err != nil {
		slog.Error("Failed to decode saved state", "path", r.statePath, "error", err)
		return
	}

	r.mu.Lock()
	var tlsHosts []string
	for _, s := range saved {
		opts := serviceOptions{Hosts: normalizeHosts(s.Hosts), TLS: s.TLS, TLSRedirect: s.TLSRedirect}
		err := validateServiceOptions(opts)
		if err == nil {
			err = r.conflict(s.Service, opts)
		}
		var t *target
		if err == nil {
			t, err = newTarget(s.Target, s.Options)
		}
		if err != nil {
			slog.Error("Skipping saved service", "service", s.Service, "error", err)
			continue
		}
		svc := &service{name: s.Service}
		svc.cfg.Store(&opts)
		svc.target.Store(t)
		svc.stopped.Store(s.StopMessage)
		r.services[s.Service] = svc
		if opts.TLS {
			tlsHosts = append(tlsHosts, opts.Hosts...)
		}
	}
	r.rebuildTable()
	restored := len(r.services)
	r.mu.Unlock()
	if len(tlsHosts) > 0 && r.certificateWanted != nil {
		r.certificateWanted(tlsHosts)
	}
	slog.Info("Restored saved state", "path", r.statePath, "services", restored)
}

// saveState writes the state file, replacing it atomically. The new file reaches the disk before
// it takes the name, so a power loss leaves one whole version. Callers hold r.mu.
func (r *Router) saveState() {
	saved := make([]savedService, 0, len(r.services))
	for _, svc := range r.services {
		t := svc.target.Load()
		if t == nil {
			continue
		}
		cfg := svc.cfg.Load()
		saved = append(saved, savedService{
			Service:     svc.name,
			Hosts:       cfg.Hosts,
			TLS:         cfg.TLS,
			TLSRedirect: cfg.TLSRedirect,
			Target:      t.addr,
			Options:     t.opts,
			StopMessage: svc.stopped.Load(),
		})
	}
	slices.SortFunc(saved, func(a, b savedService) int { return strings.Compare(a.Service, b.Service) })

	data, err := json.Marshal(saved, durationsAsNanoseconds, jsontext.WithIndent("  "))
	if err == nil {
		tmp := r.statePath + ".tmp"
		if err = os.MkdirAll(filepath.Dir(r.statePath), 0o700); err == nil {
			if err = writeSynced(tmp, append(data, '\n')); err == nil {
				err = os.Rename(tmp, r.statePath)
			}
		}
	}
	if err != nil {
		slog.Error("Unable to save state", "error", err, "path", r.statePath)
	}
}

func writeSynced(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}
