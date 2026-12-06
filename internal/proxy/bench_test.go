package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// BenchmarkForward measures the proxy's own work per request: a 6 kB page from a local app,
// with request and response buffering on, over kept-alive HTTP/1.1 connections.
func BenchmarkForward(b *testing.B) {
	page := bytes.Repeat([]byte("<p>lorem ipsum</p>\n"), 316)
	app := http.NewServeMux()
	app.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html;charset=UTF-8")
		w.Write(page)
	})
	backend := httptest.NewServer(app)
	defer backend.Close()
	dir, _ := os.MkdirTemp("/tmp", "gamal-proxy-bench")
	defer os.RemoveAll(dir)
	server := NewServer(Config{Bind: "127.0.0.1", ConfigDir: dir, SocketPath: filepath.Join(dir, "proxy.sock"), LogOutput: io.Discard})
	if err := server.Start(); err != nil {
		b.Fatal(err)
	}
	defer server.Stop()
	err := server.router.Deploy(context.Background(), DeployArgs{
		Service: "web", Target: backend.Listener.Addr().String(), Hosts: []string{"app.test"}, DeployTimeout: 5 * time.Second,
		TargetOptions: targetOptions{HealthCheckPath: "/", BufferRequests: true, BufferResponses: true, LogRequestHeaders: []string{"Cache-Control", "Last-Modified"}},
	})
	if err != nil {
		b.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 256}}
	url := fmt.Sprintf("http://127.0.0.1:%d/page", server.HTTPPort())
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			req, _ := http.NewRequest("GET", url, nil)
			req.Host = "app.test"
			resp, err := client.Do(req)
			if err != nil {
				b.Fatal(err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	})
}
