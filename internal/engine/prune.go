package engine

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/remote"
)

func (e *Engine) Prune(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		if e.Cfg.RetainContainers < 1 {
			return fmt.Errorf("retain must be at least 1")
		}
		return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
			if err := e.pruneContainersHost(ctx, host, e.Cfg.RetainContainers); err != nil {
				return err
			}
			return e.pruneImagesHost(ctx, host)
		})
	})
}

func (e *Engine) PruneContainers(ctx context.Context, retain int) error {
	if retain < 1 {
		return fmt.Errorf("retain must be at least 1")
	}
	return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
		return e.pruneContainersHost(ctx, host, retain)
	})
}

func (e *Engine) pruneContainersHost(ctx context.Context, host string, retain int) error {
	_ = e.audit(ctx, host, "Pruned containers")
	out, err := e.capture(ctx, host, docker.ListStoppedIDs(e.Cfg))
	if err != nil {
		return err
	}
	var ids []string
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && line != "dry-run" {
			ids = append(ids, line)
		}
	}
	if len(ids) <= retain {
		return nil
	}
	argv := append([]string{"docker", "rm"}, ids[retain:]...)
	_ = e.Exec.Run(ctx, host, remote.Command{Argv: argv, IgnoreError: true})
	return nil
}

func (e *Engine) PruneImages(ctx context.Context) error {
	return e.eachHost(ctx, e.Cfg.Hosts(), e.pruneImagesHost)
}

func (e *Engine) pruneImagesHost(ctx context.Context, host string) error {
	_ = e.audit(ctx, host, "Pruned images")
	_ = e.run(ctx, host, docker.PruneDanglingImages(e.Cfg.Service))
	used, err := e.capture(ctx, host, docker.ContainerImages(e.Cfg.Service))
	if err != nil {
		return err
	}
	keep := map[string]struct{}{
		e.Cfg.LatestImage():            {},
		e.Cfg.Repository() + ":<none>": {},
		"<none>:<none>":                {},
	}
	for img := range strings.SplitSeq(used, "\n") {
		img = strings.TrimSpace(img)
		if img == "" {
			continue
		}
		keep[img] = struct{}{}
		if trimmed, ok := strings.CutPrefix(img, "sha256:"); ok {
			keep[trimmed] = struct{}{}
			if len(trimmed) >= 12 {
				keep[trimmed[:12]] = struct{}{}
			}
		}
	}
	listed, err := e.capture(ctx, host, docker.ImageLS(e.Cfg.Service))
	if err != nil {
		return err
	}
	var stale []string
	for line := range strings.SplitSeq(listed, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		id, tag := fields[0], fields[1]
		if _, ok := keep[id]; ok {
			continue
		}
		if _, ok := keep[tag]; ok {
			continue
		}
		stale = append(stale, tag)
	}
	if len(stale) > 0 {
		argv := append([]string{"docker", "rmi"}, stale...)
		_ = e.Exec.Run(ctx, host, remote.Command{Argv: argv, IgnoreError: true})
	}
	return nil
}

func (e *Engine) Bootstrap(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
			if err := e.Exec.Run(ctx, host, remote.Command{Argv: docker.DockerVersion(), IgnoreError: false}); err == nil {
				return nil
			}
			e.Info("Missing Docker on %s. Installing…", host)
			script := `set -e
if [ "${EUID:-$(id -u)}" -eq 0 ] || sudo -nl usermod >/dev/null; then
  (curl -fsSL https://get.docker.com || wget -O - https://get.docker.com) | sh
  if [ "${EUID:-$(id -u)}" -ne 0 ] && ! id -nG "${USER:-$(id -un)}" | grep -qw docker; then
    sudo -n usermod -aG docker "${USER:-$(id -un)}"
  fi
else
  echo "cannot install docker without root" >&2
  exit 1
fi`
			return e.runScript(ctx, host, script)
		})
	})
}

func (e *Engine) ServerExec(ctx context.Context, cmd []string, interactive bool) error {
	if len(cmd) == 0 {
		return fmt.Errorf("no command provided")
	}
	script := strings.Join(cmd, " ")
	if interactive {
		return e.Exec.Interactive(ctx, e.Cfg.PrimaryHost(), remote.Command{Script: script})
	}
	for _, host := range e.Cfg.Hosts() {
		out, err := e.Exec.Capture(ctx, host, remote.Command{Script: script})
		if err != nil {
			return err
		}
		fmt.Fprintf(e.Opt.Out, "App Host: %s\n%s\n", host, out)
	}
	return nil
}

func (e *Engine) Remove(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		if err := e.AppRemove(ctx); err != nil {
			return err
		}
		hosts, err := e.proxyRemovalHosts(ctx)
		if err != nil {
			return err
		}
		return e.eachHost(ctx, hosts, func(ctx context.Context, host string) error {
			_ = e.Exec.Run(ctx, host, remote.Command{Argv: docker.StopProxy(), IgnoreError: true})
			_ = e.Exec.Run(ctx, host, remote.Command{Argv: docker.RemoveProxy(), IgnoreError: true})
			_ = e.run(ctx, host, []string{"docker", "container", "prune", "--force", "--filter", "label=org.opencontainers.image.title=kamal-proxy"})
			_ = e.run(ctx, host, []string{"docker", "image", "prune", "--all", "--force", "--filter", "label=org.opencontainers.image.title=kamal-proxy"})
			return nil
		})
	})
}

func (e *Engine) proxyRemovalHosts(ctx context.Context) ([]string, error) {
	var removable []string
	for _, host := range e.Cfg.ProxyHosts() {
		out, err := e.capture(ctx, host, docker.AppDirectoryCount(e.Cfg.AppsDirectory()))
		if err != nil {
			return nil, err
		}
		out = strings.TrimSpace(out)
		if out == "dry-run" {
			removable = append(removable, host)
			continue
		}
		count, err := strconv.Atoi(out)
		if err != nil {
			return nil, fmt.Errorf("count apps on %s: %w", host, err)
		}
		if count > 0 {
			e.Info("other applications remain on %s; keeping kamal-proxy", host)
			continue
		}
		removable = append(removable, host)
	}
	return removable, nil
}
