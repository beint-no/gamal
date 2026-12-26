package engine

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/proxy"
	"github.com/beint-no/gamal/internal/remote"
	"github.com/beint-no/gamal/internal/shell"
)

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
				return e.Exec.Run(ctx, host, remote.Command{Script: docker.EnsureNetwork(e.Cfg)})
			}); err != nil {
				return err
			}
		}
		if len(proxyHosts) == 0 {
			return nil
		}
		if e.Opt.DryRun {
			if e.useRegistry() {
				if err := e.loginRemote(ctx); err != nil {
					return err
				}
			}
			return e.eachHost(ctx, proxyHosts, func(ctx context.Context, host string) error {
				return e.runScript(ctx, host, docker.ProxyStartOrRun(e.Cfg))
			})
		}
		return e.eachHost(ctx, proxyHosts, func(ctx context.Context, host string) error {
			img, running, onNetwork := parseProxyState(mustCaptureIgnore(e, ctx, host, docker.InspectProxyState(e.Cfg)))
			if img != "" && img != config.ProxyImage() {
				e.Info("%s runs %s; `gamal proxy reboot` replaces it with %s, refusing connections for about a second", host, img, config.ProxyImage())
			}
			// Fast path: the proxy is already running on the shared network.
			if running && onNetwork {
				return nil
			}
			if !onNetwork {
				if err := e.Exec.Run(ctx, host, remote.Command{Script: docker.EnsureNetwork(e.Cfg)}); err != nil {
					return err
				}
			}
			if img != "" {
				return e.run(ctx, host, docker.StartProxy())
			}
			if err := e.ensureProxyImage(ctx, host); err != nil {
				return err
			}
			return e.runScript(ctx, host, docker.ProxyRun(e.Cfg))
		})
	})
}

// ProxyImage builds the proxy image on the proxy hosts ahead of a boot or reboot.
func (e *Engine) ProxyImage(ctx context.Context) error {
	return e.eachHost(ctx, e.Cfg.ProxyHosts(), e.ensureProxyImage)
}

// ensureProxyImage builds this release's proxy image on host unless it is there. The image
// holds the running gamal binary and is not kept in a registry.
func (e *Engine) ensureProxyImage(ctx context.Context, host string) error {
	if e.Opt.DryRun {
		return nil
	}
	id, err := e.capture(ctx, host, docker.ProxyImageID())
	if err != nil {
		return err
	}
	if strings.TrimSpace(id) != "" {
		return nil
	}
	var buildContext bytes.Buffer
	if err := proxy.WriteImageContext(&buildContext); err != nil {
		return err
	}
	e.Hostf(hostLabel(e, host), "Building %s", config.ProxyImage())
	if err := e.Exec.Run(ctx, host, remote.Command{Argv: docker.ProxyBuildImage(), Stdin: &buildContext}); err != nil {
		return fmt.Errorf("build %s on %s: %w", config.ProxyImage(), host, err)
	}
	return nil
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
		hookEnv := map[string]string{"GAMAL_HOSTS": strings.Join(hosts, ",")}
		if err := e.hook(ctx, "pre-proxy-reboot", hookEnv); err != nil {
			return err
		}
		// Build on every host before stopping any proxy: a failed build must leave running proxies alone.
		if err := e.eachHost(ctx, hosts, e.ensureProxyImage); err != nil {
			return err
		}
		err := e.eachHost(ctx, hosts, func(ctx context.Context, host string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			_ = e.audit(ctx, host, "Rebooted proxy")
			if err := ctx.Err(); err != nil {
				return err
			}
			swapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
			defer cancel()
			_ = e.Exec.Run(swapCtx, host, remote.Command{Argv: docker.StopProxy(), IgnoreError: true})
			_ = e.Exec.Run(swapCtx, host, remote.Command{Argv: docker.RemoveProxy(), IgnoreError: true})
			return e.runScript(swapCtx, host, docker.ProxyRun(e.Cfg))
		})
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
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
