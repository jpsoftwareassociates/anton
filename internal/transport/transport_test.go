package transport

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFactoryAndOptionsValidation(t *testing.T) {
	local := NewLocal()
	if local.Type() != TypeLocal {
		t.Fatalf("NewLocal().Type() = %q, want %q", local.Type(), TypeLocal)
	}

	tx, err := New(Options{Type: TypeLocal})
	if err != nil {
		t.Fatalf("New(local) unexpected error: %v", err)
	}
	if tx.Type() != TypeLocal {
		t.Fatalf("New(local).Type() = %q, want %q", tx.Type(), TypeLocal)
	}

	tx, err = New(Options{Type: TypeSSH, Target: "runner@workstation"})
	if err != nil {
		t.Fatalf("New(ssh) unexpected error: %v", err)
	}
	if tx.Type() != TypeSSH {
		t.Fatalf("New(ssh).Type() = %q, want %q", tx.Type(), TypeSSH)
	}

	tx, err = New(Options{Type: TypeCloudflaredSSH, Host: "anchor.example.com", User: "runner"})
	if err != nil {
		t.Fatalf("New(cloudflared-ssh) unexpected error: %v", err)
	}
	if tx.Type() != TypeCloudflaredSSH {
		t.Fatalf("New(cloudflared-ssh).Type() = %q, want %q", tx.Type(), TypeCloudflaredSSH)
	}

	invalidCases := []struct {
		name string
		opts Options
	}{
		{name: "empty type", opts: Options{}},
		{name: "unknown type", opts: Options{Type: "http-agent"}},
		{name: "ssh missing target", opts: Options{Type: TypeSSH}},
		{name: "ssh blank target", opts: Options{Type: TypeSSH, Target: "   "}},
		{name: "ssh leading dash target", opts: Options{Type: TypeSSH, Target: "-oProxyCommand=evil"}},
		{name: "ssh whitespace in target", opts: Options{Type: TypeSSH, Target: "host name"}},
		{name: "ssh invalid user", opts: Options{Type: TypeSSH, Target: "host", User: "bad user"}},
		{name: "ssh negative timeout", opts: Options{Type: TypeSSH, Target: "host", ConnectTimeout: -1 * time.Second}},
		{name: "cloudflared missing host", opts: Options{Type: TypeCloudflaredSSH}},
		{name: "cloudflared leading dash host", opts: Options{Type: TypeCloudflaredSSH, Host: "-oBad"}},
		{name: "cloudflared space in host", opts: Options{Type: TypeCloudflaredSSH, Host: "a b.example.com"}},
		{name: "cloudflared shell metachar in host", opts: Options{Type: TypeCloudflaredSSH, Host: "a;rm -rf /"}},
		{name: "cloudflared invalid user", opts: Options{Type: TypeCloudflaredSSH, Host: "anchor.example.com", User: "u;id"}},
		{name: "cloudflared negative timeout", opts: Options{Type: TypeCloudflaredSSH, Host: "anchor.example.com", ConnectTimeout: -5 * time.Second}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.opts)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !errors.Is(err, ErrInvalidOption) {
				t.Fatalf("expected ErrInvalidOption for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestBuildSSHArgs(t *testing.T) {
	t.Run("probe defaults and user resolution", func(t *testing.T) {
		args := BuildSSHArgs(Options{
			Target: "workstation",
			User:   "runner",
		}, Command{Program: "true"})

		want := []string{
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=10",
			"runner@workstation",
			"true",
		}
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("BuildSSHArgs() =\n  %#v\nwant\n  %#v", args, want)
		}
	})

	t.Run("preserves user in target and rounds sub-second timeout", func(t *testing.T) {
		args := BuildSSHArgs(Options{
			Target:         "alice@10.0.0.5",
			User:           "ignored",
			ConnectTimeout: 250 * time.Millisecond,
		}, Command{Program: "uname", Args: []string{"-a"}})

		want := []string{
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=1",
			"alice@10.0.0.5",
			"uname -a",
		}
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("BuildSSHArgs() =\n  %#v\nwant\n  %#v", args, want)
		}
	})

	t.Run("quotes workdir env program and args deterministically", func(t *testing.T) {
		args := BuildSSHArgs(Options{
			Target:         "builder",
			ConnectTimeout: 15 * time.Second,
		}, Command{
			WorkDir: "/srv/my app",
			Env: map[string]string{
				"Z_KEY": "two words",
				"A_KEY": "it's $SAFE",
			},
			Program: "/usr/local/bin/my worker",
			Args:    []string{"--flag", "a;b", "", "line1\nline2"},
		})

		wantRemote := "cd '/srv/my app' && env 'A_KEY=it'\\''s $SAFE' 'Z_KEY=two words' '/usr/local/bin/my worker' --flag 'a;b' '' 'line1\nline2'"
		want := []string{
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=15",
			"builder",
			wantRemote,
		}
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("BuildSSHArgs() =\n  %#v\nwant\n  %#v", args, want)
		}
	})
}

func TestBuildCloudflaredSSHArgs(t *testing.T) {
	args, err := BuildCloudflaredSSHArgs(Options{
		Host:           "anchor-ssh.example.com",
		User:           "runner",
		ConnectTimeout: 7 * time.Second,
	}, Command{
		WorkDir: "/opt/anton",
		Env:     map[string]string{"ENV_NAME": "prod"},
		Program: "systemctl",
		Args:    []string{"--user", "status", "worker@1.service"},
	})
	if err != nil {
		t.Fatalf("BuildCloudflaredSSHArgs() unexpected error: %v", err)
	}

	want := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=7",
		"-o", "ProxyCommand=cloudflared access ssh --hostname anchor-ssh.example.com",
		"runner@anchor-ssh.example.com",
		"cd /opt/anton && env 'ENV_NAME=prod' systemctl --user status 'worker@1.service'",
	}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("BuildCloudflaredSSHArgs() =\n  %#v\nwant\n  %#v", args, want)
	}

	// Host without user uses bare host destination.
	argsNoUser, err := BuildCloudflaredSSHArgs(Options{
		Host: "anchor-ssh.example.com",
	}, Command{Program: "true"})
	if err != nil {
		t.Fatalf("BuildCloudflaredSSHArgs(no user) unexpected error: %v", err)
	}
	if argsNoUser[len(argsNoUser)-2] != "anchor-ssh.example.com" {
		t.Fatalf("destination = %q, want %q", argsNoUser[len(argsNoUser)-2], "anchor-ssh.example.com")
	}

	// Error cases.
	errorCases := []struct {
		name string
		opts Options
		cmd  Command
	}{
		{
			name: "missing host",
			opts: Options{User: "runner"},
			cmd:  Command{Program: "true"},
		},
		{
			name: "injection in host",
			opts: Options{Host: "example.com;id"},
			cmd:  Command{Program: "true"},
		},
		{
			name: "empty program",
			opts: Options{Host: "example.com"},
			cmd:  Command{},
		},
		{
			name: "invalid env key",
			opts: Options{Host: "example.com"},
			cmd:  Command{Program: "true", Env: map[string]string{"BAD=KEY": "1"}},
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildCloudflaredSSHArgs(tc.opts, tc.cmd); err == nil || !errors.Is(err, ErrInvalidOption) {
				t.Fatalf("expected ErrInvalidOption for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestLocalProbeAndExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell subprocess tests run on Unix platforms")
	}

	tx := NewLocal()
	ctx := context.Background()

	t.Run("Probe succeeds", func(t *testing.T) {
		if err := tx.Probe(ctx); err != nil {
			t.Fatalf("Local.Probe() unexpected error: %v", err)
		}
	})

	t.Run("Exec captures stdout stderr and exit code", func(t *testing.T) {
		res, err := tx.Exec(ctx, Command{
			Program: "sh",
			Args:    []string{"-c", "printf 'out-line\\n'; printf 'err-line\\n' >&2; exit 42"},
		})
		if err != nil {
			t.Fatalf("Local.Exec() unexpected error: %v", err)
		}
		if res.ExitCode != 42 {
			t.Fatalf("ExitCode = %d, want 42", res.ExitCode)
		}
		if res.Stdout != "out-line\n" {
			t.Fatalf("Stdout = %q, want %q", res.Stdout, "out-line\n")
		}
		if res.Stderr != "err-line\n" {
			t.Fatalf("Stderr = %q, want %q", res.Stderr, "err-line\n")
		}
	})

	t.Run("Exec respects WorkDir and Env", func(t *testing.T) {
		workDir := filepath.Join(t.TempDir(), "space dir")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		resolvedDir, err := filepath.EvalSymlinks(workDir)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}

		res, err := tx.Exec(ctx, Command{
			Program: "sh",
			Args:    []string{"-c", `printf '%s|%s' "$(pwd)" "$ANTON_TEST_VAR"`},
			WorkDir: workDir,
			Env:     map[string]string{"ANTON_TEST_VAR": "hello world"},
		})
		if err != nil {
			t.Fatalf("Local.Exec() unexpected error: %v", err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("ExitCode = %d, want 0 (stderr: %s)", res.ExitCode, res.Stderr)
		}
		want := resolvedDir + "|hello world"
		if res.Stdout != want {
			t.Fatalf("Stdout = %q, want %q", res.Stdout, want)
		}
	})

	t.Run("Exec context timeout", func(t *testing.T) {
		timeoutCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := tx.Exec(timeoutCtx, Command{
			Program: "sh",
			Args:    []string{"-c", "sleep 10"},
		})
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected timeout error, got nil")
		}
		if !errors.Is(err, ErrTimeout) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected ErrTimeout and context.DeadlineExceeded, got %v", err)
		}
		if elapsed > 3*time.Second {
			t.Fatalf("Exec timeout took too long: %v", elapsed)
		}
	})

	t.Run("Exec context cancellation", func(t *testing.T) {
		cancelCtx, cancel := context.WithCancel(ctx)
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		_, err := tx.Exec(cancelCtx, Command{
			Program: "sh",
			Args:    []string{"-c", "sleep 10"},
		})
		if err == nil {
			t.Fatal("expected cancel error, got nil")
		}
		if !errors.Is(err, ErrCanceled) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected ErrCanceled and context.Canceled, got %v", err)
		}
	})

	t.Run("Exec invalid command and missing binary", func(t *testing.T) {
		if _, err := tx.Exec(ctx, Command{}); !errors.Is(err, ErrInvalidOption) {
			t.Fatalf("expected ErrInvalidOption for empty program, got %v", err)
		}
		if _, err := tx.Exec(ctx, Command{Program: "sh", Env: map[string]string{"1BAD": "x"}}); !errors.Is(err, ErrInvalidOption) {
			t.Fatalf("expected ErrInvalidOption for invalid env key, got %v", err)
		}
		if _, err := tx.Exec(ctx, Command{Program: "definitely-missing-anton-binary-xyz"}); !errors.Is(err, ErrBinaryNotFound) || !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("expected ErrBinaryNotFound/exec.ErrNotFound, got %v", err)
		}
	})

	t.Run("Probe failure modes", func(t *testing.T) {
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if err := tx.Probe(canceledCtx); !errors.Is(err, ErrCanceled) {
			t.Fatalf("expected ErrCanceled, got %v", err)
		}

		t.Setenv("PATH", t.TempDir())
		if err := tx.Probe(ctx); !errors.Is(err, ErrBinaryNotFound) {
			t.Fatalf("expected ErrBinaryNotFound when PATH has no true binary, got %v", err)
		}
	})
}

func TestBuildSSHArgsPOSIXShellRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell subprocess tests run on Unix platforms")
	}

	workDir := filepath.Join(t.TempDir(), "my work dir")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	resolvedDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	cmd := Command{
		WorkDir: workDir,
		Env: map[string]string{
			"QUOTED_VAL": "it's $NOT_EXPANDED; echo bad",
		},
		Program: "sh",
		Args: []string{
			"-c",
			`printf '%s\n%s\n%s\n%s\n%s' "$(pwd -P)" "$QUOTED_VAL" "$1" "$2" "$3"`,
			"arg0",
			"hello world",
			"it's 'quoted'",
			"$LITERAL; `noop`",
		},
	}

	sshArgs := BuildSSHArgs(Options{Target: "host"}, cmd)
	remoteCmd := sshArgs[len(sshArgs)-1]

	res, err := NewLocal().Exec(context.Background(), Command{
		Program: "sh",
		Args:    []string{"-c", remoteCmd},
	})
	if err != nil {
		t.Fatalf("round-trip Exec error: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("round-trip ExitCode = %d, stderr = %q", res.ExitCode, res.Stderr)
	}

	want := strings.Join([]string{
		resolvedDir,
		"it's $NOT_EXPANDED; echo bad",
		"hello world",
		"it's 'quoted'",
		"$LITERAL; `noop`",
	}, "\n")
	if res.Stdout != want {
		t.Fatalf("round-trip Stdout:\n%q\nwant:\n%q", res.Stdout, want)
	}
}

func TestRemoteProbeFailureModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell subprocess tests run on Unix platforms")
	}

	ctx := context.Background()

	t.Run("missing ssh binary", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		sshTx, err := NewSSH(Options{Target: "runner@unreachable"})
		if err != nil {
			t.Fatalf("NewSSH: %v", err)
		}
		err = sshTx.Probe(ctx)
		if !errors.Is(err, ErrBinaryNotFound) {
			t.Fatalf("expected ErrBinaryNotFound, got %v", err)
		}
		var te *Error
		if !errors.As(err, &te) || te.Driver != TypeSSH || te.Program != "ssh" {
			t.Fatalf("unexpected Error metadata: %+v", te)
		}
	})

	t.Run("missing cloudflared binary with ssh present", func(t *testing.T) {
		binDir := t.TempDir()
		writeExecutableScript(t, filepath.Join(binDir, "ssh"), "#!/bin/sh\nexit 0\n")
		t.Setenv("PATH", binDir)

		cfTx, err := NewCloudflaredSSH(Options{Host: "anchor.example.com", User: "runner"})
		if err != nil {
			t.Fatalf("NewCloudflaredSSH: %v", err)
		}
		err = cfTx.Probe(ctx)
		if !errors.Is(err, ErrBinaryNotFound) {
			t.Fatalf("expected ErrBinaryNotFound, got %v", err)
		}
		var te *Error
		if !errors.As(err, &te) || te.Driver != TypeCloudflaredSSH || te.Program != "cloudflared" {
			t.Fatalf("unexpected Error metadata: %+v", te)
		}
	})

	t.Run("ssh non-zero probe exit", func(t *testing.T) {
		binDir := t.TempDir()
		writeExecutableScript(t, filepath.Join(binDir, "ssh"), "#!/bin/sh\necho 'ssh: connect to host badhost: Connection refused' >&2\nexit 255\n")
		t.Setenv("PATH", binDir)

		sshTx, err := NewSSH(Options{Target: "badhost"})
		if err != nil {
			t.Fatalf("NewSSH: %v", err)
		}
		err = sshTx.Probe(ctx)
		if !errors.Is(err, ErrNonZeroExit) {
			t.Fatalf("expected ErrNonZeroExit, got %v", err)
		}
		var te *Error
		if !errors.As(err, &te) || te.ExitCode != 255 || !strings.Contains(te.Stderr, "Connection refused") {
			t.Fatalf("unexpected Error metadata: %+v", te)
		}
	})

	t.Run("ssh probe timeout", func(t *testing.T) {
		sleepBin, err := exec.LookPath("sleep")
		if err != nil {
			t.Fatalf("LookPath(sleep): %v", err)
		}
		binDir := t.TempDir()
		writeExecutableScript(t, filepath.Join(binDir, "ssh"), "#!/bin/sh\nexec "+sleepBin+" 10\n")
		t.Setenv("PATH", binDir)

		sshTx, err := NewSSH(Options{Target: "slowhost"})
		if err != nil {
			t.Fatalf("NewSSH: %v", err)
		}
		timeoutCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()

		err = sshTx.Probe(timeoutCtx)
		if !errors.Is(err, ErrTimeout) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected ErrTimeout and context.DeadlineExceeded, got %v", err)
		}
	})
}

func writeExecutableScript(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}
