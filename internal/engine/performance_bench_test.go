package engine

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/remote"
)

// Docker is stubbed to measure command counts without mutating a Docker host.
// Wall times for these benchmarks exclude Docker/SSH latency. AuditRecords
// runs the real Git identity lookup but discards the remote log write.
type benchmarkExecutor struct {
	remote.Executor
	commands int
	retained int
}

func (e *benchmarkExecutor) Run(context.Context, string, remote.Command) error {
	e.commands++
	return nil
}

func (e *benchmarkExecutor) Append(context.Context, string, string, string) error {
	return nil
}

func (e *benchmarkExecutor) IsLocal(string) bool { return true }

func (e *benchmarkExecutor) Capture(_ context.Context, _ string, cmd remote.Command) (string, error) {
	e.commands++
	joined := strings.Join(cmd.Argv, " ")
	switch {
	case strings.Contains(joined, ".State.Health"):
		return "healthy", nil
	case strings.Contains(joined, config.ProxyContainerName):
		return "basecamp/kamal-proxy:" + config.ProxyDefaultVersion + "\ttrue\t1", nil
	case strings.Contains(joined, "--quiet"):
		return "container-id", nil
	case strings.Contains(joined, "status=running"):
		return "app-web-v2", nil
	default:
		var out strings.Builder
		out.WriteString("app-web-v2\trunning\n")
		for i := range e.retained {
			fmt.Fprintf(&out, "app-web-old%d\texited\n", i)
		}
		return out.String(), nil
	}
}

func benchmarkEngine(ex *benchmarkExecutor) *Engine {
	return &Engine{
		Cfg: &config.Config{
			Service: "app", Version: "v2", RunDirectory: ".kamal", PrimaryRole: "web",
			DeployTimeout: time.Second,
			Roles:         []config.Role{{Name: "web", Hosts: []string{"local"}}},
		},
		Exec: ex,
		Opt:  Options{Out: io.Discard, Err: io.Discard, Quiet: true},
	}
}

func BenchmarkStaleContainers(b *testing.B) {
	for _, retained := range []int{0, 1, 5, 100} {
		b.Run(fmt.Sprintf("retained=%d", retained), func(b *testing.B) {
			ex := &benchmarkExecutor{retained: retained}
			e := benchmarkEngine(ex)
			b.ReportAllocs()
			for b.Loop() {
				if err := e.StopStale(context.Background()); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(ex.commands)/float64(b.N), "docker-calls/op")
		})
	}
}

func BenchmarkWorkerReady(b *testing.B) {
	ex := &benchmarkExecutor{}
	e := benchmarkEngine(ex)
	b.ReportAllocs()
	for b.Loop() {
		if err := e.waitHealthy(context.Background(), "local", e.Cfg.Roles[0]); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(ex.commands)/float64(b.N), "docker-calls/op")
}

func BenchmarkAuditRecords(b *testing.B) {
	dir := b.TempDir()
	ex := &benchmarkExecutor{}
	b.ReportAllocs()
	for b.Loop() {
		e := benchmarkEngine(ex)
		e.Cfg.Root = dir
		for _, message := range []string{"Booted app", "Tagged image", "Pruned containers", "Pruned images"} {
			if err := e.audit(context.Background(), "local", message); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkProxyBootFastPath(b *testing.B) {
	ex := &benchmarkExecutor{}
	e := benchmarkEngine(ex)
	e.Cfg.Roles[0].Proxy = &config.Proxy{Enabled: true}
	e.holding = true
	b.ReportAllocs()
	for b.Loop() {
		if err := e.ProxyBoot(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(ex.commands)/float64(b.N), "docker-calls/op")
}
