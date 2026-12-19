package proxy

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The command line talks to the running server over a Unix socket: one POST per command, with
// JSON arguments. A failed command answers with its error message as the body.

type serviceArgs struct {
	Service      string
	DrainTimeout time.Duration
	Message      string
}

func controlSocket(dataDir string) string { return filepath.Join(dataDir, "control.sock") }

func (s *Server) startControl() error {
	_ = os.Remove(s.cfg.socketPath())
	listener, err := net.Listen("unix", s.cfg.socketPath())
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /deploy", func(w http.ResponseWriter, r *http.Request) {
		var args DeployArgs
		if !decodeArgs(w, r, &args) {
			return
		}
		reply(w, s.router.Deploy(r.Context(), args))
	})
	command := func(run func(serviceArgs) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var args serviceArgs
			if !decodeArgs(w, r, &args) {
				return
			}
			reply(w, run(args))
		}
	}
	mux.HandleFunc("POST /remove", command(func(a serviceArgs) error { return s.router.Remove(a.Service) }))
	mux.HandleFunc("POST /resume", command(func(a serviceArgs) error { return s.router.Resume(a.Service) }))
	mux.HandleFunc("POST /stop", command(func(a serviceArgs) error {
		return s.router.Stop(a.Service, a.DrainTimeout, a.Message)
	}))
	mux.HandleFunc("POST /list", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, s.router.List())
	})

	s.controlServer = &http.Server{Handler: mux}
	go s.controlServer.Serve(listener)
	return nil
}

func decodeArgs(w http.ResponseWriter, r *http.Request, args any) bool {
	if err := json.UnmarshalRead(r.Body, args, durationsAsNanoseconds); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	}
}

// call sends one command to the server behind socketPath and returns its response body.
func call(socketPath, command string, args any) ([]byte, error) {
	body, err := json.Marshal(args, durationsAsNanoseconds)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}}
	defer client.CloseIdleConnections()
	resp, err := client.Post("http://gamal-proxy/"+command, "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("gamal-proxy is not reachable: %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(strings.TrimSpace(string(out)))
	}
	return out, nil
}
