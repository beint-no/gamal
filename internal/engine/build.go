package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/remote"
)

func (e *Engine) Deliver(ctx context.Context) error {
	if err := e.Push(ctx); err != nil {
		return err
	}
	return e.Pull(ctx)
}

func (e *Engine) Push(ctx context.Context) error {
	if err := e.ensureDockerLocal(ctx); err != nil {
		return err
	}
	if e.useRegistry() {
		if e.Cfg.RegistryIsLoopbackNamed() {
			if err := e.Exec.Run(ctx, "", remote.Command{Argv: docker.SetupLocalRegistry(e.localRegistryPort()), Dir: e.Cfg.Root}); err != nil {
				return fmt.Errorf("setup local registry: %w", err)
			}
		} else if err := e.loginLocal(ctx); err != nil {
			return err
		}
	} else {
		e.Info("all hosts are local, skipping registry login")
	}
	if err := e.hook(ctx, "pre-build", nil); err != nil {
		return err
	}
	df := e.Cfg.Builder.Dockerfile
	if !filepath.IsAbs(df) {
		df = filepath.Join(e.Cfg.Root, df)
	}
	if _, err := os.Stat(df); err != nil {
		return fmt.Errorf("missing %s", e.Cfg.Builder.Dockerfile)
	}
	argv := docker.Build(e.Cfg, e.Opt.NoCache)
	e.Info("%s", strings.Join(argv, " "))
	env := append(os.Environ(),
		"DOCKER_BUILDKIT=1",
		"BUILDX_NO_DEFAULT_ATTESTATIONS=1",
	)
	for _, k := range e.Cfg.Builder.Secrets {
		v, err := e.Cfg.SecretValue(k)
		if err != nil {
			return err
		}
		env = append(env, k+"="+v)
	}
	cmd := remote.Command{Argv: argv, Dir: e.Cfg.Root, Env: env}
	if err := e.Exec.Stream(ctx, "", cmd, e.Opt.Out, e.Opt.Err); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	if e.Cfg.DockerDriver() && e.useRegistry() {
		for _, image := range []string{e.Cfg.AbsoluteImage(), e.Cfg.LatestImage()} {
			e.Info("%s", strings.Join(docker.Push(image), " "))
			if err := e.run(ctx, "", docker.Push(image)); err != nil {
				return fmt.Errorf("push %s: %w", image, err)
			}
		}
	} else if e.Cfg.DockerDriver() {
		e.Info("all hosts are local, skipping registry push")
	}
	e.builtLocally = true
	return nil
}

func (e *Engine) Pull(ctx context.Context) error {
	if !e.Cfg.RegistryIsLoopbackNamed() && !e.allHostsLocal() {
		if err := e.loginRemote(ctx); err != nil {
			return err
		}
	}
	return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
		if e.Exec.IsLocal(host) {
			if e.builtLocally {
				e.Info("image already on this host, skipping pull")
				return nil
			}
			if e.Opt.DryRun && !e.useRegistry() {
				e.Info("image already on this host, skipping pull")
				return nil
			}
			if !e.Opt.DryRun {
				if err := e.validateImage(ctx, host); err == nil {
					e.Info("image already on this host, skipping pull")
					return nil
				} else if !e.useRegistry() && isLoopbackRegistry(e.Cfg.Registry.Server) {
					return err
				}
			}
		}
		_ = e.audit(ctx, host, "Pulled image with version "+e.Cfg.Version)
		if err := e.run(ctx, host, docker.Pull(e.Cfg.AbsoluteImage())); err != nil {
			return fmt.Errorf("pull %s: %w", host, err)
		}
		return e.validateImage(ctx, host)
	})
}

func isLoopbackRegistry(server string) bool {
	return server == "localhost" ||
		strings.HasPrefix(server, "localhost:") ||
		server == "127.0.0.1" ||
		strings.HasPrefix(server, "127.0.0.1:") ||
		server == "[::1]" ||
		strings.HasPrefix(server, "[::1]:")
}

func (e *Engine) validateImage(ctx context.Context, host string) error {
	if e.Opt.DryRun {
		return nil
	}
	label, err := e.capture(ctx, host, docker.InspectImageLabel(e.Cfg.AbsoluteImage(), "service"))
	if err != nil {
		return fmt.Errorf("inspect image on %s: %w", hostLabel(e, host), err)
	}
	if strings.TrimSpace(label) != e.Cfg.Service {
		return fmt.Errorf("image %s is missing the 'service' label (got %q)", e.Cfg.AbsoluteImage(), label)
	}
	return nil
}

func (e *Engine) allHostsLocal() bool {
	for _, h := range e.Cfg.Hosts() {
		if !e.Exec.IsLocal(h) {
			return false
		}
	}
	return len(e.Cfg.Hosts()) > 0
}

// useRegistry is false when every target is this machine. The image is already
// in the local engine from `docker build`; pushing to 127.0.0.1:5000 only
// creates copies we prune later.
func (e *Engine) useRegistry() bool {
	return !e.allHostsLocal()
}

func (e *Engine) loginLocal(ctx context.Context) error {
	if e.Cfg.Registry.Username == "" {
		return nil
	}
	return e.Exec.Run(ctx, "", remote.Command{
		Argv:  docker.Login(e.Cfg.Registry.Server, e.Cfg.Registry.Username),
		Stdin: strings.NewReader(e.Cfg.Registry.Password + "\n"),
		Dir:   e.Cfg.Root,
	})
}

func (e *Engine) loginRemote(ctx context.Context) error {
	if e.Cfg.Registry.Username == "" {
		return nil
	}
	e.loginMu.Lock()
	defer e.loginMu.Unlock()
	if e.remoteLoggedIn {
		return nil
	}
	err := e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
		return e.Exec.Run(ctx, host, remote.Command{
			Argv:  docker.Login(e.Cfg.Registry.Server, e.Cfg.Registry.Username),
			Stdin: strings.NewReader(e.Cfg.Registry.Password + "\n"),
		})
	})
	if err == nil {
		e.remoteLoggedIn = true
	}
	return err
}

func (e *Engine) ensureDockerLocal(ctx context.Context) error {
	if e.Opt.DryRun {
		if _, err := e.capture(ctx, "", docker.DockerVersion()); err != nil {
			return fmt.Errorf("docker is not installed locally")
		}
	} else if _, err := exec.LookPath("docker"); err != nil {
		return fmt.Errorf("docker is not installed locally")
	}
	if !e.Cfg.DockerDriver() {
		if err := e.Exec.Run(ctx, "", remote.Command{Argv: docker.BuildxVersion(), Dir: e.Cfg.Root}); err != nil {
			return fmt.Errorf("docker buildx plugin is not installed locally")
		}
	}
	return nil
}

func (e *Engine) localRegistryPort() int {
	if i := strings.LastIndex(e.Cfg.Registry.Server, ":"); i >= 0 {
		if port, err := strconv.Atoi(e.Cfg.Registry.Server[i+1:]); err == nil && port > 0 {
			return port
		}
	}
	return 80
}

func (e *Engine) RegistryLogin(ctx context.Context, skipLocal, skipRemote bool) error {
	if e.Cfg.RegistryIsLoopbackNamed() {
		return fmt.Errorf("cannot use login with a local registry; use gamal registry setup")
	}
	if !skipLocal {
		if err := e.loginLocal(ctx); err != nil {
			return err
		}
	}
	if !skipRemote {
		return e.loginRemote(ctx)
	}
	return nil
}

func (e *Engine) RegistryLogout(ctx context.Context, skipLocal, skipRemote bool) error {
	if !skipLocal {
		_ = e.Exec.Run(ctx, "", remote.Command{Argv: docker.Logout(e.Cfg.Registry.Server)})
	}
	if !skipRemote {
		_ = e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
			return e.run(ctx, host, docker.Logout(e.Cfg.Registry.Server))
		})
	}
	return nil
}

func (e *Engine) RegistrySetup(ctx context.Context, skipLocal, skipRemote bool) error {
	if e.Cfg.RegistryIsLoopbackNamed() {
		return e.Exec.Run(ctx, "", remote.Command{Argv: docker.SetupLocalRegistry(e.localRegistryPort())})
	}
	return e.RegistryLogin(ctx, skipLocal, skipRemote)
}
