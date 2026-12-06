package proxy

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/beint-no/gamal/internal/version"
)

const usage = `gamal proxyd is gamal-proxy, the reverse proxy in front of the apps gamal deploys.
gamal runs it in the gamal-proxy container and sends it these commands.

Usage:
  gamal proxyd run                      Run the server
  gamal proxyd deploy <service> ...     Route a service to a new target once it is healthy
  gamal proxyd remove <service>         Remove a service
  gamal proxyd stop <service> ...       Answer 503 for a service
  gamal proxyd resume <service>         Resume a stopped service
  gamal proxyd list [--json]            List services

Run a command with --help for its flags.
`

// Main runs the proxy command line and returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch command, rest := args[0], args[1:]; command {
	case "run":
		err = runCommand(rest, stdout, stderr)
	case "deploy":
		err = deployCommand(rest, stderr)
	case "remove":
		err = serviceCommand("remove", rest, stderr)
	case "resume":
		err = serviceCommand("resume", rest, stderr)
	case "stop":
		err = serviceCommand("stop", rest, stderr)
	case "list":
		err = listCommand(rest, stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
	default:
		err = fmt.Errorf("unknown command %q: gamal proxyd has run, deploy, remove, stop, resume and list", command)
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 1
	}
	return 0
}

func runCommand(args []string, stdout, stderr io.Writer) error {
	var cfg Config
	fs := newFlagSet("run", stderr)
	debug := fs.Bool("debug", false, "Include debugging logs")
	fs.StringVar(&cfg.Bind, "bind", "", "Address to listen on (default all)")
	fs.IntVar(&cfg.HTTPPort, "http-port", 80, "Port to serve HTTP traffic on")
	fs.IntVar(&cfg.HTTPSPort, "https-port", 443, "Port to serve HTTPS traffic on")
	fs.StringVar(&cfg.DataDir, "data-dir", dataDir(), "Directory for the state file, certificates and control socket")
	logDir := fs.String("log-dir", "", "Directory for one log file per day (default: log to standard output)")
	logRetention := fs.Int("log-retention", 14, "Days to keep log files")
	fs.StringVar(&cfg.ACMEDirectory, "acme-directory", "", "ACME directory URL (default Let's Encrypt)")
	fs.DurationVar(&cfg.ReadHeaderTimeout, "read-header-timeout", 10*time.Second, "Maximum time for a client to send request headers or complete a TLS handshake")
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", 60*time.Second, "Maximum time to keep an idle connection open")
	fs.DurationVar(&cfg.RequestBodyTimeout, "request-body-timeout", 60*time.Second, "Maximum time to wait for more of a request body")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	// With a log directory, requests go to the day's file only, and everything else (starts,
	// deploys, errors: a few lines a day) goes there and to standard output.
	events := stdout
	cfg.LogOutput = stdout
	if *logDir != "" {
		files, err := openDayLog(*logDir, *logRetention)
		if err != nil {
			return err
		}
		defer files.Close()
		cfg.LogOutput = files
		events = io.MultiWriter(stdout, files)
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(events, &slog.HandlerOptions{Level: level})))
	slog.Info("Starting gamal-proxy", "version", version.Version)

	server := NewServer(cfg)
	if err := server.Start(); err != nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	<-signals
	server.Stop()
	return nil
}

func deployCommand(args []string, stderr io.Writer) error {
	a, err := parseDeploy(args, stderr)
	if err != nil {
		return err
	}
	_, err = call(controlSocket(dataDir()), "deploy", a)
	return err
}

// parseDeploy reads the flags of `gamal proxyd deploy`, as gamal passes them.
func parseDeploy(args []string, stderr io.Writer) (DeployArgs, error) {
	var a DeployArgs
	var hosts stringList
	o := &a.TargetOptions
	fs := newFlagSet("deploy", stderr)
	fs.StringVar(&a.Target, "target", "", "Target host to deploy, as host:port")
	fs.Var(&hosts, "host", "Host to serve this target on; repeat for more (none serves every other host)")
	fs.BoolVar(&a.TLS, "tls", false, "Serve HTTPS with a Let's Encrypt certificate (requires a host)")
	fs.BoolVar(&a.TLSRedirect, "tls-redirect", true, "Redirect HTTP traffic to HTTPS")
	fs.DurationVar(&a.DeployTimeout, "deploy-timeout", 30*time.Second, "Maximum time to wait for the new target to become healthy")
	fs.DurationVar(&a.DrainTimeout, "drain-timeout", 30*time.Second, "Maximum time to let requests on the old target finish")
	fs.DurationVar(&o.HealthCheckInterval, "health-check-interval", defaultHealthCheckInterval, "Interval between health checks")
	fs.DurationVar(&o.HealthCheckTimeout, "health-check-timeout", defaultHealthCheckTimeout, "Time each health check must complete in")
	fs.StringVar(&o.HealthCheckPath, "health-check-path", defaultHealthCheckPath, "Path to check for health")
	fs.DurationVar(&o.ResponseTimeout, "target-timeout", defaultTargetTimeout, "Maximum time to wait for the target to start responding")
	fs.BoolVar(&o.BufferRequests, "buffer-requests", false, "Read requests in full before forwarding them")
	fs.BoolVar(&o.BufferResponses, "buffer-responses", false, "Read responses in full before sending them")
	fs.Int64Var(&o.MaxMemoryBufferSize, "buffer-memory", defaultMaxMemoryBufferSize, "Bytes of a buffered body kept in memory; the rest goes to disk")
	fs.Int64Var(&o.MaxRequestBodySize, "max-request-body", 0, "Maximum request body in bytes when buffering (0 is unlimited)")
	fs.Int64Var(&o.MaxResponseBodySize, "max-response-body", 0, "Maximum response body in bytes when buffering (0 is unlimited)")
	fs.BoolVar(&o.ForwardHeaders, "forward-headers", false, "Forward X-Forwarded headers from the client (default true without TLS)")
	fs.Var((*stringList)(&o.LogRequestHeaders), "log-request-header", "Additional request header to log; repeat for more")
	fs.Var((*stringList)(&o.LogResponseHeaders), "log-response-header", "Additional response header to log; repeat for more")

	service, err := parseService(fs, args)
	if err != nil {
		return a, err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case a.Target == "":
		return a, errors.New("--target is required")
	case strings.Contains(a.Target, ","):
		return a, errors.New("gamal-proxy supports one target per service")
	case set["max-request-body"] && !o.BufferRequests:
		return a, errors.New("max-request-body can only be set when request buffering is enabled")
	case set["max-response-body"] && !o.BufferResponses:
		return a, errors.New("max-response-body can only be set when response buffering is enabled")
	}
	if !set["forward-headers"] {
		o.ForwardHeaders = !a.TLS
	}
	a.Service = service
	a.Hosts = hosts
	return a, nil
}

func serviceCommand(command string, args []string, stderr io.Writer) error {
	var a serviceArgs
	fs := newFlagSet(command, stderr)
	if command == "stop" {
		fs.DurationVar(&a.DrainTimeout, "drain-timeout", 30*time.Second, "How long to let requests in flight finish")
		fs.StringVar(&a.Message, "message", "", "Message to show clients while stopped")
	}
	service, err := parseService(fs, args)
	if err != nil {
		return err
	}
	a.Service = service
	_, err = call(controlSocket(dataDir()), command, a)
	return err
}

func listCommand(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("list", stderr)
	asJSON := fs.Bool("json", false, "Output the list as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	out, err := call(controlSocket(dataDir()), "list", struct{}{})
	if err != nil {
		return err
	}
	var services map[string]ServiceDescription
	if err := json.Unmarshal(out, &services); err != nil {
		return err
	}
	if *asJSON {
		if err := json.MarshalWrite(stdout, services, jsontext.WithIndent("  "), json.Deterministic(true)); err != nil {
			return err
		}
		fmt.Fprintln(stdout)
		return nil
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "Service\tHost\tTarget\tState\tTLS")
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		s := services[name]
		tls := "no"
		if s.TLS {
			tls = "yes"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", name, strings.Join(s.Hosts, ","), s.Target, s.State, tls)
	}
	return table.Flush()
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("gamal proxyd "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parseService parses `<service> [flags]` or `[flags] <service>`.
func parseService(fs *flag.FlagSet, args []string) (string, error) {
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() == 0 {
		return "", errors.New("a service name is required")
	}
	service := fs.Arg(0)
	if err := fs.Parse(fs.Args()[1:]); err != nil {
		return "", err
	}
	if fs.NArg() > 0 {
		return "", fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return service, nil
}

// stringList is a repeatable flag that also accepts comma-separated values.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(value string) error {
	for _, v := range strings.Split(value, ",") {
		if v = strings.TrimSpace(v); v != "" {
			*l = append(*l, v)
		}
	}
	return nil
}

// dataDir is where the server keeps its control socket, for the commands that talk to it.
func dataDir() string {
	return cmp.Or(os.Getenv("GAMAL_PROXY_DATA"), "/data")
}
