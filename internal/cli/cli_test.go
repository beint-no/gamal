package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCLIExecuteParsing(t *testing.T) {
	t.Run("persistent flags before and after subcommands", func(t *testing.T) {
		var dest, ver string
		var skipHooks, skipPush bool
		var gotArgs []string
		root := &command{
			use: "gamal",
			persistent: []flagDef{
				stringFlag(&dest, "destination", "d", "", "dest"),
				stringFlag(&ver, "version", "", "", "ver"),
				boolFlag(&skipHooks, "skip-hooks", "H", "skip hooks"),
			},
			subcmds: []*command{
				{
					use: "deploy",
					flags: []flagDef{
						boolFlag(&skipPush, "skip-push", "P", "skip push"),
					},
					run: func(_ context.Context, args []string) error {
						gotArgs = args
						return nil
					},
				},
			},
		}
		err := root.execute(context.Background(), []string{"-d", "staging", "deploy", "-HP", "--version=abc123"}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		if dest != "staging" || ver != "abc123" || !skipHooks || !skipPush || len(gotArgs) != 0 {
			t.Fatalf("got dest=%q ver=%q skipHooks=%v skipPush=%v args=%v", dest, ver, skipHooks, skipPush, gotArgs)
		}
	})

	t.Run("stopFlagsAtArg preserves target command flags", func(t *testing.T) {
		var interactive, reuse bool
		var envs []string
		var gotArgs []string
		root := &command{
			use: "gamal",
			subcmds: []*command{
				{
					use: "app",
					subcmds: []*command{
						{
							use:            "exec [cmd...]",
							minArgs:        1,
							maxArgs:        -1,
							stopFlagsAtArg: true,
							flags: []flagDef{
								boolFlag(&interactive, "interactive", "i", "tty"),
								boolFlag(&reuse, "reuse", "", "reuse"),
								stringSliceFlag(&envs, "env", "e", "env"),
							},
							run: func(_ context.Context, args []string) error {
								gotArgs = args
								return nil
							},
						},
					},
				},
			},
		}
		err := root.execute(context.Background(), []string{"app", "exec", "-i", "--reuse", "-e", "A=1", "-eB=2", "ls", "-la", "/tmp"}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		if !interactive || !reuse || !slices.Equal(envs, []string{"A=1", "B=2"}) {
			t.Fatalf("flags interactive=%v reuse=%v envs=%v", interactive, reuse, envs)
		}
		if !slices.Equal(gotArgs, []string{"ls", "-la", "/tmp"}) {
			t.Fatalf("args %v", gotArgs)
		}
	})

	t.Run("double dash stops flag parsing", func(t *testing.T) {
		var gotArgs []string
		root := &command{
			use: "gamal",
			subcmds: []*command{
				{
					use:     "exec",
					minArgs: 1,
					maxArgs: -1,
					run: func(_ context.Context, args []string) error {
						gotArgs = args
						return nil
					},
				},
			},
		}
		if err := root.execute(context.Background(), []string{"exec", "--", "--help", "-v"}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(gotArgs, []string{"--help", "-v"}) {
			t.Fatalf("args %v", gotArgs)
		}
	})

	t.Run("exact arg validation", func(t *testing.T) {
		root := &command{
			use: "gamal",
			subcmds: []*command{
				{use: "rollback VERSION", minArgs: 1, maxArgs: 1, run: func(context.Context, []string) error { return nil }},
			},
		}
		if err := root.execute(context.Background(), []string{"rollback"}, &bytes.Buffer{}); err == nil {
			t.Fatal("expected error for missing arg")
		}
		if err := root.execute(context.Background(), []string{"rollback", "v1", "v2"}, &bytes.Buffer{}); err == nil {
			t.Fatal("expected error for extra arg")
		}
		if err := root.execute(context.Background(), []string{"rollback", "v1"}, &bytes.Buffer{}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("unknown command and unknown flag errors", func(t *testing.T) {
		f := &flags{Out: &bytes.Buffer{}}
		root := f.rootCommand()
		if err := root.execute(context.Background(), []string{"nope"}, f.Out); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("unexpected error: %v", err)
		}
		if err := root.execute(context.Background(), []string{"deploy", "--bogus"}, f.Out); err == nil || !strings.Contains(err.Error(), "unknown flag") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("help and version commands", func(t *testing.T) {
		var buf bytes.Buffer
		f := &flags{Out: &buf}
		root := f.rootCommand()
		if err := root.execute(context.Background(), []string{"help", "deploy"}, &buf); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), "gamal deploy [flags]") || !strings.Contains(buf.String(), "--skip-push") {
			t.Fatalf("unexpected help output:\n%s", buf.String())
		}

		buf.Reset()
		if err := root.execute(context.Background(), []string{"version", "--json"}, &buf); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), `"gamal":"`) {
			t.Fatalf("unexpected version json:\n%s", buf.String())
		}
	})
}

func TestBuildDetailsRunsLocally(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "deploy.yml")
	cfgBody := `service: app
servers:
  web:
    - 198.51.100.1
ssh:
  user: deploy
  config: false
`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}

	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dockerStub := `#!/bin/sh
if [ "$1" = "buildx" ] && [ "$2" = "ls" ]; then
  echo "default * docker"
  exit 0
fi
echo "unexpected docker args: $*" >&2
exit 1
`
	sshStub := `#!/bin/sh
echo "unexpected ssh call: $*" >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(dockerStub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "ssh"), []byte(sshStub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var buf bytes.Buffer
	f := &flags{Out: &buf}
	root := f.rootCommand()
	if err := root.execute(context.Background(), []string{"-c", cfgPath, "--version", "v1", "build", "details"}, &buf); err != nil {
		t.Fatalf("build details failed: %v", err)
	}
	if !strings.Contains(buf.String(), "default * docker") {
		t.Fatalf("expected local buildx ls output, got %q", buf.String())
	}
}
