package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/envfile"
	"github.com/beint-no/gamal/internal/proxy"
	"github.com/beint-no/gamal/internal/remote"
	"github.com/beint-no/gamal/internal/shell"
)

func (e *Engine) AppBoot(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		e.Step("Start container with version %s...", e.Cfg.Version)
		hosts := e.Cfg.Hosts()
		for _, host := range hosts {
			for _, role := range e.Cfg.RolesOn(host) {
				if err := e.bootRole(ctx, host, *role); err != nil {
					return err
				}
			}
		}
		return e.eachHost(ctx, hosts, func(ctx context.Context, host string) error {
			// `docker build` already tagged both AbsoluteImage and LatestImage on this host.
			if e.builtLocally && e.Exec.IsLocal(host) {
				return nil
			}
			_ = e.audit(ctx, host, "Tagging "+e.Cfg.AbsoluteImage()+" as the latest image")
			return e.run(ctx, host, docker.Tag(e.Cfg.AbsoluteImage(), e.Cfg.LatestImage()))
		})
	})
}

func (e *Engine) bootRole(ctx context.Context, host string, role config.Role) error {
	targetName := role.ContainerName(e.Cfg, e.Cfg.Version)
	prefix := role.ContainerPrefix(e.Cfg)
	var old string
	if e.Opt.DryRun {
		var err error
		old, err = e.currentVersion(ctx, host, role)
		if err != nil {
			return err
		}
	} else {
		out, err := e.capture(ctx, host, docker.ListContainerStates(e.Cfg, &role))
		if err != nil {
			return err
		}
		var exists bool
		var active []string
		for line := range strings.SplitSeq(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			name, state := fields[0], fields[1]
			if name == targetName {
				exists = true
			}
			if state == "running" || state == "restarting" {
				if ver := docker.ExtractVersion(name, prefix); ver != "" {
					active = append(active, ver)
				}
			}
		}
		if len(active) > 0 {
			old = active[0]
			if len(active) > 1 && role.RunningProxy() {
				if routed := e.proxyTargetVersion(ctx, host, role); routed != "" && slices.Contains(active, routed) {
					old = routed
				}
			}
		}
		if exists {
			renamed := e.Cfg.Version + "_replaced_" + hexN(8)
			e.Info("Renaming container %s to %s as already deployed on %s", e.Cfg.Version, renamed, host)
			_ = e.audit(ctx, host, "Renaming container "+e.Cfg.Version+" to "+renamed)
			if err := e.run(ctx, host, docker.Rename(targetName, role.ContainerName(e.Cfg, renamed))); err != nil {
				return err
			}
			if old == e.Cfg.Version {
				old = renamed
			}
		}
	}
	if err := e.startNew(ctx, host, role); err != nil {
		if !e.Opt.DryRun {
			e.stopFailed(ctx, host, role)
		}
		return err
	}
	if !e.Opt.DryRun && old != "" && old != e.Cfg.Version {
		timeout := int(e.Cfg.RoleStopTimeout(role).Seconds())
		_ = e.Exec.Run(ctx, host, remote.Command{Argv: docker.Stop(role.ContainerName(e.Cfg, old), timeout), IgnoreError: true})
	}
	return nil
}

// stopFailed stops the container of a failed or interrupted boot. Left running, it would be the
// newest container, and the next deploy would take the one that serves traffic for a stale one.
func (e *Engine) stopFailed(ctx context.Context, host string, role config.Role) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	name := role.ContainerName(e.Cfg, e.Cfg.Version)
	// The proxy finishes a deploy command whose client is gone, so it may have switched already.
	if role.RunningProxy() && e.proxyRoutesTo(ctx, host, role, name) {
		return
	}
	_ = e.run(ctx, host, docker.Stop(name, 0))
}

func (e *Engine) proxyRoutesTo(ctx context.Context, host string, role config.Role, name string) bool {
	id, err := e.captureIgnore(ctx, host, docker.ContainerID(name))
	if err != nil || id == "" {
		return false
	}
	targetID := e.proxyTargetID(ctx, host, role)
	return targetID != "" && targetID == id
}

func (e *Engine) proxyTargetID(ctx context.Context, host string, role config.Role) string {
	out, err := e.captureIgnore(ctx, host, docker.ProxyList())
	if err != nil || out == "" {
		return ""
	}
	var services map[string]proxy.ServiceDescription
	if err := json.Unmarshal([]byte(out), &services); err != nil {
		return ""
	}
	target := services[role.ContainerPrefix(e.Cfg)].Target
	id, _, ok := strings.Cut(target, ":")
	if !ok {
		return ""
	}
	return id
}

func (e *Engine) proxyTargetVersion(ctx context.Context, host string, role config.Role) string {
	id := e.proxyTargetID(ctx, host, role)
	if id == "" {
		return ""
	}
	name, err := e.captureIgnore(ctx, host, docker.ContainerName(id))
	if err != nil || name == "" {
		return ""
	}
	return docker.ExtractVersion(strings.TrimPrefix(name, "/"), role.ContainerPrefix(e.Cfg))
}

func (e *Engine) startNew(ctx context.Context, host string, role config.Role) error {
	_ = e.audit(ctx, host, "Booted app version "+e.Cfg.Version)
	hostname := hostnameFor(host)

	secrets, keys, err := e.Cfg.ResolvedSecrets(role.Env.Secrets)
	if err != nil {
		if e.Opt.DryRun {
			e.Info("warning: %v", err)
			secrets, keys = map[string]string{}, nil
		} else {
			return err
		}
	}
	body := envfile.Encode(secrets, keys)
	if err := e.Exec.Upload(ctx, host, role.SecretsFile(e.Cfg), body, 0o600); err != nil {
		return fmt.Errorf("upload env file: %w", err)
	}

	runArgs := docker.RunApp(e.Cfg, role, host, e.Cfg.Version, hostname)
	if role.RunningProxy() {
		out, err := e.capture(ctx, host, runArgs)
		if err != nil {
			return fmt.Errorf("boot %s on %s: %w", role.Name, host, err)
		}
		id := "container"
		if !e.Opt.DryRun {
			id = shortContainerID(lastLine(out))
			if id == "" {
				id, err = e.capture(ctx, host, docker.ContainerID(role.ContainerName(e.Cfg, e.Cfg.Version)))
				if err != nil || id == "" {
					e.dumpBootFailure(ctx, host, role)
					return fmt.Errorf("failed to get endpoint for %s on %s, did the container boot?", role.Name, host)
				}
			}
		}
		if err := e.run(ctx, host, docker.ProxyDeploy(e.Cfg, role, id)); err != nil {
			e.dumpBootFailure(ctx, host, role)
			return fmt.Errorf("proxy deploy %s on %s: %w", role.Name, host, err)
		}
		return nil
	}
	if err := e.run(ctx, host, runArgs); err != nil {
		return fmt.Errorf("boot %s on %s: %w", role.Name, host, err)
	}
	return e.waitHealthy(ctx, host, role)
}

func (e *Engine) waitHealthy(ctx context.Context, host string, role config.Role) error {
	if e.Opt.DryRun {
		return nil
	}
	name := role.ContainerName(e.Cfg, e.Cfg.Version)
	deadline := time.Now().Add(e.Cfg.DeployTimeout)
	attempt := 1
	for {
		status, _ := e.captureIgnore(ctx, host, docker.InspectHealth(name))
		if err := ctx.Err(); err != nil {
			return err
		}
		if status == "running" || status == "healthy" {
			if status == "running" && e.Cfg.ReadinessDelay > 0 {
				e.Info("Container is running, waiting for readiness delay of %s", e.Cfg.ReadinessDelay)
				if err := sleepContext(ctx, e.Cfg.ReadinessDelay); err != nil {
					return err
				}
				status, _ = e.captureIgnore(ctx, host, docker.InspectHealth(name))
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			if status == "running" || status == "healthy" {
				e.Info("Container is healthy!")
				return nil
			}
		}
		if time.Now().After(deadline) {
			e.dumpBootFailure(ctx, host, role)
			return fmt.Errorf("container not ready after %s (%s)", e.Cfg.DeployTimeout, status)
		}
		sleep := min(time.Duration(attempt)*time.Second, time.Until(deadline))
		if err := sleepContext(ctx, sleep); err != nil {
			return err
		}
		attempt++
	}
}

func (e *Engine) dumpBootFailure(ctx context.Context, host string, role config.Role) {
	logs, _ := e.captureIgnore(ctx, host, docker.Logs(role.ContainerName(e.Cfg, e.Cfg.Version), true, "", 80, false))
	if logs != "" {
		e.outMu.Lock()
		fmt.Fprintln(e.Opt.Err, logs)
		e.outMu.Unlock()
	}
}

func (e *Engine) currentVersion(ctx context.Context, host string, role config.Role) (string, error) {
	out, err := e.capture(ctx, host, docker.ListRunningNames(e.Cfg, &role))
	if err != nil {
		return "", err
	}
	prefix := role.ContainerPrefix(e.Cfg) + "-"
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, prefix); ok {
			return after, nil
		}
	}
	return "", nil
}

func (e *Engine) StopStale(ctx context.Context) error {
	return e.Stale(ctx, true)
}

func (e *Engine) Stale(ctx context.Context, stop bool) error {
	return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
		for _, role := range e.Cfg.RolesOn(host) {
			out, err := e.capture(ctx, host, docker.ListContainerStates(e.Cfg, role))
			if err != nil {
				return fmt.Errorf("list containers for %s on %s: %w", role.Name, host, err)
			}
			// Use one snapshot for both the current version and stale containers.
			// Docker lists newest first, as in currentVersion. Retained stopped
			// containers need no stop call; pruning handles their retention.
			var active []string
			var newestNonPaused string
			for line := range strings.SplitSeq(out, "\n") {
				name := strings.Fields(line)
				if len(name) != 2 || (name[1] != "running" && name[1] != "restarting" && name[1] != "paused") {
					continue
				}
				ver := docker.ExtractVersion(name[0], role.ContainerPrefix(e.Cfg))
				if ver == "" {
					continue
				}
				if newestNonPaused == "" && name[1] != "paused" {
					newestNonPaused = ver
				}
				active = append(active, ver)
			}
			cur := newestNonPaused
			// If an earlier deploy died before stopFailed ran, a newer crash-looping container may sit
			// ahead of the container still serving traffic. Keep the serving container as current.
			if len(active) > 1 && role.RunningProxy() {
				if routed := e.proxyTargetVersion(ctx, host, *role); routed != "" && slices.Contains(active, routed) {
					cur = routed
				}
			}
			for _, ver := range active {
				if ver == cur {
					continue
				}
				if stop {
					e.Hostf(host, "Stopping stale container for role %s with version %s", role.Name, ver)
					timeout := int(e.Cfg.RoleStopTimeout(*role).Seconds())
					_ = e.Exec.Run(ctx, host, remote.Command{Argv: docker.Stop(role.ContainerName(e.Cfg, ver), timeout), IgnoreError: true})
				} else {
					e.Hostf(host, "Detected stale container for role %s with version %s (use --stop to stop)", role.Name, ver)
				}
			}
		}
		return nil
	})
}

func (e *Engine) AppStart(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
			for _, role := range e.Cfg.RolesOn(host) {
				_ = e.audit(ctx, host, "Started app version "+e.Cfg.Version)
				if err := e.run(ctx, host, docker.Start(role.ContainerName(e.Cfg, e.Cfg.Version))); err != nil {
					return err
				}
				if role.RunningProxy() {
					id, _ := e.captureIgnore(ctx, host, docker.ContainerID(role.ContainerName(e.Cfg, e.Cfg.Version)))
					if id == "" {
						return fmt.Errorf("failed to get endpoint for %s on %s", role.Name, host)
					}
					if err := e.run(ctx, host, docker.ProxyDeploy(e.Cfg, *role, id)); err != nil {
						return err
					}
				}
			}
			return nil
		})
	})
}

func (e *Engine) AppStop(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
			for _, role := range e.Cfg.RolesOn(host) {
				_ = e.audit(ctx, host, "Stopped app")
				if role.RunningProxy() {
					_ = e.Exec.Run(ctx, host, remote.Command{Argv: docker.ProxyRemove(e.Cfg, *role), IgnoreError: true})
				}
				ver, err := e.currentVersion(ctx, host, *role)
				if err != nil {
					return err
				}
				if ver != "" {
					timeout := int(e.Cfg.RoleStopTimeout(*role).Seconds())
					_ = e.Exec.Run(ctx, host, remote.Command{Argv: docker.Stop(role.ContainerName(e.Cfg, ver), timeout), IgnoreError: true})
				}
			}
			return nil
		})
	})
}

func (e *Engine) AppDetails(ctx context.Context) error {
	for _, host := range e.Cfg.Hosts() {
		for _, role := range e.Cfg.RolesOn(host) {
			out, err := e.capture(ctx, host, docker.PS(e.Cfg, role))
			if err != nil {
				return err
			}
			fmt.Fprintf(e.Opt.Out, "App Host: %s\n%s\n", host, out)
		}
	}
	return nil
}

func (e *Engine) AppContainers(ctx context.Context) error {
	for _, host := range e.Cfg.Hosts() {
		out, err := e.capture(ctx, host, docker.PSAll(e.Cfg))
		if err != nil {
			return err
		}
		fmt.Fprintf(e.Opt.Out, "App Host: %s\n%s\n", host, out)
	}
	return nil
}

func (e *Engine) AppImages(ctx context.Context) error {
	for _, host := range e.Cfg.Hosts() {
		out, err := e.capture(ctx, host, docker.Images(e.Cfg.Repository()))
		if err != nil {
			return err
		}
		fmt.Fprintf(e.Opt.Out, "App Host: %s\n%s\n", host, out)
	}
	return nil
}

func (e *Engine) AppLogs(ctx context.Context, since string, lines int, grep, containerID string, follow, timestamps bool) error {
	host := e.Cfg.PrimaryHost()
	role := e.Cfg.RoleByName(e.Cfg.PrimaryRole)
	if role == nil && len(e.Cfg.Roles) > 0 {
		role = &e.Cfg.Roles[0]
	}
	target := containerID
	if target == "" {
		if role == nil {
			return fmt.Errorf("no primary role")
		}
		ver, err := e.currentVersion(ctx, host, *role)
		if err != nil {
			return err
		}
		if ver != "" {
			target = role.ContainerName(e.Cfg, ver)
		}
	}
	if target == "" {
		return fmt.Errorf("no running container on %s", host)
	}
	argv := docker.Logs(target, timestamps, since, lines, follow)
	if grep != "" {
		script := shell.Join(argv) + " 2>&1 | grep " + shell.Quote(grep)
		return e.Exec.Stream(ctx, host, remote.Command{Script: script}, e.Opt.Out, e.Opt.Err)
	}
	return e.Exec.Stream(ctx, host, remote.Command{Argv: argv}, e.Opt.Out, e.Opt.Err)
}

func (e *Engine) AppVersion(ctx context.Context) error {
	for _, host := range e.Cfg.Hosts() {
		roles := e.Cfg.RolesOn(host)
		if len(roles) == 0 {
			continue
		}
		ver, err := e.currentVersion(ctx, host, *roles[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(e.Opt.Out, "%s: %s\n", host, ver)
	}
	return nil
}

func (e *Engine) AppLive(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		return e.eachHost(ctx, e.Cfg.ProxyHosts(), func(ctx context.Context, host string) error {
			for _, role := range e.Cfg.RolesOn(host) {
				if role.RunningProxy() {
					if err := e.run(ctx, host, docker.ProxyResume(e.Cfg, *role)); err != nil {
						return err
					}
				}
			}
			return nil
		})
	})
}

func (e *Engine) AppMaintenance(ctx context.Context, drain time.Duration, message string) error {
	if drain == 0 {
		drain = e.Cfg.DrainTimeout
	}
	d := ""
	if drain > 0 {
		d = fmt.Sprintf("%ds", int(drain.Seconds()))
	}
	return e.withLock(ctx, func() error {
		return e.eachHost(ctx, e.Cfg.ProxyHosts(), func(ctx context.Context, host string) error {
			for _, role := range e.Cfg.RolesOn(host) {
				if role.RunningProxy() {
					if err := e.run(ctx, host, docker.ProxyStop(e.Cfg, *role, d, message)); err != nil {
						return err
					}
				}
			}
			return nil
		})
	})
}

func (e *Engine) AppExec(ctx context.Context, cmd []string, interactive, reuse, detach bool, env map[string]string) error {
	if len(cmd) == 0 {
		return fmt.Errorf("no command provided")
	}
	if detach && (interactive || reuse) {
		return fmt.Errorf("detach is not compatible with interactive or reuse")
	}
	host := e.Cfg.PrimaryHost()
	role := e.Cfg.RoleByName(e.Cfg.PrimaryRole)
	if role == nil {
		return fmt.Errorf("no primary role")
	}
	if interactive && reuse {
		ver, err := e.currentVersion(ctx, host, *role)
		if err != nil {
			return err
		}
		if ver == "" && !e.Opt.DryRun {
			return fmt.Errorf("no running container on %s", host)
		}
		name := role.ContainerName(e.Cfg, ver)
		argv := docker.Exec(name, true, env, cmd)
		return e.Exec.Interactive(ctx, host, remote.Command{Argv: argv})
	}
	if interactive {
		name := role.ContainerPrefix(e.Cfg) + "-exec-" + e.Cfg.Version + "-" + hexN(3)
		argv := docker.RunExec(e.Cfg, *role, name, true, false, env, cmd)
		return e.Exec.Interactive(ctx, host, remote.Command{Argv: argv})
	}
	if reuse {
		return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
			for _, role := range e.Cfg.RolesOn(host) {
				ver, err := e.currentVersion(ctx, host, *role)
				if err != nil {
					return err
				}
				if ver == "" && !e.Opt.DryRun {
					return fmt.Errorf("no running container on %s", host)
				}
				out, err := e.capture(ctx, host, docker.Exec(role.ContainerName(e.Cfg, ver), false, env, cmd))
				if err != nil {
					return err
				}
				e.outMu.Lock()
				fmt.Fprintf(e.Opt.Out, "App Host: %s\n%s\n", host, out)
				e.outMu.Unlock()
			}
			return nil
		})
	}
	return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
		for _, role := range e.Cfg.RolesOn(host) {
			name := role.ContainerPrefix(e.Cfg) + "-exec-" + e.Cfg.Version + "-" + hexN(3)
			argv := docker.RunExec(e.Cfg, *role, name, false, detach, env, cmd)
			out, err := e.capture(ctx, host, argv)
			if err != nil {
				return err
			}
			e.outMu.Lock()
			fmt.Fprintf(e.Opt.Out, "App Host: %s\n%s\n", host, out)
			e.outMu.Unlock()
		}
		return nil
	})
}

func (e *Engine) AppRemove(ctx context.Context) error {
	return e.withLock(ctx, func() error {
		if err := e.AppStop(ctx); err != nil {
			return err
		}
		return e.eachHost(ctx, e.Cfg.Hosts(), func(ctx context.Context, host string) error {
			for _, role := range e.Cfg.RolesOn(host) {
				if err := e.run(ctx, host, docker.PruneAppContainers(e.Cfg, *role)); err != nil {
					return err
				}
			}
			remaining, err := e.capture(ctx, host, docker.ContainerIDs(e.Cfg))
			if err != nil {
				return err
			}
			if strings.TrimSpace(remaining) != "" && strings.TrimSpace(remaining) != "dry-run" {
				return nil
			}
			if err := e.run(ctx, host, []string{"docker", "image", "prune", "--all", "--force", "--filter", "label=service=" + e.Cfg.Service}); err != nil {
				return err
			}
			if err := e.Exec.Run(ctx, host, remote.Command{Argv: docker.Rm(e.Cfg.AppDirectory()), IgnoreError: true}); err != nil {
				return err
			}
			return nil
		})
	})
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func hostnameFor(host string) string {
	h := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, host)
	h = strings.Trim(h, ".-")
	if h == "" {
		h = "host"
	}
	if len(h) > 51 {
		h = h[:51]
		h = strings.Trim(h, ".-")
	}
	if h == "" {
		h = "host"
	}
	return h + "-" + hexN(6)
}

func hexN(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}

func shortContainerID(id string) string {
	if len(id) == 64 && isLowerHex(id) {
		return id[:12]
	}
	return id
}

func isLowerHex(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return len(s) > 0
}
