package cli

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/beint-no/gamal/internal/color"
	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/engine"
	"github.com/beint-no/gamal/internal/version"
	"go.yaml.in/yaml/v3"
)

type flags struct {
	ConfigFile       string
	Destination      string
	Version          string
	Verbose          bool
	Quiet            bool
	Primary          bool
	Hosts            string
	Roles            string
	SkipHooks        bool
	SkipPush         bool
	NoCache          bool
	DryRun           bool
	JSON             bool
	LockWait         bool
	LockWaitTimeout  int
	LockWaitInterval int
	Confirmed        bool
	Out              io.Writer
}

func ExecuteContext(ctx context.Context, args []string) error {
	f := &flags{Out: os.Stdout}
	root := f.rootCommand()
	if err := root.execute(ctx, args, f.Out); err != nil {
		fmt.Fprintln(os.Stderr, color.Red(err.Error()))
		return err
	}
	return nil
}

func (f *flags) rootCommand() *command {
	return &command{
		use:   "gamal",
		short: "Deploy containerized apps behind gamal-proxy, without the Ruby tax",
		persistent: []flagDef{
			stringFlag(&f.ConfigFile, "config-file", "c", "config/deploy.yml", "Path to config file"),
			stringFlag(&f.Destination, "destination", "d", "", "Destination (staging -> deploy.staging.yml)"),
			stringFlag(&f.Version, "version", "", "", "Run commands against a specific app version"),
			boolFlag(&f.Verbose, "verbose", "v", "Detailed logging"),
			boolFlag(&f.Quiet, "quiet", "q", "Minimal logging"),
			boolFlag(&f.Primary, "primary", "p", "Run commands only on primary host"),
			stringFlag(&f.Hosts, "hosts", "", "", "Hosts instead of all (comma, wildcards with *)"),
			stringFlag(&f.Roles, "roles", "r", "", "Roles instead of all (comma, wildcards)"),
			boolFlag(&f.SkipHooks, "skip-hooks", "H", "Don't run hooks"),
			boolFlag(&f.DryRun, "dry-run", "", "Print commands without executing"),
			boolFlag(&f.JSON, "json", "", "JSON output where applicable"),
			boolFlag(&f.LockWait, "lock-wait", "", "Wait for the deploy lock"),
			intFlag(&f.LockWaitTimeout, "lock-wait-timeout", "", 900, "Seconds to wait for the deploy lock"),
			intFlag(&f.LockWaitInterval, "lock-wait-interval", "", 15, "Seconds between lock polls"),
		},
		subcmds: []*command{
			f.cmdDeploy(),
			f.cmdRedeploy(),
			f.cmdRollback(),
			f.cmdSetup(),
			f.cmdDetails(),
			f.cmdAudit(),
			f.cmdConfig(),
			f.cmdInit(),
			f.cmdRemove(),
			f.cmdVersion(),
			f.cmdDoctor(),
			f.cmdPlan(),
			f.cmdApp(),
			f.cmdBuild(),
			f.cmdLock(),
			f.cmdProxy(),
			f.cmdPrune(),
			f.cmdRegistry(),
			f.cmdServer(),
		},
	}
}

func (f *flags) load() (*engine.Engine, error) {
	cfg, err := config.Load(config.LoadOptions{
		File:        f.ConfigFile,
		Destination: f.Destination,
		Version:     f.Version,
	})
	if err != nil {
		return nil, err
	}
	if f.Hosts != "" || f.Roles != "" || f.Primary {
		if err := cfg.Filter(splitComma(f.Hosts), splitComma(f.Roles), f.Primary); err != nil {
			return nil, err
		}
	}
	return engine.New(cfg, engine.Options{
		SkipHooks:        f.SkipHooks,
		SkipPush:         f.SkipPush,
		NoCache:          f.NoCache,
		DryRun:           f.DryRun,
		Verbose:          f.Verbose,
		Quiet:            f.Quiet,
		LockWait:         f.LockWait,
		LockWaitTimeout:  time.Duration(f.LockWaitTimeout) * time.Second,
		LockWaitInterval: time.Duration(f.LockWaitInterval) * time.Second,
		Out:              f.Out,
	})
}

func (f *flags) run(fn func(context.Context, *engine.Engine) error) func(context.Context, []string) error {
	return f.runArgs(func(ctx context.Context, e *engine.Engine, _ []string) error {
		return fn(ctx, e)
	})
}

func (f *flags) runArgs(fn func(context.Context, *engine.Engine, []string) error) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		eng, err := f.load()
		if err != nil {
			return err
		}
		defer eng.Close()
		return fn(ctx, eng, args)
	}
}

func splitComma(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (f *flags) cmdDeploy() *command {
	return &command{
		use:   "deploy",
		short: "Build and deploy the app to servers",
		flags: []flagDef{
			boolFlag(&f.SkipPush, "skip-push", "P", "Skip image build and push"),
			boolFlag(&f.NoCache, "no-cache", "", "Build without Docker cache"),
		},
		run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.Deploy(ctx) }),
	}
}

func (f *flags) cmdRedeploy() *command {
	return &command{
		use:   "redeploy",
		short: "Deploy without bootstrapping proxy or pruning",
		flags: []flagDef{
			boolFlag(&f.SkipPush, "skip-push", "P", "Skip image build and push"),
			boolFlag(&f.NoCache, "no-cache", "", "Build without Docker cache"),
		},
		run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.Redeploy(ctx) }),
	}
}

func (f *flags) cmdRollback() *command {
	return &command{
		use:     "rollback VERSION",
		short:   "Rollback app to VERSION",
		minArgs: 1,
		maxArgs: 1,
		run: f.runArgs(func(ctx context.Context, e *engine.Engine, args []string) error {
			return e.Rollback(ctx, args[0])
		}),
	}
}

func (f *flags) cmdSetup() *command {
	return &command{
		use:   "setup",
		short: "Bootstrap Docker and deploy",
		flags: []flagDef{
			boolFlag(&f.SkipPush, "skip-push", "P", "Skip image build and push"),
		},
		run: f.run(func(ctx context.Context, e *engine.Engine) error { return e.Setup(ctx) }),
	}
}

func (f *flags) cmdDetails() *command {
	return &command{
		use:   "details",
		short: "Show details about all containers",
		run:   f.run(func(ctx context.Context, e *engine.Engine) error { return e.Details(ctx) }),
	}
}

func (f *flags) cmdAudit() *command {
	return &command{
		use:   "audit",
		short: "Show audit log from servers",
		run:   f.run(func(ctx context.Context, e *engine.Engine) error { return e.Audit(ctx) }),
	}
}

func (f *flags) cmdConfig() *command {
	return &command{
		use:   "config",
		short: "Show combined config (secrets redacted)",
		run: f.run(func(ctx context.Context, e *engine.Engine) error {
			dump := e.ConfigDump(true)
			if f.JSON {
				if err := jsonv2.MarshalWrite(f.Out, dump, jsontext.WithIndent("  "), jsonv2.Deterministic(true)); err != nil {
					return err
				}
				fmt.Fprintln(f.Out)
				return nil
			}
			b, err := yaml.Marshal(dump)
			if err != nil {
				return err
			}
			_, err = f.Out.Write(b)
			return err
		}),
	}
}

func (f *flags) cmdInit() *command {
	return &command{
		use:   "init",
		short: "Create config stub in config/deploy.yml and secrets stub in .kamal",
		run: func(context.Context, []string) error {
			return runInit()
		},
	}
}

func (f *flags) cmdRemove() *command {
	return &command{
		use:   "remove",
		short: "Remove app, proxy session leftover from servers",
		flags: []flagDef{
			boolFlag(&f.Confirmed, "confirmed", "y", "Proceed without confirmation"),
		},
		run: f.run(func(ctx context.Context, e *engine.Engine) error {
			if !f.Confirmed {
				return fmt.Errorf("refusing to remove without --confirmed / -y")
			}
			return e.Remove(ctx)
		}),
	}
}

func (f *flags) cmdVersion() *command {
	return &command{
		use:   "version",
		short: "Show gamal version",
		run: func(context.Context, []string) error {
			if f.JSON {
				if err := jsonv2.MarshalWrite(f.Out, map[string]string{
					"gamal":    version.Version,
					"protocol": version.Protocol,
					"runtime":  version.Runtime(),
				}, jsonv2.Deterministic(true)); err != nil {
					return err
				}
				fmt.Fprintln(f.Out)
				return nil
			}
			fmt.Fprintf(f.Out, "gamal %s\nprotocol %s\n%s\n", version.Version, version.Protocol, version.Runtime())
			return nil
		},
	}
}

func (f *flags) cmdDoctor() *command {
	return &command{
		use:   "doctor",
		short: "Check config, secrets, docker, ssh, and proxy",
		run:   f.run(func(ctx context.Context, e *engine.Engine) error { return e.Doctor(ctx) }),
	}
}

func (f *flags) cmdPlan() *command {
	return &command{
		use:   "plan",
		short: "Print the deploy plan without executing",
		flags: []flagDef{
			boolFlag(&f.SkipPush, "skip-push", "P", "Skip image build and push"),
		},
		run: func(ctx context.Context, _ []string) error {
			f.DryRun = true
			eng, err := f.load()
			if err != nil {
				return err
			}
			defer eng.Close()
			return eng.Deploy(ctx)
		},
	}
}
