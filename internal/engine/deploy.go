package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/beint-no/gamal/internal/docker"
)

func (e *Engine) Deploy(ctx context.Context) error {
	return e.deploy(ctx, true)
}

func (e *Engine) Redeploy(ctx context.Context) error {
	return e.deploy(ctx, false)
}

func (e *Engine) deploy(ctx context.Context, full bool) error {
	e.PrintBanner()
	start := time.Now()
	if err := e.preConnect(ctx); err != nil {
		return err
	}
	if e.Opt.SkipPush {
		e.Step("Pull app image...")
		if err := e.Pull(ctx); err != nil {
			return err
		}
	} else {
		e.Step("Build app image...")
		if err := e.Deliver(ctx); err != nil {
			return err
		}
	}
	err := e.withLock(ctx, func() error {
		if err := e.hook(ctx, "pre-deploy", map[string]string{"GAMAL_HOSTS": strings.Join(e.Cfg.Hosts(), ",")}); err != nil {
			return err
		}
		if full {
			e.Step("Ensure gamal-proxy is running...")
			if err := e.ProxyBoot(ctx); err != nil {
				return err
			}
		}
		e.Step("Detect stale containers...")
		if err := e.StopStale(ctx); err != nil {
			return err
		}
		if err := e.AppBoot(ctx); err != nil {
			return err
		}
		if full {
			e.Step("Prune old containers and images...")
			return e.Prune(ctx)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := e.hook(ctx, "post-deploy", map[string]string{
		"GAMAL_RUNTIME": fmt.Sprintf("%d", int(time.Since(start).Seconds())),
	}); err != nil {
		return err
	}
	e.Finished()
	return nil
}

func (e *Engine) Rollback(ctx context.Context, version string) error {
	e.PrintBanner()
	old := e.Cfg.Version
	e.Cfg.Version = version
	defer func() { e.Cfg.Version = old }()

	return e.withLock(ctx, func() error {
		ok, err := e.containerAvailable(ctx, version)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("the app version %q is not available as a container (use 'gamal app containers' for available versions)", version)
		}
		if err := e.hook(ctx, "pre-deploy", nil); err != nil {
			return err
		}
		return e.AppBoot(ctx)
	})
}

func (e *Engine) Setup(ctx context.Context) error {
	e.PrintBanner()
	return e.withLock(ctx, func() error {
		e.Step("Ensure Docker is installed...")
		if err := e.Bootstrap(ctx); err != nil {
			return err
		}
		return e.Deploy(ctx)
	})
}

func (e *Engine) containerAvailable(ctx context.Context, version string) (bool, error) {
	for _, host := range e.Cfg.Hosts() {
		for _, role := range e.Cfg.RolesOn(host) {
			id, err := e.capture(ctx, host, docker.ContainerID(role.ContainerName(e.Cfg, version)))
			if err != nil {
				return false, err
			}
			if strings.TrimSpace(id) == "" {
				return false, nil
			}
		}
	}
	return true, nil
}

func (e *Engine) Details(ctx context.Context) error {
	if err := e.ProxyDetails(ctx); err != nil {
		return err
	}
	return e.AppDetails(ctx)
}

func (e *Engine) Audit(ctx context.Context) error {
	for _, host := range e.Cfg.Hosts() {
		out, err := e.capture(ctx, host, []string{"tail", "-n", "50", e.Cfg.AuditLog()})
		if err != nil {
			e.Hostf(host, "no audit log")
			continue
		}
		fmt.Fprintf(e.Opt.Out, "App Host: %s\n%s\n", host, out)
	}
	return nil
}

func (e *Engine) eachHost(ctx context.Context, hosts []string, fn func(ctx context.Context, host string) error) error {
	if len(hosts) == 0 {
		return nil
	}
	if len(hosts) == 1 {
		return fn(ctx, hosts[0])
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		sem      = make(chan struct{}, 16)
		errOnce  sync.Once
		firstErr error
	)
	for _, h := range hosts {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := fn(ctx, h); err != nil {
				errOnce.Do(func() {
					firstErr = err
					cancel()
				})
			}
		})
	}
	wg.Wait()
	return firstErr
}
