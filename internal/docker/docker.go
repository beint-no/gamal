package docker

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/shell"
)

const (
	LockMissingExitCode = 66
	LockHeldExitCode    = 75
)

func RunApp(cfg *config.Config, role config.Role, host, version, hostname string) []string {
	name := role.ContainerName(cfg, version)
	args := []string{
		"docker", "run",
		"--detach",
		"--restart", role.RestartPolicy,
		"--name", name,
		"--network", cfg.Network,
	}
	if hostname != "" {
		args = append(args, "--hostname", hostname)
	}
	args = append(args,
		"--env", "GAMAL_CONTAINER_NAME="+name,
		"--env", "GAMAL_VERSION="+version,
		"--env", "GAMAL_HOST="+host,
	)
	if cfg.Destination != "" {
		args = append(args, "--env", "GAMAL_DESTINATION="+cfg.Destination)
	}
	for _, k := range slices.Sorted(maps.Keys(role.Env.Clear)) {
		args = append(args, "--env", k+"="+role.Env.Clear[k])
	}
	args = append(args, "--env-file", role.SecretsFile(cfg))
	args = append(args, cfg.LoggingArgs(role)...)
	args = append(args, cfg.VolumeArgs()...)
	args = append(args, labelArgs(cfg, role)...)
	args = append(args, optionArgs(role)...)
	args = append(args, cfg.AbsoluteImage())
	if role.Cmd != "" {
		args = append(args, strings.Fields(role.Cmd)...)
	}
	return args
}

func labelArgs(cfg *config.Config, role config.Role) []string {
	labels := map[string]string{
		"service":     cfg.Service,
		"role":        role.Name,
		"destination": cfg.Destination,
	}
	maps.Copy(labels, cfg.Labels)
	maps.Copy(labels, role.Labels)
	var args []string
	for _, k := range []string{"service", "role", "destination"} {
		args = append(args, "--label", k+"="+labels[k])
		delete(labels, k)
	}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		args = append(args, "--label", k+"="+labels[k])
	}
	return args
}

func optionArgs(role config.Role) []string {
	var args []string
	for _, k := range slices.Sorted(maps.Keys(role.Options)) {
		if k == "restart" {
			continue
		}
		v := role.Options[k]
		switch t := v.(type) {
		case bool:
			if t {
				args = append(args, "--"+k)
			} else {
				args = append(args, "--"+k+"=false")
			}
		case []any:
			for _, item := range t {
				args = append(args, "--"+k, config.Stringify(item))
			}
		default:
			s := config.Stringify(v)
			if s == "" {
				args = append(args, "--"+k)
			} else {
				args = append(args, "--"+k, s)
			}
		}
	}
	return args
}

func Start(name string) []string {
	return []string{"docker", "start", name}
}

func Stop(name string, timeoutSec int) []string {
	args := []string{"docker", "stop"}
	if timeoutSec > 0 {
		args = append(args, "-t", strconv.Itoa(timeoutSec))
	}
	args = append(args, name)
	return args
}

func Rename(from, to string) []string {
	return []string{"docker", "rename", from, to}
}

func Login(server, user string) []string {
	return []string{"docker", "login", server, "-u", user, "--password-stdin"}
}

func Logout(server string) []string {
	return []string{"docker", "logout", server}
}

func ContainerID(name string) []string {
	return []string{"docker", "container", "ls", "--all", "--filter", "name=^" + name + "$", "--quiet"}
}

func PS(cfg *config.Config, role *config.Role, extra ...string) []string {
	args := []string{"docker", "ps"}
	args = append(args, filterArgs(cfg, role)...)
	args = append(args, extra...)
	return args
}

func PSAll(cfg *config.Config, extra ...string) []string {
	args := []string{"docker", "ps", "--all"}
	args = append(args, "--filter", "label=service="+cfg.Service)
	args = append(args, "--filter", "label=destination="+cfg.Destination)
	args = append(args, extra...)
	return args
}

func Images(repository string) []string {
	return []string{"docker", "image", "ls", repository}
}

func InspectHealth(nameOrID string) []string {
	return []string{"docker", "container", "inspect", "--format", "{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}", nameOrID}
}

func InspectImageLabel(image, label string) []string {
	return []string{"docker", "inspect", "-f", "{{ .Config.Labels." + label + " }}", image}
}

func Logs(id string, timestamps bool, since string, lines int, follow bool) []string {
	args := []string{"docker", "logs"}
	if timestamps {
		args = append(args, "--timestamps")
	}
	if since != "" {
		args = append(args, "--since", since)
	}
	if lines > 0 {
		args = append(args, "--tail", strconv.Itoa(lines))
	}
	if follow {
		args = append(args, "--follow")
	}
	args = append(args, id)
	return args
}

func Exec(name string, interactive bool, env map[string]string, cmd []string) []string {
	args := []string{"docker", "exec"}
	if interactive {
		args = append(args, "-it")
	}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		args = append(args, "--env", k+"="+env[k])
	}
	args = append(args, name)
	args = append(args, cmd...)
	return args
}

func RunExec(cfg *config.Config, role config.Role, name string, interactive, detach bool, env map[string]string, cmd []string) []string {
	args := []string{"docker", "run"}
	if interactive {
		args = append(args, "-it")
	}
	if detach {
		args = append(args, "--detach")
	} else {
		args = append(args, "--rm")
	}
	args = append(args, "--name", name, "--network", cfg.Network)
	for _, k := range slices.Sorted(maps.Keys(role.Env.Clear)) {
		args = append(args, "--env", k+"="+role.Env.Clear[k])
	}
	args = append(args, "--env-file", role.SecretsFile(cfg))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		args = append(args, "--env", k+"="+env[k])
	}
	args = append(args, cfg.LoggingArgs(role)...)
	args = append(args, cfg.VolumeArgs()...)
	args = append(args, optionArgs(role)...)
	args = append(args, cfg.AbsoluteImage())
	args = append(args, cmd...)
	return args
}

func filterArgs(cfg *config.Config, role *config.Role) []string {
	args := []string{"--filter", "label=service=" + cfg.Service, "--filter", "label=destination=" + cfg.Destination}
	if role != nil {
		args = append(args, "--filter", "label=role="+role.Name)
	}
	return args
}

func RunningFilter() []string {
	return []string{"--filter", "status=running", "--filter", "status=restarting"}
}

func ListRunningNames(cfg *config.Config, role *config.Role) []string {
	args := []string{"docker", "ps", "--format", "{{.Names}}"}
	args = append(args, filterArgs(cfg, role)...)
	args = append(args, RunningFilter()...)
	return args
}

func ListContainerStates(cfg *config.Config, role *config.Role) []string {
	args := []string{"docker", "ps", "-a", "--format", "{{.Names}}\t{{.State}}"}
	args = append(args, filterArgs(cfg, role)...)
	return args
}

func ListStoppedIDs(cfg *config.Config) []string {
	return []string{
		"docker", "ps", "-q", "-a",
		"--filter", "label=service=" + cfg.Service,
		"--filter", "status=created",
		"--filter", "status=exited",
		"--filter", "status=dead",
	}
}

func PruneAppContainers(cfg *config.Config, role config.Role) []string {
	args := []string{"docker", "container", "prune", "--force"}
	return append(args, filterArgs(cfg, &role)...)
}

func ContainerIDs(cfg *config.Config) []string {
	args := []string{"docker", "ps", "-q", "-a"}
	return append(args, filterArgs(cfg, nil)...)
}

func PruneDanglingImages(service string) []string {
	return []string{"docker", "image", "prune", "--force", "--filter", "label=service=" + service}
}

func ImageLS(service string) []string {
	return []string{"docker", "image", "ls", "--filter", "label=service=" + service, "--format", "{{.ID}} {{.Repository}}:{{.Tag}}"}
}

func ContainerImages(service string) []string {
	return []string{"docker", "container", "ls", "-a", "--format", "{{.Image}}", "--filter", "label=service=" + service}
}

func InspectProxyImage() []string {
	return []string{"docker", "inspect", config.ProxyContainerName, "--format", "{{.Config.Image}}"}
}

func InspectProxyState(cfg *config.Config) []string {
	return []string{
		"docker", "inspect", config.ProxyContainerName,
		"--format", `{{.Config.Image}}	{{.State.Running}}	{{if .NetworkSettings.Networks}}{{if index .NetworkSettings.Networks "` + cfg.Network + `"}}1{{end}}{{end}}`,
	}
}

func ProxyInfo() []string {
	return []string{"docker", "ps", "--filter", "name=^" + config.ProxyContainerName + "$"}
}

func ProxyLogs(timestamps bool, since string, lines int, follow bool) []string {
	return Logs(config.ProxyContainerName, timestamps, since, lines, follow)
}

func StartProxy() []string {
	return []string{"docker", "container", "start", config.ProxyContainerName}
}

func StopProxy() []string {
	return []string{"docker", "container", "stop", config.ProxyContainerName}
}

func RemoveProxy() []string {
	return []string{"docker", "container", "rm", config.ProxyContainerName}
}

func Mkdir(p string) []string {
	return []string{"mkdir", "-p", p}
}

func Rm(p string) []string {
	return []string{"rm", "-r", p}
}

func AppDirectoryCount(dir string) []string {
	quotedDir := shell.Quote(dir)
	return []string{"sh", "-c",
		"if test -d " + quotedDir + "; then find " + quotedDir + " -mindepth 1 -maxdepth 1 -type d -print | wc -l; else echo 0; fi",
	}
}

func ProxyDeploy(cfg *config.Config, role config.Role, targetID string) []string {
	p := role.Proxy
	if p == nil {
		p = &cfg.Proxy
	}
	args := []string{
		"docker", "exec", config.ProxyContainerName, "gamal", "proxyd", "deploy",
		role.ContainerPrefix(cfg),
		"--target=" + targetID + ":" + strconv.Itoa(p.AppPort),
	}
	for _, h := range p.Hosts {
		args = append(args, "--host="+h)
	}
	if p.SSL {
		args = append(args, "--tls")
	}
	args = append(args, "--deploy-timeout="+seconds(cfg.DeployTimeout))
	args = append(args, "--drain-timeout="+seconds(cfg.DrainTimeout))
	if p.HealthInterval != nil {
		args = append(args, "--health-check-interval="+seconds(*p.HealthInterval))
	}
	if p.HealthTimeout != nil {
		args = append(args, "--health-check-timeout="+seconds(*p.HealthTimeout))
	}
	if p.HealthPath != "" {
		args = append(args, "--health-check-path="+p.HealthPath)
	}
	if p.ResponseTimeout != nil {
		args = append(args, "--target-timeout="+seconds(*p.ResponseTimeout))
	}
	args = append(args, boolFlag("buffer-requests", p.BufferRequests)...)
	args = append(args, boolFlag("buffer-responses", p.BufferResponses)...)
	if p.BufferMemory != "" {
		args = append(args, "--buffer-memory="+p.BufferMemory)
	}
	if p.MaxRequestBody != "" {
		args = append(args, "--max-request-body="+p.MaxRequestBody)
	}
	if p.MaxResponseBody != "" {
		args = append(args, "--max-response-body="+p.MaxResponseBody)
	}
	for _, pp := range p.PathPrefixes {
		args = append(args, "--path-prefix="+pp)
	}
	if p.StripPathPrefix != nil {
		args = append(args, boolFlag("strip-path-prefix", *p.StripPathPrefix)...)
	}
	if p.ForwardHeaders != nil {
		args = append(args, boolFlag("forward-headers", *p.ForwardHeaders)...)
	}
	if p.SSLRedirect != nil {
		args = append(args, boolFlag("tls-redirect", *p.SSLRedirect)...)
	}
	for _, h := range p.LogRequestHdrs {
		args = append(args, "--log-request-header="+h)
	}
	for _, h := range p.LogResponseHdrs {
		args = append(args, "--log-response-header="+h)
	}
	return args
}

func ProxyRemove(cfg *config.Config, role config.Role) []string {
	return []string{"docker", "exec", config.ProxyContainerName, "gamal", "proxyd", "remove", role.ContainerPrefix(cfg)}
}

func ProxyResume(cfg *config.Config, role config.Role) []string {
	return []string{"docker", "exec", config.ProxyContainerName, "gamal", "proxyd", "resume", role.ContainerPrefix(cfg)}
}

func ProxyStop(cfg *config.Config, role config.Role, drain string, message string) []string {
	args := []string{"docker", "exec", config.ProxyContainerName, "gamal", "proxyd", "stop", role.ContainerPrefix(cfg)}
	if drain != "" {
		args = append(args, "--drain-timeout="+drain)
	}
	if message != "" {
		args = append(args, "--message="+message)
	}
	return args
}

// ProxyImageID prints the ID of this release's proxy image, or nothing when the host lacks it.
func ProxyImageID() []string {
	return []string{"docker", "image", "ls", "--quiet", config.ProxyImage()}
}

// ProxyBuildImage builds the proxy image from a build context on standard input.
func ProxyBuildImage() []string {
	return []string{"docker", "build", "--quiet", "--tag", config.ProxyImage(), "-"}
}

// EnsureNetwork creates the shared Docker network unless it exists.
func EnsureNetwork(cfg *config.Config) string {
	name := shell.Quote(cfg.Network)
	return "docker network inspect " + name + " >/dev/null 2>&1 || docker network create " + name
}

// ProxyRun starts the proxy container. It runs as the deploying user, so its state,
// certificates and logs are plain files of that user on the host: readable without Docker and
// kept when the container is replaced. Extra `docker run` options, such as the ports to
// publish, come from the options file in the proxy directory.
func ProxyRun(cfg *config.Config) string {
	optsDefault := fmt.Sprintf("--publish %d:%d --publish %d:%d --log-opt max-size=%s",
		config.DefaultHTTPPort, config.DefaultHTTPPort,
		config.DefaultHTTPSPort, config.DefaultHTTPSPort,
		config.DefaultLogMaxSize)
	data, logs := hostPath(cfg.ProxyDataDir()), hostPath(cfg.ProxyLogsDir())
	return "mkdir -p -m 700 " + data + " " + logs + " && " + strings.Join([]string{
		"echo",
		"$(cat " + path.Join(cfg.ProxyHostDir(), "options") + " 2>/dev/null || echo " + shell.Quote(optsDefault) + ")",
		config.ProxyImage(),
		"| xargs docker run --name", config.ProxyContainerName,
		"--network", cfg.Network,
		"--detach",
		"--restart", "unless-stopped",
		"--user", `"$(id -u):$(id -g)"`,
		"--label", "service=" + config.ProxyContainerName,
		"--volume", data + ":/data",
		"--volume", logs + ":/var/log/gamal-proxy",
	}, " ")
}

// hostPath is a shell word for a path on the host; relative paths start at the home directory,
// where remote commands run.
func hostPath(p string) string {
	if path.IsAbs(p) {
		return shell.Quote(p)
	}
	return `"$PWD"/` + shell.Quote(p)
}

func ProxyStartOrRun(cfg *config.Config) string {
	return "docker container start " + config.ProxyContainerName + " || " + ProxyRun(cfg)
}

func SetupLocalRegistry(port int) []string {
	return []string{"sh", "-c",
		fmt.Sprintf("docker start gamal-registry || docker run --detach -p 127.0.0.1:%d:5000 --name gamal-registry registry:3", port),
	}
}

func AcquireLock(dir, detailsB64 string) string {
	quotedDir := shell.Quote(dir)
	var b strings.Builder
	if parent := path.Dir(dir); parent != "" && parent != "." {
		b.WriteString("mkdir -p ")
		b.WriteString(shell.Quote(parent))
		b.WriteString(" && ")
	}
	b.WriteString("{ mkdir ")
	b.WriteString(quotedDir)
	b.WriteString(" || { test -d ")
	b.WriteString(quotedDir)
	b.WriteString(" && exit ")
	b.WriteString(strconv.Itoa(LockHeldExitCode))
	b.WriteString("; exit 1; }; } && printf '%s\\n' ")
	b.WriteString(shell.Quote(detailsB64))
	b.WriteString(" > ")
	b.WriteString(shell.Quote(path.Join(dir, "details")))
	return b.String()
}

func ReleaseLock(dir string) []string {
	return []string{"sh", "-c",
		"test -d " + shell.Quote(dir) + " || exit " + strconv.Itoa(LockMissingExitCode) + "; " +
			"rm -f " + shell.Quote(path.Join(dir, "details")) + " && rmdir " + shell.Quote(dir),
	}
}

func LockStatus(dir string) []string {
	return []string{"sh", "-c",
		"test -d " + shell.Quote(dir) + " || exit " + strconv.Itoa(LockMissingExitCode) + "; " +
			"base64 -d < " + shell.Quote(path.Join(dir, "details")),
	}
}
