package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/beint-no/gamal/internal/engine"
)

func (f *flags) cmdApp() *command {
	var stopStale bool
	var interactive, reuse, detach bool
	var envPairs []string
	var since, grep, containerID string
	var lines int
	var follow, skipTS bool
	var drain int
	var message string

	return &command{
		use:   "app",
		short: "Manage application",
		subcmds: []*command{
			{use: "boot", short: "Boot app on servers", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppBoot(ctx) })},
			{use: "start", short: "Start existing app container", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppStart(ctx) })},
			{use: "stop", short: "Stop app container", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppStop(ctx) })},
			{use: "details", short: "Show app containers", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppDetails(ctx) })},
			{use: "containers", short: "Show app containers on servers", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppContainers(ctx) })},
			{use: "images", short: "Show app images on servers", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppImages(ctx) })},
			{use: "version", short: "Show running app version", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppVersion(ctx) })},
			{use: "live", short: "Set the app to live mode", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppLive(ctx) })},
			{use: "remove", short: "Remove app containers and images", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.AppRemove(ctx) })},
			{
				use:   "stale_containers",
				short: "Detect (and optionally stop) stale app containers",
				flags: []flagDef{
					boolFlag(&stopStale, "stop", "s", "Stop the stale containers found"),
				},
				run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.Stale(ctx, stopStale) }),
			},
			{
				use:            "exec [cmd...]",
				short:          "Execute a command in the app container",
				minArgs:        1,
				maxArgs:        -1,
				stopFlagsAtArg: true,
				flags: []flagDef{
					boolFlag(&interactive, "interactive", "i", "Interactive shell"),
					boolFlag(&reuse, "reuse", "", "Reuse currently running container"),
					boolFlag(&detach, "detach", "", "Detached container"),
					stringSliceFlag(&envPairs, "env", "e", "Set environment variables KEY=value"),
				},
				run: f.runArgs(func(ctx context.Context, e *engine.Engine, args []string) error {
					env := make(map[string]string, len(envPairs))
					for _, p := range envPairs {
						if k, v, ok := strings.Cut(p, "="); ok {
							env[k] = v
						}
					}
					return e.AppExec(ctx, args, interactive, reuse, detach, env)
				}),
			},
			{
				use:   "logs",
				short: "Show log lines from the app",
				flags: []flagDef{
					stringFlag(&since, "since", "s", "", "Show lines since timestamp or relative (42m)"),
					intFlag(&lines, "lines", "n", 0, "Number of lines"),
					stringFlag(&grep, "grep", "g", "", "Filter lines with grep"),
					boolFlag(&follow, "follow", "f", "Follow logs"),
					boolFlag(&skipTS, "skip-timestamps", "T", "Skip timestamps"),
					stringFlag(&containerID, "container-id", "", "", "Docker container ID"),
				},
				run: f.run(func(ctx context.Context, e *engine.Engine) error {
					return e.AppLogs(ctx, since, defaultLogLines(lines, since, grep, follow), grep, containerID, follow, !skipTS)
				}),
			},
			{
				use:   "maintenance",
				short: "Set the app to maintenance mode",
				flags: []flagDef{
					intFlag(&drain, "drain-timeout", "", 0, "How long to allow in-flight requests"),
					stringFlag(&message, "message", "", "", "Message to display while stopped"),
				},
				run: f.run(func(ctx context.Context, e *engine.Engine) error {
					return e.AppMaintenance(ctx, time.Duration(drain)*time.Second, message)
				}),
			},
		},
	}
}

func (f *flags) cmdBuild() *command {
	return &command{
		use:   "build",
		short: "Build application image",
		subcmds: []*command{
			{use: "deliver", short: "Build, push, and pull", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.Deliver(ctx) })},
			{
				use:   "push",
				short: "Build and push app image",
				flags: []flagDef{
					boolFlag(&f.NoCache, "no-cache", "", "Build without Docker cache"),
				},
				run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.Push(ctx) }),
			},
			{use: "pull", short: "Pull app image onto servers", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.Pull(ctx) })},
			{use: "details", short: "Show local buildx builders", run: f.run(func(ctx context.Context, e *engine.Engine) error {
				return e.ServerExec(ctx, []string{"docker", "buildx", "ls"}, false)
			})},
		},
	}
}

func (f *flags) cmdLock() *command {
	var message string
	return &command{
		use:   "lock",
		short: "Manage the deploy lock",
		subcmds: []*command{
			{
				use:   "status",
				short: "Report lock status",
				run: f.run(func(ctx context.Context, e *engine.Engine) error {
					s, err := e.LockStatus(ctx)
					if err != nil {
						return err
					}
					fmt.Fprintln(f.Out, s)
					return nil
				}),
			},
			{
				use:   "acquire",
				short: "Acquire the deploy lock",
				flags: []flagDef{
					stringFlag(&message, "message", "m", "", "A lock message"),
				},
				run: f.run(func(ctx context.Context, e *engine.Engine) error {
					if message == "" {
						return fmt.Errorf("--message is required")
					}
					if err := e.LockAcquire(ctx, message); err != nil {
						return err
					}
					fmt.Fprintln(f.Out, "Acquired the deploy lock")
					return nil
				}),
			},
			{
				use:   "release",
				short: "Release the deploy lock",
				run: f.run(func(ctx context.Context, e *engine.Engine) error {
					if err := e.LockRelease(ctx); err != nil {
						return err
					}
					fmt.Fprintln(f.Out, "Released the deploy lock")
					return nil
				}),
			},
		},
	}
}

func (f *flags) cmdProxy() *command {
	var since, grep string
	var lines int
	var follow, skipTS bool
	return &command{
		use:   "proxy",
		short: "Manage gamal-proxy",
		subcmds: []*command{
			{use: "boot", short: "Boot proxy on servers", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.ProxyBoot(ctx) })},
			{use: "image", short: "Build the proxy image on servers ahead of a boot or reboot", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.ProxyImage(ctx) })},
			{use: "reboot", short: "Replace the proxy container on servers with this release's", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.ProxyReboot(ctx) })},
			{use: "start", short: "Start existing proxy container", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.ProxyStart(ctx) })},
			{use: "stop", short: "Stop existing proxy container", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.ProxyStop(ctx) })},
			{use: "restart", short: "Restart proxy", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.ProxyRestart(ctx) })},
			{use: "details", short: "Show proxy container", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.ProxyDetails(ctx) })},
			{
				use:   "logs",
				short: "Show proxy logs",
				flags: []flagDef{
					stringFlag(&since, "since", "s", "", "Since timestamp or relative"),
					intFlag(&lines, "lines", "n", 0, "Number of lines"),
					stringFlag(&grep, "grep", "g", "", "Filter lines"),
					boolFlag(&follow, "follow", "f", "Follow logs"),
					boolFlag(&skipTS, "skip-timestamps", "T", "Skip timestamps"),
				},
				run: f.run(func(ctx context.Context, e *engine.Engine) error {
					return e.ProxyLogs(ctx, since, defaultLogLines(lines, since, grep, follow), grep, follow, !skipTS)
				}),
			},
		},
	}
}

func (f *flags) cmdPrune() *command {
	var retain int
	return &command{
		use:   "prune",
		short: "Prune old application images and containers",
		subcmds: []*command{
			{use: "all", short: "Prune unused images and stopped containers", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.Prune(ctx) })},
			{use: "images", short: "Prune unused images", run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.PruneImages(ctx) })},
			{
				use:   "containers",
				short: "Prune stopped containers, keeping the last n",
				flags: []flagDef{
					intFlag(&retain, "retain", "", 0, "Number of containers to retain"),
				},
				run: f.run(func(ctx context.Context, e *engine.Engine) error {
					n := retain
					if n == 0 {
						n = e.Cfg.RetainContainers
					}
					return e.PruneContainers(ctx, n)
				}),
			},
		},
	}
}

func (f *flags) cmdRegistry() *command {
	var skipLocal, skipRemote bool
	regFlags := func() []flagDef {
		return []flagDef{
			boolFlag(&skipLocal, "skip-local", "L", "Skip local"),
			boolFlag(&skipRemote, "skip-remote", "R", "Skip remote"),
		}
	}
	return &command{
		use:   "registry",
		short: "Login and logout of the image registry",
		subcmds: []*command{
			{use: "login", short: "Log in locally and remotely", flags: regFlags(), run: f.run(func(ctx context.Context, e *engine.Engine) error {
				return e.RegistryLogin(ctx, skipLocal, skipRemote)
			})},
			{use: "logout", short: "Log out locally and remotely", flags: regFlags(), run: f.run(func(ctx context.Context, e *engine.Engine) error {
				return e.RegistryLogout(ctx, skipLocal, skipRemote)
			})},
			{use: "setup", short: "Setup local registry or log in", flags: regFlags(), run: f.run(func(ctx context.Context, e *engine.Engine) error {
				return e.RegistrySetup(ctx, skipLocal, skipRemote)
			})},
		},
	}
}

func (f *flags) cmdServer() *command {
	var interactive bool
	return &command{
		use:   "server",
		short: "Bootstrap servers with Docker",
		subcmds: []*command{
			{use: "bootstrap", short: "Install Docker on servers if missing", run: f.run(func(ctx context.Context, e *engine.Engine) error {
				return e.Bootstrap(ctx)
			})},
			{
				use:            "exec [cmd...]",
				short:          "Run a command on the server",
				minArgs:        1,
				maxArgs:        -1,
				stopFlagsAtArg: true,
				flags: []flagDef{
					boolFlag(&interactive, "interactive", "i", "Interactive"),
				},
				run: f.runArgs(func(ctx context.Context, e *engine.Engine, args []string) error {
					return e.ServerExec(ctx, args, interactive)
				}),
			},
		},
	}
}

func defaultLogLines(lines int, since, grep string, follow bool) int {
	if lines != 0 || since != "" || grep != "" {
		return lines
	}
	if follow {
		return 10
	}
	return 100
}

func runInit() error {
	cfgPath := "config/deploy.yml"
	if _, err := os.Stat(cfgPath); err == nil {
		fmt.Println("Config file already exists in config/deploy.yml (remove first to create a new one)")
	} else if !os.IsNotExist(err) {
		return err
	} else {
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(cfgPath, []byte(initDeploy), 0o644); err != nil {
			return err
		}
		fmt.Println("Created configuration file in config/deploy.yml")
	}
	sec := ".kamal/secrets"
	if _, err := os.Stat(sec); os.IsNotExist(err) {
		if err := os.MkdirAll(".kamal", 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(sec, []byte("# REGISTRY_PASSWORD=...\n"), 0o600); err != nil {
			return err
		}
		fmt.Println("Created .kamal/secrets file")
	} else if err != nil {
		return err
	}
	hooks := ".kamal/hooks"
	if _, err := os.Stat(hooks); os.IsNotExist(err) {
		if err := os.MkdirAll(hooks, 0o755); err != nil {
			return err
		}
		fmt.Println("Created sample hooks in .kamal/hooks")
	} else if err != nil {
		return err
	}
	return nil
}

const initDeploy = `# Name of your application. Used to uniquely configure containers.
service: my-app

# Name of the container image.
image: my-app

servers:
  web:
    - 127.0.0.1

proxy:
  ssl: true
  host: app.example.com
  app_port: 8080
  healthcheck:
    path: /up

registry:
  server: 127.0.0.1:5000
  username: local
  password: local

builder:
  arch: amd64
  context: "."
  driver: docker

ssh:
  user: ubuntu
`
