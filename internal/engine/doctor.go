package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/beint-no/gamal/internal/color"
	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/remote"
)

func (e *Engine) Doctor(ctx context.Context) error {
	e.PrintBanner()
	ok := true
	check := func(name string, err error, extra string) {
		if err == nil {
			fmt.Fprintf(e.Opt.Out, "  %s %s %s\n", color.Green("ok"), name, color.Dim(extra))
			return
		}
		ok = false
		fmt.Fprintf(e.Opt.Out, "  %s %s %s\n", color.Red("fail"), name, err.Error())
	}

	fmt.Fprintln(e.Opt.Out, color.Bold("config"))
	check("service", nil, e.Cfg.Service)
	check("image", nil, e.Cfg.AbsoluteImage())
	check("primary host", nil, e.Cfg.PrimaryHost())
	if e.Exec.IsLocal(e.Cfg.PrimaryHost()) {
		check("transport", nil, "local (no SSH)")
	} else {
		check("transport", nil, fmt.Sprintf("ssh %s@%s", e.Cfg.SSH.User, e.Cfg.PrimaryHost()))
	}

	fmt.Fprintln(e.Opt.Out, color.Bold("secrets"))
	for _, role := range e.Cfg.Roles {
		for _, k := range role.Env.Secrets {
			name := k
			if _, after, ok := strings.Cut(k, ":"); ok {
				name = after
			}
			_, err := e.Cfg.SecretValue(name)
			check(name, err, "")
		}
	}

	fmt.Fprintln(e.Opt.Out, color.Bold("local docker"))
	check("docker", e.Exec.Run(ctx, "", remote.Command{Argv: docker.DockerVersion()}), "")
	if !e.Cfg.DockerDriver() {
		check("buildx", e.Exec.Run(ctx, "", remote.Command{Argv: docker.BuildxVersion()}), "")
	}
	df := e.Cfg.Builder.Dockerfile
	if !filepath.IsAbs(df) {
		df = filepath.Join(e.Cfg.Root, df)
	}
	if _, err := os.Stat(df); err != nil {
		check("Dockerfile", err, df)
	} else {
		check("Dockerfile", nil, df)
	}

	fmt.Fprintln(e.Opt.Out, color.Bold("hosts"))
	proxyHosts := make(map[string]struct{}, len(e.Cfg.ProxyHosts()))
	for _, host := range e.Cfg.ProxyHosts() {
		proxyHosts[host] = struct{}{}
	}
	for _, host := range e.Cfg.Hosts() {
		err := e.Exec.Run(ctx, host, remote.Command{Argv: []string{"true"}})
		check(host+" ssh/local", err, "")
		if err != nil {
			continue
		}
		err = e.Exec.Run(ctx, host, remote.Command{Argv: docker.DockerVersion()})
		check(host+" docker", err, "")
		if _, usesProxy := proxyHosts[host]; usesProxy {
			img, running, _ := parseProxyState(mustCaptureIgnore(e, ctx, host, docker.InspectProxyState(e.Cfg)))
			if !e.Opt.DryRun && (img == "" || !running) {
				check(host+" gamal-proxy", fmt.Errorf("not running (boot with gamal proxy boot)"), "")
			} else {
				check(host+" gamal-proxy", nil, img)
			}
		}
		for _, net := range docker.ExtraNetworks(e.Cfg) {
			err = e.Exec.Run(ctx, host, remote.Command{Argv: docker.NetworkInspect(net)})
			if err != nil {
				check(host+" network "+net, fmt.Errorf("%w (create this network before deploy; gamal will not invent its IPAM)", err), "")
			} else {
				check(host+" network "+net, nil, "")
			}
		}
	}

	if !ok {
		return fmt.Errorf("doctor found problems")
	}
	fmt.Fprintln(e.Opt.Out, color.Green("all checks passed"))
	return nil
}

func (e *Engine) ConfigDump(redact bool) map[string]any {
	hosts := e.Cfg.Hosts()
	roles := make([]string, 0, len(e.Cfg.Roles))
	for _, r := range e.Cfg.Roles {
		roles = append(roles, r.Name)
	}
	secrets := []string{}
	for _, r := range e.Cfg.Roles {
		secrets = append(secrets, r.Env.Secrets...)
	}
	out := map[string]any{
		"service":           e.Cfg.Service,
		"image":             e.Cfg.Image,
		"version":           e.Cfg.Version,
		"repository":        e.Cfg.Repository(),
		"absolute_image":    e.Cfg.AbsoluteImage(),
		"latest_image":      e.Cfg.LatestImage(),
		"hosts":             hosts,
		"primary_host":      e.Cfg.PrimaryHost(),
		"roles":             roles,
		"registry":          e.Cfg.Registry.Server,
		"ssh_user":          e.Cfg.SSH.User,
		"volumes":           e.Cfg.Volumes,
		"retain_containers": e.Cfg.RetainContainers,
		"deploy_timeout":    e.Cfg.DeployTimeout.String(),
		"lock_timeout":      e.Cfg.LockTimeout.String(),
		"secret_keys":       secrets,
	}
	if redact {
		out["registry_password"] = "[REDACTED]"
	}
	return out
}
