package supervisor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jpsoftwareassociates/anton/internal/supervisor"
	"github.com/jpsoftwareassociates/anton/internal/transport"
)

type recordedExec struct {
	cmd transport.Command
}

type fakeTransport struct {
	driver string
	calls  []recordedExec
	handle func(ctx context.Context, cmd transport.Command) (transport.Result, error)
}

func (f *fakeTransport) Type() string {
	if f.driver != "" {
		return f.driver
	}
	return transport.TypeSSH
}

func (f *fakeTransport) Probe(context.Context) error { return nil }

func (f *fakeTransport) Exec(ctx context.Context, cmd transport.Command) (transport.Result, error) {
	f.calls = append(f.calls, recordedExec{cmd: cmd})
	if f.handle != nil {
		return f.handle(ctx, cmd)
	}
	return transport.Result{ExitCode: 0}, nil
}

func TestNewSupervisor(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{supervisor.TypeSystemdUser, supervisor.TypeLaunchd, supervisor.TypeExec} {
		sup, err := supervisor.New(kind)
		if err != nil {
			t.Fatalf("New(%q) unexpected error: %v", kind, err)
		}
		if sup.Type() != kind {
			t.Fatalf("New(%q).Type() = %q, want %q", kind, sup.Type(), kind)
		}
	}

	if _, err := supervisor.New("unknown-driver"); !errors.Is(err, supervisor.ErrUnsupportedDriver) {
		t.Fatalf("New(unknown) error = %v, want ErrUnsupportedDriver", err)
	}
}

func TestExpandSystemdUnits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		unit    string
		slots   int
		want    []string
		wantErr bool
	}{
		{
			name:  "single non-templated unit with default slots",
			unit:  "worker.service",
			slots: 0,
			want:  []string{"worker.service"},
		},
		{
			name:  "templated @.service multi-slot",
			unit:  "my-worker@.service",
			slots: 3,
			want:  []string{"my-worker@1.service", "my-worker@2.service", "my-worker@3.service"},
		},
		{
			name:  "templated @.service single slot",
			unit:  "my-worker@.service",
			slots: 1,
			want:  []string{"my-worker@1.service"},
		},
		{
			name:  "trailing @ template",
			unit:  "worker@",
			slots: 2,
			want:  []string{"worker@1", "worker@2"},
		},
		{
			name:    "non-templated unit with multiple slots fails",
			unit:    "worker.service",
			slots:   2,
			wantErr: true,
		},
		{
			name:    "empty unit fails",
			unit:    "   ",
			slots:   1,
			wantErr: true,
		},
		{
			name:    "negative slots fails",
			unit:    "worker@.service",
			slots:   -1,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := supervisor.ExpandSystemdUnits(tc.unit, tc.slots)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ExpandSystemdUnits(%q, %d) expected error, got %v", tc.unit, tc.slots, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ExpandSystemdUnits(%q, %d) unexpected error: %v", tc.unit, tc.slots, err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSystemdUserCommandsAndStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sup := supervisor.NewSystemdUser()
	spec := supervisor.Spec{
		Unit:       "my-worker@.service",
		Slots:      3,
		DrainLatch: "~/.local/state/anton/worker.drain",
	}

	t.Run("Start clears drain latch then starts expanded units", func(t *testing.T) {
		t.Parallel()
		tx := &fakeTransport{}
		if err := sup.Start(ctx, tx, spec); err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		if len(tx.calls) != 2 {
			t.Fatalf("expected 2 Exec calls (clear latch + systemctl start), got %d", len(tx.calls))
		}
		clearCmd := tx.calls[0].cmd
		if clearCmd.Program != "sh" || len(clearCmd.Args) != 2 || !strings.Contains(clearCmd.Args[1], `rm -f "$HOME"/.local/state/anton/worker.drain`) {
			t.Fatalf("unexpected clear drain latch command: %+v", clearCmd)
		}
		startCmd := tx.calls[1].cmd
		wantArgs := []string{"--user", "start", "my-worker@1.service", "my-worker@2.service", "my-worker@3.service"}
		if startCmd.Program != "systemctl" || strings.Join(startCmd.Args, " ") != strings.Join(wantArgs, " ") {
			t.Fatalf("unexpected start command: %+v", startCmd)
		}
	})

	t.Run("Drain creates drain latch with $HOME expansion", func(t *testing.T) {
		t.Parallel()
		tx := &fakeTransport{}
		if err := sup.Drain(ctx, tx, spec); err != nil {
			t.Fatalf("Drain failed: %v", err)
		}
		if len(tx.calls) != 1 {
			t.Fatalf("expected 1 Exec call, got %d", len(tx.calls))
		}
		script := tx.calls[0].cmd.Args[1]
		if !strings.Contains(script, `mkdir -p "$(dirname "$HOME"/.local/state/anton/worker.drain)"`) ||
			!strings.Contains(script, `: > "$HOME"/.local/state/anton/worker.drain`) {
			t.Fatalf("unexpected drain script: %q", script)
		}
	})

	t.Run("Drain fails when DrainLatch is empty", func(t *testing.T) {
		t.Parallel()
		tx := &fakeTransport{}
		err := sup.Drain(ctx, tx, supervisor.Spec{Unit: "worker.service"})
		if !errors.Is(err, supervisor.ErrInvalidSpec) {
			t.Fatalf("expected ErrInvalidSpec, got %v", err)
		}
	})

	t.Run("Stop stops all expanded units", func(t *testing.T) {
		t.Parallel()
		tx := &fakeTransport{}
		if err := sup.Stop(ctx, tx, spec); err != nil {
			t.Fatalf("Stop failed: %v", err)
		}
		if len(tx.calls) != 1 {
			t.Fatalf("expected 1 Exec call, got %d", len(tx.calls))
		}
		wantArgs := []string{"--user", "stop", "my-worker@1.service", "my-worker@2.service", "my-worker@3.service"}
		if tx.calls[0].cmd.Program != "systemctl" || strings.Join(tx.calls[0].cmd.Args, " ") != strings.Join(wantArgs, " ") {
			t.Fatalf("unexpected stop command: %+v", tx.calls[0].cmd)
		}
	})

	t.Run("Status state mapping", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			isActiveRes transport.Result
			latchExit   int
			wantState   supervisor.State
			wantSlots   int
			wantDrain   bool
			wantErr     bool
		}{
			{
				name:        "all active no latch",
				isActiveRes: transport.Result{ExitCode: 0, Stdout: "active\nactive\nactive\n"},
				latchExit:   1,
				wantState:   supervisor.StateRunning,
				wantSlots:   3,
			},
			{
				name:        "partial active with latch -> draining",
				isActiveRes: transport.Result{ExitCode: 3, Stdout: "active\ninactive\nactive\n"},
				latchExit:   0,
				wantState:   supervisor.StateDraining,
				wantSlots:   2,
				wantDrain:   true,
			},
			{
				name:        "all inactive with latch present -> stopped",
				isActiveRes: transport.Result{ExitCode: 3, Stdout: "inactive\nfailed\ninactive\n"},
				latchExit:   0,
				wantState:   supervisor.StateStopped,
				wantSlots:   0,
				wantDrain:   false,
			},
			{
				name:        "empty stdout with dbus failure -> error",
				isActiveRes: transport.Result{ExitCode: 1, Stderr: "Failed to connect to bus"},
				wantState:   supervisor.StateUnknown,
				wantErr:     true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tx := &fakeTransport{
					handle: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
						if cmd.Program == "systemctl" {
							return tc.isActiveRes, nil
						}
						return transport.Result{ExitCode: tc.latchExit}, nil
					},
				}
				st, err := sup.Status(ctx, tx, spec)
				if tc.wantErr {
					if err == nil {
						t.Fatalf("expected error, got status %+v", st)
					}
					if st.State != tc.wantState {
						t.Fatalf("state = %q, want %q", st.State, tc.wantState)
					}
					return
				}
				if err != nil {
					t.Fatalf("Status failed: %v", err)
				}
				if st.State != tc.wantState || st.ActiveSlots != tc.wantSlots || st.Draining != tc.wantDrain {
					t.Fatalf("got %+v, want state=%q slots=%d draining=%v", st, tc.wantState, tc.wantSlots, tc.wantDrain)
				}
			})
		}
	})
}

func TestLaunchdCommandsAndStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sup := supervisor.NewLaunchd()
	spec := supervisor.Spec{
		Unit:       "com.example.worker",
		DrainLatch: "~/.local/state/anton/worker.drain",
	}

	t.Run("ResolveLaunchdTarget label vs plist path", func(t *testing.T) {
		t.Parallel()
		label, plist, err := supervisor.ResolveLaunchdTarget(supervisor.Spec{Unit: "com.example.worker"})
		if err != nil || label != "com.example.worker" || plist != "~/Library/LaunchAgents/com.example.worker.plist" {
			t.Fatalf("got (%q, %q, %v)", label, plist, err)
		}

		label, plist, err = supervisor.ResolveLaunchdTarget(supervisor.Spec{Unit: "~/Library/LaunchAgents/custom.agent.plist"})
		if err != nil || label != "custom.agent" || plist != "~/Library/LaunchAgents/custom.agent.plist" {
			t.Fatalf("got (%q, %q, %v)", label, plist, err)
		}

		if _, _, err := supervisor.ResolveLaunchdTarget(supervisor.Spec{Unit: "com.example.worker", Slots: 2}); !errors.Is(err, supervisor.ErrInvalidSpec) {
			t.Fatalf("expected ErrInvalidSpec for slots > 1, got %v", err)
		}
	})

	t.Run("Start clears latch and runs bootstrap/kickstart on gui/$(id -u)", func(t *testing.T) {
		t.Parallel()
		tx := &fakeTransport{}
		if err := sup.Start(ctx, tx, spec); err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		if len(tx.calls) != 2 {
			t.Fatalf("expected 2 calls, got %d", len(tx.calls))
		}
		startScript := tx.calls[1].cmd.Args[1]
		if !strings.Contains(startScript, "launchctl bootstrap") ||
			!strings.Contains(startScript, `gui/$uid`) ||
			!strings.Contains(startScript, `"$HOME"/Library/LaunchAgents/com.example.worker.plist`) ||
			!strings.Contains(startScript, "launchctl kickstart") {
			t.Fatalf("unexpected launchd start script: %q", startScript)
		}
	})

	t.Run("Stop runs bootout and handles not-loaded idempotently", func(t *testing.T) {
		t.Parallel()
		for _, code := range []int{0, 3, 113} {
			tx := &fakeTransport{
				handle: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
					return transport.Result{ExitCode: code}, nil
				},
			}
			if err := sup.Stop(ctx, tx, spec); err != nil {
				t.Fatalf("Stop(exit=%d) failed: %v", code, err)
			}
			if !strings.Contains(tx.calls[0].cmd.Args[1], `launchctl bootout "gui/$(id -u)/"com.example.worker`) {
				t.Fatalf("unexpected bootout script: %q", tx.calls[0].cmd.Args[1])
			}
		}

		txFail := &fakeTransport{
			handle: func(_ context.Context, _ transport.Command) (transport.Result, error) {
				return transport.Result{ExitCode: 1, Stderr: "permission denied"}, nil
			},
		}
		if err := sup.Stop(ctx, txFail, spec); !errors.Is(err, supervisor.ErrCommandFailed) {
			t.Fatalf("expected ErrCommandFailed, got %v", err)
		}
	})

	t.Run("Status parses launchctl print output and drain latch", func(t *testing.T) {
		t.Parallel()
		printRunning := "gui/501/com.example.worker = {\n\tstate = running\n\tpid = 4242\n}\n"
		printWaiting := "gui/501/com.example.worker = {\n\tstate = waiting\n}\n"

		cases := []struct {
			name      string
			printRes  transport.Result
			latchExit int
			wantState supervisor.State
			wantSlots int
			wantDrain bool
			wantErr   bool
		}{
			{
				name:      "running without latch",
				printRes:  transport.Result{ExitCode: 0, Stdout: printRunning},
				latchExit: 1,
				wantState: supervisor.StateRunning,
				wantSlots: 1,
			},
			{
				name:      "running with latch -> draining",
				printRes:  transport.Result{ExitCode: 0, Stdout: printRunning},
				latchExit: 0,
				wantState: supervisor.StateDraining,
				wantSlots: 1,
				wantDrain: true,
			},
			{
				name:      "loaded but waiting -> stopped",
				printRes:  transport.Result{ExitCode: 0, Stdout: printWaiting},
				latchExit: 1,
				wantState: supervisor.StateStopped,
			},
			{
				name:      "service not found (exit 113) -> stopped",
				printRes:  transport.Result{ExitCode: 113, Stderr: `Could not find service "com.example.worker" in domain for user gui: 501`},
				latchExit: 1,
				wantState: supervisor.StateStopped,
			},
			{
				name:      "unexpected error -> unknown",
				printRes:  transport.Result{ExitCode: 1, Stderr: "Unrecognized error"},
				wantState: supervisor.StateUnknown,
				wantErr:   true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tx := &fakeTransport{
					handle: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
						if strings.Contains(cmd.Args[1], "launchctl print") {
							return tc.printRes, nil
						}
						return transport.Result{ExitCode: tc.latchExit}, nil
					},
				}
				st, err := sup.Status(ctx, tx, spec)
				if tc.wantErr {
					if err == nil || st.State != tc.wantState {
						t.Fatalf("got (%+v, %v), want error & state %q", st, err, tc.wantState)
					}
					return
				}
				if err != nil {
					t.Fatalf("Status failed: %v", err)
				}
				if st.State != tc.wantState || st.ActiveSlots != tc.wantSlots || st.Draining != tc.wantDrain {
					t.Fatalf("got %+v, want state=%q slots=%d draining=%v", st, tc.wantState, tc.wantSlots, tc.wantDrain)
				}
			})
		}
	})
}

func TestExecCommandConstructionAndValidation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sup := supervisor.NewExec()

	pathsUnit, err := supervisor.ResolveExecPIDPaths("", supervisor.Spec{Unit: "my-worker"})
	if err != nil || len(pathsUnit) != 1 || pathsUnit[0] != "~/.local/state/anton/my-worker.pid" {
		t.Fatalf("unexpected PID path with unit: %v, %v", pathsUnit, err)
	}

	pathsHash, err := supervisor.ResolveExecPIDPaths("", supervisor.Spec{Command: []string{"/usr/local/bin/worker", "--flag"}})
	if err != nil || len(pathsHash) != 1 || !strings.HasPrefix(pathsHash[0], "~/.local/state/anton/exec-") || !strings.HasSuffix(pathsHash[0], ".pid") {
		t.Fatalf("unexpected hashed PID path: %v, %v", pathsHash, err)
	}

	pathsMulti, err := supervisor.ResolveExecPIDPaths("", supervisor.Spec{Unit: "w", Slots: 2})
	if err != nil || strings.Join(pathsMulti, ",") != "~/.local/state/anton/w-1.pid,~/.local/state/anton/w-2.pid" {
		t.Fatalf("unexpected multi-slot PID paths: %v, %v", pathsMulti, err)
	}

	startCmd := supervisor.BuildExecStartCommand("~/.local/state/anton/my-worker.pid", []string{"/bin/sh", "-c", "echo 'hi there'"})
	if startCmd.Program != "sh" || !strings.Contains(startCmd.Args[1], `"$HOME"/.local/state/anton/my-worker.pid`) ||
		!strings.Contains(startCmd.Args[1], `kill -0`) || !strings.Contains(startCmd.Args[1], `'echo '\''hi there'\'''`) {
		t.Fatalf("unexpected exec start command: %+v", startCmd)
	}

	statusCmd := supervisor.BuildExecStatusCommand(pathsUnit)
	if !strings.Contains(statusCmd.Args[1], "kill -0") || !strings.Contains(statusCmd.Args[1], `rm -f "$HOME"/.local/state/anton/my-worker.pid`) {
		t.Fatalf("unexpected exec status command: %+v", statusCmd)
	}

	// Failure modes
	if err := sup.Start(ctx, nil, supervisor.Spec{Command: []string{"sleep", "1"}}); !errors.Is(err, supervisor.ErrInvalidSpec) {
		t.Fatalf("expected ErrInvalidSpec for nil transport, got %v", err)
	}
	if err := sup.Start(ctx, &fakeTransport{}, supervisor.Spec{Unit: "missing-cmd"}); !errors.Is(err, supervisor.ErrInvalidSpec) {
		t.Fatalf("expected ErrInvalidSpec for missing command, got %v", err)
	}
	if err := sup.Drain(ctx, &fakeTransport{}, supervisor.Spec{Unit: "no-latch"}); !errors.Is(err, supervisor.ErrInvalidSpec) {
		t.Fatalf("expected ErrInvalidSpec for empty drain latch, got %v", err)
	}

	// Mocked status parsing for stale PID output
	txStale := &fakeTransport{
		handle: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
			if strings.Contains(cmd.Args[1], "kill -0") {
				return transport.Result{ExitCode: 0, Stdout: "stale:99999\n"}, nil
			}
			return transport.Result{ExitCode: 1}, nil
		},
	}
	st, err := sup.Status(ctx, txStale, supervisor.Spec{Unit: "worker"})
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if st.State != supervisor.StateStopped || st.ActiveSlots != 0 || st.Draining {
		t.Fatalf("got %+v, want stopped state for stale PID", st)
	}
}

// Tier 2: Real local Exec supervisor lifecycle against a real subprocess (`sleep`).
func TestExecSupervisorTier2RealLifecycle(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	ctx := context.Background()
	tx := transport.NewLocal()
	sup := supervisor.NewExec()
	spec := supervisor.Spec{
		Unit:       "tier2-sleep",
		DrainLatch: "~/.local/state/anton/tier2-sleep.drain",
		Command:    []string{"sleep", "60"},
	}

	t.Cleanup(func() {
		_ = sup.Stop(context.Background(), tx, spec)
	})

	// 1. Initially stopped
	st, err := sup.Status(ctx, tx, spec)
	if err != nil {
		t.Fatalf("initial Status failed: %v", err)
	}
	if st.State != supervisor.StateStopped || st.ActiveSlots != 0 || st.Draining {
		t.Fatalf("initial status = %+v, want stopped", st)
	}

	// 2. Start -> running
	if err := sup.Start(ctx, tx, spec); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	pidFile := filepath.Join(homeDir, ".local", "state", "anton", "tier2-sleep.pid")
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("expected PID file at %q: %v", pidFile, err)
	}
	firstPID := strings.TrimSpace(string(pidBytes))
	if _, err := strconv.Atoi(firstPID); err != nil {
		t.Fatalf("invalid PID %q: %v", firstPID, err)
	}

	st, err = sup.Status(ctx, tx, spec)
	if err != nil {
		t.Fatalf("Status after Start failed: %v", err)
	}
	if st.State != supervisor.StateRunning || st.ActiveSlots != 1 || st.Draining {
		t.Fatalf("status after Start = %+v, want running (slots=1, draining=false)", st)
	}

	// Idempotent Start keeps same running PID
	if err := sup.Start(ctx, tx, spec); err != nil {
		t.Fatalf("second Start failed: %v", err)
	}
	pidBytes2, err := os.ReadFile(pidFile)
	if err != nil || strings.TrimSpace(string(pidBytes2)) != firstPID {
		t.Fatalf("idempotent Start changed PID from %q to %q (err=%v)", firstPID, strings.TrimSpace(string(pidBytes2)), err)
	}

	// 3. Drain -> draining
	if err := sup.Drain(ctx, tx, spec); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}
	latchFile := filepath.Join(homeDir, ".local", "state", "anton", "tier2-sleep.drain")
	if _, err := os.Stat(latchFile); err != nil {
		t.Fatalf("expected DrainLatch file at %q: %v", latchFile, err)
	}

	st, err = sup.Status(ctx, tx, spec)
	if err != nil {
		t.Fatalf("Status after Drain failed: %v", err)
	}
	if st.State != supervisor.StateDraining || st.ActiveSlots != 1 || !st.Draining {
		t.Fatalf("status after Drain = %+v, want draining (slots=1, draining=true)", st)
	}

	// 4. Stop -> stopped
	if err := sup.Stop(ctx, tx, spec); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected PID file removed after Stop, stat err = %v", err)
	}

	st, err = sup.Status(ctx, tx, spec)
	if err != nil {
		t.Fatalf("Status after Stop failed: %v", err)
	}
	if st.State != supervisor.StateStopped || st.ActiveSlots != 0 || st.Draining {
		t.Fatalf("status after Stop = %+v, want stopped", st)
	}

	// 5. Start clears leftover DrainLatch before starting
	if err := sup.Start(ctx, tx, spec); err != nil {
		t.Fatalf("restart after Drain/Stop failed: %v", err)
	}
	if _, err := os.Stat(latchFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected Start to clear leftover DrainLatch, stat err = %v", err)
	}
	st, err = sup.Status(ctx, tx, spec)
	if err != nil {
		t.Fatalf("Status after restart failed: %v", err)
	}
	if st.State != supervisor.StateRunning || st.Draining {
		t.Fatalf("status after restart = %+v, want running & not draining", st)
	}
}

// Tier 2: Simulated S3/S4 hibernation stale-PID recovery proof.
func TestExecSupervisorTier2StalePIDHibernationRecovery(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	ctx := context.Background()
	tx := transport.NewLocal()
	sup := supervisor.NewExec()
	spec := supervisor.Spec{
		Unit:    "hibernated-worker",
		Command: []string{"sleep", "60"},
	}

	t.Cleanup(func() {
		_ = sup.Stop(context.Background(), tx, spec)
	})

	// Start a real subprocess, verify it is running, then SIGKILL it externally
	// so its PID file remains on disk while the process is gone (simulating S3/S4 resume).
	if err := sup.Start(ctx, tx, spec); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	pidFile := filepath.Join(homeDir, ".local", "state", "anton", "hibernated-worker.pid")
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read PID file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil {
		t.Fatalf("parse PID: %v", err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("FindProcess(%d): %v", pid, err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatalf("Kill(%d): %v", pid, err)
	}

	// Poll Status(): live `kill -0` probe must detect dead PID, remove stale PID file, and report stopped.
	st, err := sup.Status(ctx, tx, spec)
	if err != nil {
		t.Fatalf("Status after process crash/hibernation failed: %v", err)
	}
	if st.State != supervisor.StateStopped || st.ActiveSlots != 0 {
		t.Fatalf("Status with stale PID = %+v, want stopped (never falsely running)", st)
	}
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale PID file %q to be cleaned up, stat err = %v", pidFile, err)
	}

	// Also verify an injected bogus/dead PID file (e.g. from prior boot) is caught cleanly.
	if err := os.MkdirAll(filepath.Dir(pidFile), 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	if err := os.WriteFile(pidFile, []byte("999999\n"), 0o644); err != nil {
		t.Fatalf("write bogus stale PID: %v", err)
	}
	st, err = sup.Status(ctx, tx, spec)
	if err != nil {
		t.Fatalf("Status with bogus stale PID failed: %v", err)
	}
	if st.State != supervisor.StateStopped || st.ActiveSlots != 0 {
		t.Fatalf("Status with bogus PID = %+v, want stopped", st)
	}
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected bogus PID file cleaned up, stat err = %v", err)
	}

	// Verify fresh Start recovers cleanly after stale PID cleanup.
	if err := sup.Start(ctx, tx, spec); err != nil {
		t.Fatalf("recovery Start failed: %v", err)
	}
	st, err = sup.Status(ctx, tx, spec)
	if err != nil {
		t.Fatalf("Status after recovery Start failed: %v", err)
	}
	if st.State != supervisor.StateRunning || st.ActiveSlots != 1 {
		t.Fatalf("status after recovery Start = %+v, want running", st)
	}
}
