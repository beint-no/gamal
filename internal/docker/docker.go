package docker

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
	return []string{"docker", "container", "ls", "--all", "--filter", "name=^" + regexp.QuoteMeta(name) + "$", "--quiet"}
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

func ContainerName(id string) []string {
	return []string{"docker", "container", "inspect", "--format", "{{.Name}}", id}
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
	args := append([]string{"docker", "ps", "-q", "-a"}, filterArgs(cfg, nil)...)
	return append(args, "--filter", "status=created", "--filter", "status=exited", "--filter", "status=dead")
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

// ProxyList prints what the proxy routes where, as JSON.
func ProxyList() []string {
	return []string{"docker", "exec", config.ProxyContainerName, "gamal", "proxyd", "list", "--json"}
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
		"$(cat " + shell.Quote(path.Join(cfg.ProxyHostDir(), "options")) + " 2>/dev/null || echo " + shell.Quote(optsDefault) + ")",
		config.ProxyImage(),
		"| xargs docker run --name", config.ProxyContainerName,
		"--network", shell.Quote(cfg.Network),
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
	return "docker container start " + config.ProxyContainerName + " || { " + ProxyRun(cfg) + "; }"
}

func lockFlockPath(dir string) string {
	clean := path.Clean(dir)
	return path.Join(path.Dir(clean), "."+path.Base(clean)+".flock")
}

func lockRemoveFiles(clean string) string {
	return "rm -f " + strings.Join([]string{
		shell.Quote(path.Join(clean, "details")),
		shell.Quote(path.Join(clean, "expires")),
		shell.Quote(path.Join(clean, "token")),
		shell.Quote(path.Join(clean, "details.tmp")),
		shell.Quote(path.Join(clean, "expires.tmp")),
		shell.Quote(path.Join(clean, "token.tmp")),
	}, " ")
}

func withHostFlock(flockFile, body string) string {
	return "_gamal_lock() { " + body + "; }; " +
		"if command -v flock >/dev/null 2>&1; then " +
		"( flock 9 || exit 1; _gamal_lock ) 9>" + shell.Quote(flockFile) + "; " +
		"else _gamal_lock; fi"
}

func AcquireLock(dir, detailsB64 string, ttl time.Duration, token string) string {
	clean := path.Clean(dir)
	quotedDir := shell.Quote(clean)
	quotedDetails := shell.Quote(path.Join(clean, "details"))
	quotedExpires := shell.Quote(path.Join(clean, "expires"))
	quotedToken := shell.Quote(path.Join(clean, "token"))
	quotedDetailsTmp := shell.Quote(path.Join(clean, "details.tmp"))
	quotedExpiresTmp := shell.Quote(path.Join(clean, "expires.tmp"))
	quotedTokenTmp := shell.Quote(path.Join(clean, "token.tmp"))
	removeFiles := lockRemoveFiles(clean)

	var body strings.Builder
	body.WriteString("if ! mkdir " + quotedDir + " 2>/dev/null; then ")
	body.WriteString("test -d " + quotedDir + " || exit 1; ")
	body.WriteString("exp=; ")
	body.WriteString("if [ -r " + quotedExpires + " ]; then IFS= read -r exp < " + quotedExpires + " 2>/dev/null || exp=; fi; ")
	body.WriteString("case \"$exp\" in ''|*[!0-9]*) exp= ;; esac; ")
	body.WriteString("now=$(date +%s) || exit 1; ")
	body.WriteString("if [ -z \"$exp\" ] || [ \"$now\" -lt \"$exp\" ]; then exit " + strconv.Itoa(LockHeldExitCode) + "; fi; ")
	body.WriteString("( printf '  Replacing expired deploy lock:\\n' >&2; ")
	body.WriteString("if [ -r " + quotedDetails + " ]; then base64 -d < " + quotedDetails + " >&2 2>/dev/null; printf '\\n' >&2; fi ) || true; ")
	body.WriteString(removeFiles + " && rmdir " + quotedDir + " || exit 1; ")
	body.WriteString("mkdir " + quotedDir + " 2>/dev/null || { test -d " + quotedDir + " && exit " + strconv.Itoa(LockHeldExitCode) + "; exit 1; }; ")
	body.WriteString("fi; ")

	var writeMeta strings.Builder
	writeMeta.WriteString("printf '%s\\n' " + shell.Quote(detailsB64) + " > " + quotedDetailsTmp + " && mv " + quotedDetailsTmp + " " + quotedDetails)
	if token != "" {
		writeMeta.WriteString(" && printf '%s\\n' " + shell.Quote(token) + " > " + quotedTokenTmp + " && mv " + quotedTokenTmp + " " + quotedToken)
	}
	if ttl > 0 {
		ttlSec := int64((ttl + time.Second - 1) / time.Second)
		writeMeta.WriteString(" && now=$(date +%s) && printf '%s\\n' \"$((now + " + strconv.FormatInt(ttlSec, 10) + "))\" > " + quotedExpiresTmp + " && mv " + quotedExpiresTmp + " " + quotedExpires)
	}
	body.WriteString("{ " + writeMeta.String() + "; } || { " + removeFiles + "; rmdir " + quotedDir + " 2>/dev/null; exit 1; }")

	var b strings.Builder
	if parent := path.Dir(clean); parent != "" && parent != "." {
		b.WriteString("mkdir -p " + shell.Quote(parent) + " && ")
	}
	b.WriteString(withHostFlock(lockFlockPath(clean), body.String()))
	return b.String()
}

func ReleaseLock(dir string) []string {
	clean := path.Clean(dir)
	quotedDir := shell.Quote(clean)
	body := "test -d " + quotedDir + " || exit " + strconv.Itoa(LockMissingExitCode) + "; " +
		lockRemoveFiles(clean) + " && rmdir " + quotedDir
	script := "test -d " + quotedDir + " || exit " + strconv.Itoa(LockMissingExitCode) + "; " +
		withHostFlock(lockFlockPath(clean), body)
	return []string{"sh", "-c", script}
}

func ReleaseOwnedLock(dir, token string) []string {
	if token == "" {
		return ReleaseLock(dir)
	}
	clean := path.Clean(dir)
	quotedDir := shell.Quote(clean)
	quotedToken := shell.Quote(path.Join(clean, "token"))
	body := "test -d " + quotedDir + " || exit 0; " +
		"cur=; if [ -r " + quotedToken + " ]; then IFS= read -r cur < " + quotedToken + " 2>/dev/null || cur=; fi; " +
		"[ \"$cur\" = " + shell.Quote(token) + " ] || exit 0; " +
		lockRemoveFiles(clean) + " && rmdir " + quotedDir
	script := "test -d " + quotedDir + " || exit 0; " +
		withHostFlock(lockFlockPath(clean), body)
	return []string{"sh", "-c", script}
}

func LockStatus(dir string) []string {
	clean := path.Clean(dir)
	return []string{"sh", "-c",
		"test -d " + shell.Quote(clean) + " || exit " + strconv.Itoa(LockMissingExitCode) + "; " +
			"base64 -d < " + shell.Quote(path.Join(clean, "details")),
	}
}
