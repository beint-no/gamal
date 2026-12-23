package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/shell"
)

type Command struct {
	Argv        []string
	Script      string
	Dir         string
	Env         []string
	Stdin       io.Reader
	IgnoreError bool
}

type Executor interface {
	Run(ctx context.Context, host string, cmd Command) error
	Capture(ctx context.Context, host string, cmd Command) (string, error)
	// Upload creates parent directories and applies mode even if dest exists.
	Upload(ctx context.Context, host, dest, contents string, mode os.FileMode) error
	// Append creates parent directories and appends a line to dest.
	Append(ctx context.Context, host, dest, line string) error
	Stream(ctx context.Context, host string, cmd Command, stdout, stderr io.Writer) error
	Interactive(ctx context.Context, host string, cmd Command) error
	IsLocal(host string) bool
	Close() error
}

type Options struct {
	SSH             config.SSH
	DryRun          bool
	Logf            func(string, ...any)
	ForceLocalHosts []string
}

type Manager struct {
	opt          Options
	home         string
	control      string
	controlOnce  sync.Once
	controlErr   error
	localIPsOnce sync.Once
	localIPs     map[string]struct{}
	mu           sync.Mutex
	opened       map[string]struct{}
}

func New(opt Options) (*Manager, error) {
	home := os.Getenv("HOME")
	if home == "" {
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = filepath.Join(home, ".cache")
	}
	return &Manager{
		opt:     opt,
		home:    home,
		control: filepath.Join(cache, "gamal", "ssh"),
		opened:  map[string]struct{}{},
	}, nil
}

func (m *Manager) IsLocal(host string) bool {
	if host == "" || host == "local" || host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	m.localIPsOnce.Do(func() {
		m.localIPs = localIPs()
		for _, h := range m.opt.ForceLocalHosts {
			m.localIPs[h] = struct{}{}
		}
		if os.Getenv("GAMAL_FORCE_LOCAL") == "1" {
			m.localIPs["*"] = struct{}{}
		}
	})
	if _, ok := m.localIPs["*"]; ok {
		return true
	}
	_, ok := m.localIPs[host]
	return ok
}

func (m *Manager) ensureControlDir() error {
	m.controlOnce.Do(func() {
		m.controlErr = os.MkdirAll(m.control, 0o700)
	})
	return m.controlErr
}

func (m *Manager) localPath(dest string) string {
	if filepath.IsAbs(dest) {
		return dest
	}
	return filepath.Join(m.home, dest)
}

func (m *Manager) logf(format string, args ...any) {
	if m.opt.Logf != nil {
		m.opt.Logf(format, args...)
	}
}

func (m *Manager) Run(ctx context.Context, host string, cmd Command) error {
	_, err := m.run(ctx, host, cmd, false, nil, nil)
	return err
}

func (m *Manager) Capture(ctx context.Context, host string, cmd Command) (string, error) {
	if m.opt.DryRun {
		script := cmd.Script
		if script == "" {
			script = shell.Join(cmd.Argv)
		}
		m.logf("%s", script)
		return "dry-run", nil
	}
	var stdout bytes.Buffer
	_, err := m.run(ctx, host, cmd, false, &stdout, nil)
	return strings.TrimSpace(stdout.String()), err
}

func (m *Manager) Stream(ctx context.Context, host string, cmd Command, stdout, stderr io.Writer) error {
	_, err := m.run(ctx, host, cmd, false, stdout, stderr)
	return err
}

func (m *Manager) Interactive(ctx context.Context, host string, cmd Command) error {
	_, err := m.run(ctx, host, cmd, true, os.Stdout, os.Stderr)
	return err
}

func (m *Manager) Upload(ctx context.Context, host, dest, contents string, mode os.FileMode) error {
	if m.opt.DryRun {
		m.logf("upload %s (%d bytes, mode %o)", dest, len(contents), mode)
		return nil
	}
	if m.IsLocal(host) {
		p := m.localPath(dest)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		// WriteFile only applies mode when creating a file. Secret files may
		// already exist with broader permissions from an older deployment.
		if err := os.Chmod(p, mode); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.WriteFile(p, []byte(contents), mode); err != nil {
			return err
		}
		return os.Chmod(p, mode)
	}
	dir := filepath.Dir(dest)
	// Contents may be secret: create the file private, and make an existing one so before writing.
	quoted := shell.Quote(dest)
	script := fmt.Sprintf("mkdir -p %s && (umask 077 && : >> %s && chmod 600 %s && cat > %s) && chmod %o %s",
		shell.Quote(dir), quoted, quoted, quoted, mode, quoted)
	return m.Run(ctx, host, Command{Script: script, Stdin: strings.NewReader(contents)})
}

func (m *Manager) Append(ctx context.Context, host, dest, line string) error {
	if m.opt.DryRun {
		m.logf("append %s", dest)
		return nil
	}
	if m.IsLocal(host) {
		p := m.localPath(dest)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = f.WriteString(line + "\n")
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		return err
	}
	script := "mkdir -p " + shell.Quote(filepath.Dir(dest)) + " && printf '%s\\n' " + shell.Quote(line) + " >> " + shell.Quote(dest)
	return m.Run(ctx, host, Command{Script: script})
}

func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	for host := range m.opened {
		args := m.sshBase()
		args = append(args, "-O", "exit")
		args = append(args, m.sshDestination(host)...)
		c := exec.Command("ssh", args...)
		if err := c.Run(); err != nil {
			errs = append(errs, fmt.Errorf("close SSH connection to %s: %w", host, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) run(ctx context.Context, host string, cmd Command, tty bool, stdout, stderr io.Writer) (int, error) {
	if m.opt.DryRun {
		script := cmd.Script
		if script == "" {
			script = shell.Join(cmd.Argv)
		}
		m.logf("%s", script)
		return 0, nil
	}
	if m.IsLocal(host) {
		return m.runLocal(ctx, cmd, tty, stdout, stderr)
	}
	return m.runSSH(ctx, host, cmd, tty, stdout, stderr)
}

func (m *Manager) runLocal(ctx context.Context, cmd Command, tty bool, stdout, stderr io.Writer) (int, error) {
	var c *exec.Cmd
	if len(cmd.Argv) > 0 && cmd.Script == "" {
		c = exec.CommandContext(ctx, cmd.Argv[0], cmd.Argv[1:]...)
	} else {
		script := cmd.Script
		if script == "" {
			script = shell.Join(cmd.Argv)
		}
		c = exec.CommandContext(ctx, "sh", "-c", script)
	}
	c.Dir = cmd.Dir
	if c.Dir == "" {
		c.Dir = m.home
	}
	if len(cmd.Env) > 0 {
		c.Env = append(os.Environ(), cmd.Env...)
	}
	c.Stdin = cmd.Stdin
	if c.Stdin == nil && tty {
		c.Stdin = os.Stdin
	}
	c.Stdout = stdout
	c.Stderr = stderr
	if stdout == nil {
		c.Stdout = os.Stdout
	}
	if stderr == nil {
		c.Stderr = os.Stderr
	}
	err := c.Run()
	if err != nil && cmd.IgnoreError {
		return exitCode(err), nil
	}
	return exitCode(err), err
}

func (m *Manager) runSSH(ctx context.Context, host string, cmd Command, tty bool, stdout, stderr io.Writer) (int, error) {
	if err := m.ensureControlDir(); err != nil {
		return 1, err
	}
	m.mu.Lock()
	m.opened[host] = struct{}{}
	m.mu.Unlock()

	args := m.sshBase()
	if tty {
		args = append(args, "-tt")
	} else {
		args = append(args, "-T", "-o", "BatchMode=yes")
	}
	args = append(args, m.sshDestination(host)...)

	script := cmd.Script
	if script == "" {
		script = shell.Join(cmd.Argv)
	}
	args = append(args, "--", script)

	c := exec.CommandContext(ctx, "ssh", args...)
	c.Stdin = cmd.Stdin
	if c.Stdin == nil && tty {
		c.Stdin = os.Stdin
	}
	c.Stdout = stdout
	c.Stderr = stderr
	if stdout == nil {
		c.Stdout = os.Stdout
	}
	if stderr == nil {
		c.Stderr = os.Stderr
	}
	err := c.Run()
	if err != nil && cmd.IgnoreError {
		return exitCode(err), nil
	}
	return exitCode(err), err
}

func (m *Manager) sshDestination(host string) []string {
	return []string{"-p", strconv.Itoa(m.opt.SSH.Port), "-l", m.opt.SSH.User, host}
}

func (m *Manager) sshBase() []string {
	args := []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + filepath.Join(m.control, "%C"),
		"-o", "ControlPersist=60s",
		"-o", "ServerAliveInterval=30",
		"-o", "ConnectTimeout=10",
		"-o", "StrictHostKeyChecking=accept-new",
	}
	if m.opt.SSH.ForwardAgent {
		args = append(args, "-A")
	}
	for _, k := range m.opt.SSH.Keys {
		args = append(args, "-i", k)
	}
	if m.opt.SSH.KeysOnly {
		args = append(args, "-o", "IdentitiesOnly=yes")
	}
	if m.opt.SSH.Proxy != "" {
		jump := m.opt.SSH.Proxy
		if !strings.Contains(jump, "@") {
			jump = "root@" + jump
		}
		args = append(args, "-J", jump)
	}
	if m.opt.SSH.ProxyCommand != "" {
		args = append(args, "-o", "ProxyCommand="+m.opt.SSH.ProxyCommand)
	}
	switch t := m.opt.SSH.Config.(type) {
	case bool:
		if !t {
			args = append(args, "-F", "/dev/null")
		}
	case string:
		if t != "" {
			args = append(args, "-F", t)
		}
	case []any:
		for _, f := range t {
			args = append(args, "-F", fmt.Sprint(f))
		}
	}
	return args
}

func localIPs() map[string]struct{} {
	out := map[string]struct{}{
		"localhost": {},
		"127.0.0.1": {},
		"::1":       {},
	}
	ifaces, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range ifaces {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		out[ipnet.IP.String()] = struct{}{}
	}
	return out
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return ee.ExitCode()
	}
	return 1
}
