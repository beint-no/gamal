package engine

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/remote"
	"github.com/beint-no/gamal/internal/shell"
)

const ensureNetworkScript = "docker network inspect kamal >/dev/null 2>&1 || docker network create kamal"

func (e *Engine) ProxyBoot(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		proxyHosts := e.Cfg.ProxyHosts()
		var nonProxyHosts []string
		for _, host := range e.Cfg.Hosts() {
			if e.Opt.DryRun || !slices.Contains(proxyHosts, host) {
				nonProxyHosts = append(nonProxyHosts, host)
			}
		}
		if len(nonProxyHosts) > 0 {
			if err := e.eachHost(ctx, nonProxyHosts, func(ctx context.Context, host string) error {
				return e.Exec.Run(ctx, host, remote.Command{Script: ensureNetworkScript})
			}); err != nil {
				return err
			}
		}
		if len(proxyHosts) == 0 {
			return nil
		}
		if e.Opt.DryRun {
			if !e.Cfg.RegistryIsLoopbackNamed() && !e.allHostsLocal() {
				if err := e.loginRemote(ctx); err != nil {
					return err
				}
			}
			return e.eachHost(ctx, proxyHosts, func(ctx context.Context, host string) error {
				if err := e.run(ctx, host, docker.Mkdir(e.Cfg.ProxyAppsDir())); err != nil {
					return err
				}
				return e.runScript(ctx, host, docker.ProxyStartOrRun(e.Cfg))
			})
		}
		return e.eachHost(ctx, proxyHosts, func(ctx context.Context, host string) error {
			img, running, onNetwork := parseProxyState(mustCaptureIgnore(e, ctx, host, docker.InspectProxyState()))
			if img != "" {
				ver := img
				if i := strings.LastIndex(img, ":"); i >= 0 {
					ver = img[i+1:]
				}
				if !isGamalProxyImage(img) && config.CompareVersions(ver, config.ProxyMinVersion) < 0 {
					return fmt.Errorf("kamal-proxy version %s is too old, run `gamal proxy reboot` to update to at least %s", ver, config.ProxyMinVersion)
				}
				// Fast path: kamal-proxy is already running on the kamal network.
				if running && onNetwork {
					return nil
				}
			}
			if !onNetwork {
				if err := e.Exec.Run(ctx, host, remote.Command{Script: ensureNetworkScript}); err != nil {
					return err
				}
			}
			if err := e.run(ctx, host, docker.Mkdir(e.Cfg.ProxyAppsDir())); err != nil {
				return err
			}
			if img != "" {
				return e.run(ctx, host, docker.StartProxy())
			}
			if !e.Cfg.RegistryIsLoopbackNamed() && !e.Exec.IsLocal(host) {
				if err := e.loginRemote(ctx); err != nil {
					return err
				}
			}
			return e.runScript(ctx, host, docker.ProxyRunFromFiles(e.Cfg))
		})
	})
}

// isGamalProxyImage reports whether the proxy container runs gamal-proxy, which is versioned
// with gamal rather than with kamal-proxy.
func isGamalProxyImage(image string) bool {
	repo := image
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	return path.Base(repo) == "gamal-proxy"
}

func mustCaptureIgnore(e *Engine, ctx context.Context, host string, argv []string) string {
	out, _ := e.captureIgnore(ctx, host, argv)
	return out
}

func parseProxyState(raw string) (image string, running, onNetwork bool) {
	parts := strings.Split(strings.TrimRight(raw, "\r\n"), "\t")
	if len(parts) == 0 {
		return "", false, false
	}
	image = strings.TrimSpace(parts[0])
	if len(parts) >= 2 {
		running = strings.TrimSpace(parts[1]) == "true"
	}
	if len(parts) >= 3 {
		onNetwork = strings.TrimSpace(parts[2]) == "1"
	}
	return image, running, onNetwork
}

func (e *Engine) ProxyReboot(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		hosts := e.Cfg.ProxyHosts()
		if len(hosts) == 0 {
			return nil
		}
		hookEnv := map[string]string{"KAMAL_HOSTS": strings.Join(hosts, ",")}
		if err := e.hook(ctx, "pre-proxy-reboot", hookEnv); err != nil {
			return err
		}
		err := e.eachHost(ctx, hosts, func(ctx context.Context, host string) error {
			if err := e.runScript(ctx, host, docker.ProxyEnsureImage(e.Cfg)); err != nil {
				return fmt.Errorf("proxy image is not available on %s, so the running proxy was left alone: %w", host, err)
			}
			_ = e.audit(ctx, host, "Rebooted proxy")
			_ = e.Exec.Run(ctx, host, remote.Command{Argv: docker.StopProxy(), IgnoreError: true})
			_ = e.Exec.Run(ctx, host, remote.Command{Argv: docker.RemoveProxy(), IgnoreError: true})
			_ = e.run(ctx, host, []string{"docker", "container", "prune", "--force", "--filter", "label=org.opencontainers.image.title=kamal-proxy"})
			if err := e.run(ctx, host, docker.Mkdir(e.Cfg.ProxyAppsDir())); err != nil {
				return err
			}
			return e.runScript(ctx, host, docker.ProxyRunFromFiles(e.Cfg))
		})
		if err != nil {
			return err
		}
		return e.hook(ctx, "post-proxy-reboot", hookEnv)
	})
}

func (e *Engine) ProxyStart(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		return e.eachHost(ctx, e.Cfg.ProxyHosts(), func(ctx context.Context, host string) error {
			return e.run(ctx, host, docker.StartProxy())
		})
	})
}

func (e *Engine) ProxyStop(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		return e.eachHost(ctx, e.Cfg.ProxyHosts(), func(ctx context.Context, host string) error {
			return e.Exec.Run(ctx, host, remote.Command{Argv: docker.StopProxy(), IgnoreError: true})
		})
	})
}

func (e *Engine) ProxyRestart(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		if err := e.ProxyStop(ctx); err != nil {
			return err
		}
		return e.ProxyStart(ctx)
	})
}

func (e *Engine) ProxyDetails(ctx context.Context) error {
	for _, host := range e.Cfg.ProxyHosts() {
		out, err := e.capture(ctx, host, docker.ProxyInfo())
		if err != nil {
			return err
		}
		fmt.Fprintf(e.Opt.Out, "Proxy Host: %s\n%s\n", host, out)
	}
	return nil
}

func (e *Engine) ProxyLogs(ctx context.Context, since string, lines int, grep string, follow, timestamps bool) error {
	hosts := e.Cfg.ProxyHosts()
	if len(hosts) == 0 {
		return fmt.Errorf("proxy is disabled")
	}
	host := hosts[0]
	argv := docker.ProxyLogs(timestamps, since, lines, follow)
	if grep != "" {
		script := shell.Join(argv) + " 2>&1 | grep " + shell.Quote(grep)
		return e.Exec.Stream(ctx, host, remote.Command{Script: script}, e.Opt.Out, e.Opt.Err)
	}
	return e.Exec.Stream(ctx, host, remote.Command{Argv: argv}, e.Opt.Out, e.Opt.Err)
}
