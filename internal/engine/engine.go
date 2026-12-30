package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/beint-no/gamal/internal/color"
	"github.com/beint-no/gamal/internal/config"
	"github.com/beint-no/gamal/internal/docker"
	"github.com/beint-no/gamal/internal/gitinfo"
	"github.com/beint-no/gamal/internal/hooks"
	"github.com/beint-no/gamal/internal/remote"
	"github.com/beint-no/gamal/internal/version"
)

const (
	cleanupTimeout      = 30 * time.Second
	noDeployLockMessage = "There is no deploy lock"
)

type Options struct {
	SkipHooks        bool
	SkipPush         bool
	NoCache          bool
	DryRun           bool
	Verbose          bool
	Quiet            bool
	LockWait         bool
	LockWaitTimeout  time.Duration
	LockWaitInterval time.Duration
	Out              io.Writer
	Err              io.Writer
}

type Engine struct {
	Cfg            *config.Config
	Exec           remote.Executor
	Opt            Options
	holding        bool
	started        time.Time
	builtLocally   bool
	loginMu        sync.Mutex
	remoteLoggedIn bool
	performerOnce  sync.Once
	performer      string
	lockUserOnce   sync.Once
	lockUserName   string
	outMu          sync.Mutex
}

func New(cfg *config.Config, opt Options) (*Engine, error) {
	if opt.Out == nil {
		opt.Out = os.Stdout
	}
	if opt.Err == nil {
		opt.Err = os.Stderr
	}
	if opt.LockWaitTimeout == 0 {
		opt.LockWaitTimeout = 900 * time.Second
	}
	if opt.LockWaitInterval == 0 {
		opt.LockWaitInterval = 15 * time.Second
	}
	e := &Engine{Cfg: cfg, Opt: opt, started: time.Now()}
	ex, err := remote.New(remote.Options{
		SSH:    cfg.SSH,
		DryRun: opt.DryRun,
		Logf: func(format string, args ...any) {
			e.outMu.Lock()
			defer e.outMu.Unlock()
			fmt.Fprintf(e.Opt.Err, color.Dim("  "+format+"\n"), args...)
		},
	})
	if err != nil {
		return nil, err
	}
	e.Exec = ex
	return e, nil
}

func (e *Engine) Close() error { return e.Exec.Close() }

func (e *Engine) Step(format string, args ...any) {
	if e.Opt.Quiet {
		return
	}
	e.outMu.Lock()
	defer e.outMu.Unlock()
	fmt.Fprintln(e.Opt.Err, color.Magenta(fmt.Sprintf(format, args...)))
}

func (e *Engine) Info(format string, args ...any) {
	if e.Opt.Quiet {
		return
	}
	e.outMu.Lock()
	defer e.outMu.Unlock()
	fmt.Fprintf(e.Opt.Err, "  "+format+"\n", args...)
}

func (e *Engine) Hostf(host, format string, args ...any) {
	if e.Opt.Quiet {
		return
	}
	msg := fmt.Sprintf(format, args...)
	e.outMu.Lock()
	defer e.outMu.Unlock()
	fmt.Fprintf(e.Opt.Err, color.Dim("  [%s] %s\n"), host, msg)
}

func (e *Engine) hook(ctx context.Context, name string, extra map[string]string) error {
	if e.Opt.SkipHooks || !hooks.Exists(e.Cfg, name) {
		return nil
	}
	if e.Opt.DryRun {
		e.Info("hook %s", name)
		return nil
	}
	return hooks.Run(ctx, e.Cfg, name, e.performerName(), extra)
}

func (e *Engine) run(ctx context.Context, host string, argv []string) error {
	if e.Opt.Verbose {
		e.Hostf(hostLabel(e, host), "%s", strings.Join(argv, " "))
	}
	return e.Exec.Run(ctx, host, remote.Command{Argv: argv})
}

func (e *Engine) runScript(ctx context.Context, host, script string) error {
	if e.Opt.Verbose {
		e.Hostf(hostLabel(e, host), "%s", script)
	}
	return e.Exec.Run(ctx, host, remote.Command{Script: script})
}

func (e *Engine) capture(ctx context.Context, host string, argv []string) (string, error) {
	if e.Opt.Verbose {
		e.Hostf(hostLabel(e, host), "%s", strings.Join(argv, " "))
	}
	return e.Exec.Capture(ctx, host, remote.Command{Argv: argv})
}

func (e *Engine) captureIgnore(ctx context.Context, host string, argv []string) (string, error) {
	return e.Exec.Capture(ctx, host, remote.Command{Argv: argv, IgnoreError: true})
}

func (e *Engine) audit(ctx context.Context, host, message string) error {
	return e.Exec.Append(ctx, host, e.Cfg.AuditLog(), e.auditLine(message))
}

func (e *Engine) performerName() string {
	// A deploy can emit audit records and hooks across hosts concurrently.
	// Resolve Git identity once per engine instead of spawning git repeatedly.
	e.performerOnce.Do(func() {
		e.performer = gitinfo.Email(e.Cfg.Root)
		if e.performer == "" {
			e.performer = os.Getenv("USER")
		}
	})
	return e.performer
}

func (e *Engine) auditLine(message string) string {
	parts := []string{
		"[" + time.Now().UTC().Format(time.RFC3339) + "]",
		"[" + e.performerName() + "]",
	}
	if e.Cfg.Destination != "" {
		parts = append(parts, "["+e.Cfg.Destination+"]")
	}
	return strings.Join(parts, " ") + " " + message
}

func hostLabel(e *Engine, host string) string {
	if e.Exec.IsLocal(host) {
		return "local"
	}
	if host == "" {
		return "local"
	}
	return host
}

func (e *Engine) withLock(ctx context.Context, fn func() error) (err error) {
	if e.holding {
		return fn()
	}
	token := hexN(16)
	if err := e.acquireLock(ctx, token); err != nil {
		return err
	}
	e.holding = true
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		if releaseErr := e.releaseLock(releaseCtx, token); releaseErr != nil {
			if err == nil {
				err = fmt.Errorf("release deploy lock: %w", releaseErr)
			} else {
				e.Info("error releasing the deploy lock: %v", releaseErr)
			}
		}
		e.holding = false
	}()
	err = fn()
	return err
}

func (e *Engine) lockTimeout() time.Duration {
	if e.Cfg.LockTimeout > 0 {
		return e.Cfg.LockTimeout
	}
	return config.DefaultLockTO
}

func (e *Engine) acquireLock(ctx context.Context, token string) error {
	if e.Opt.LockWait {
		return e.acquireLockWait(ctx, token)
	}
	e.Step("Acquiring the deploy lock...")
	return e.tryLock(ctx, token)
}

func (e *Engine) acquireLockWait(ctx context.Context, token string) error {
	e.Step("Acquiring the deploy lock (waiting up to %s)...", e.Opt.LockWaitTimeout)
	deadline := time.Now().Add(e.Opt.LockWaitTimeout)
	shown := false
	retriedMissing := false
	for {
		err := e.runAcquireLock(ctx, "Automatic deploy lock", e.lockTimeout(), token)
		if err == nil {
			return nil
		}
		if !isLockHeld(err) {
			return err
		}
		if !shown {
			status, statusErr := e.LockStatus(ctx)
			if statusErr != nil {
				return statusErr
			}
			if status == noDeployLockMessage {
				if err := ctx.Err(); err != nil {
					return err
				}
				if !retriedMissing && time.Until(deadline) > 0 {
					retriedMissing = true
					continue
				}
			} else {
				fmt.Fprintln(e.Opt.Out, status)
				if !strings.Contains(status, "Message: Automatic deploy lock") {
					return fmt.Errorf("deploy lock is held manually; refusing to wait")
				}
				shown = true
			}
		}
		remain := time.Until(deadline)
		if remain <= 0 {
			return fmt.Errorf("timed out waiting for deploy lock")
		}
		e.Info("Retrying in %s (%s remaining)...", e.Opt.LockWaitInterval, remain.Round(time.Second))
		if err := sleepContext(ctx, min(e.Opt.LockWaitInterval, remain)); err != nil {
			return err
		}
	}
}

func (e *Engine) tryLock(ctx context.Context, token string) error {
	return e.acquireLockWithMessage(ctx, "Automatic deploy lock", e.lockTimeout(), token)
}

func (e *Engine) runAcquireLock(ctx context.Context, message string, ttl time.Duration, token string) error {
	host := e.Cfg.PrimaryHost()
	now := time.Now().UTC()
	details := fmt.Sprintf("Locked by: %s at %s\nVersion: %s\nMessage: %s",
		e.lockUser(), now.Format(time.RFC3339), e.Cfg.Version, message)
	if ttl > 0 {
		details += "\nExpires: " + now.Add(ttl).Format(time.RFC3339)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(details))
	return e.runScript(ctx, host, docker.AcquireLock(e.Cfg.LockDir(), b64, ttl, token))
}

func (e *Engine) acquireLockWithMessage(ctx context.Context, message string, ttl time.Duration, token string) error {
	err := e.runAcquireLock(ctx, message, ttl, token)
	if err != nil && isLockHeld(err) {
		status, _ := e.LockStatus(ctx)
		return fmt.Errorf("deploy lock already in place!\n%s", status)
	}
	return err
}

func (e *Engine) releaseLock(ctx context.Context, token string) error {
	e.Step("Releasing the deploy lock...")
	return e.run(ctx, e.Cfg.PrimaryHost(), docker.ReleaseOwnedLock(e.Cfg.LockDir(), token))
}

func (e *Engine) LockStatus(ctx context.Context) (string, error) {
	out, err := e.capture(ctx, e.Cfg.PrimaryHost(), docker.LockStatus(e.Cfg.LockDir()))
	if err != nil {
		if isLockMissing(err) {
			return noDeployLockMessage, nil
		}
		return "", err
	}
	return out, nil
}

func (e *Engine) LockAcquire(ctx context.Context, message string) error {
	return e.acquireLockWithMessage(ctx, message, 0, "")
}

func (e *Engine) LockRelease(ctx context.Context) error {
	err := e.run(ctx, e.Cfg.PrimaryHost(), docker.ReleaseLock(e.Cfg.LockDir()))
	if isLockMissing(err) {
		return fmt.Errorf("there is no deploy lock")
	}
	return err
}

func isLockHeld(err error) bool {
	if err == nil {
		return false
	}
	if hasExitCode(err, docker.LockHeldExitCode) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "cannot create directory") || strings.Contains(s, "File exists") || strings.Contains(s, "already in place")
}

func isLockMissing(err error) bool {
	if err == nil {
		return false
	}
	return hasExitCode(err, docker.LockMissingExitCode) || strings.Contains(err.Error(), "No such file or directory")
}

func hasExitCode(err error, code int) bool {
	exitErr, ok := errors.AsType[interface {
		error
		ExitCode() int
	}](err)
	return ok && exitErr.ExitCode() == code
}

func (e *Engine) lockUser() string {
	e.lockUserOnce.Do(func() {
		if n := gitinfo.UserName(e.Cfg.Root); n != "" {
			e.lockUserName = n
			return
		}
		if u := os.Getenv("USER"); u != "" {
			e.lockUserName = u
			return
		}
		e.lockUserName = "unknown"
	})
	return e.lockUserName
}

func (e *Engine) Finished() {
	if e.Opt.Quiet {
		return
	}
	e.outMu.Lock()
	defer e.outMu.Unlock()
	fmt.Fprintf(e.Opt.Err, "  Finished all in %.1f seconds\n", time.Since(e.started).Seconds())
}

func (e *Engine) PrintBanner() {
	if e.Opt.Quiet {
		return
	}
	e.outMu.Lock()
	defer e.outMu.Unlock()
	fmt.Fprintf(e.Opt.Err, "%s %s  %s\n", color.Bold("gamal"), version.Version, color.Dim(version.Runtime()))
}

func (e *Engine) preConnect(ctx context.Context) error {
	return e.hook(ctx, "pre-connect", map[string]string{
		"GAMAL_HOSTS": strings.Join(e.Cfg.Hosts(), ","),
		"GAMAL_LOCK":  fmt.Sprintf("%v", e.holding),
	})
}
