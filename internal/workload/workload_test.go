package workload_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jpsoftwareassociates/anton/internal/supervisor"
	"github.com/jpsoftwareassociates/anton/internal/transport"
	"github.com/jpsoftwareassociates/anton/internal/workload"
)

type stubSupervisor struct {
	kind       string
	lastOp     string
	lastSpec   supervisor.Spec
	statusResp supervisor.Status
	err        error
}

func (s *stubSupervisor) Type() string { return s.kind }

func (s *stubSupervisor) Start(_ context.Context, _ transport.Transport, spec supervisor.Spec) error {
	s.lastOp = "start"
	s.lastSpec = spec
	return s.err
}

func (s *stubSupervisor) Drain(_ context.Context, _ transport.Transport, spec supervisor.Spec) error {
	s.lastOp = "drain"
	s.lastSpec = spec
	return s.err
}

func (s *stubSupervisor) Stop(_ context.Context, _ transport.Transport, spec supervisor.Spec) error {
	s.lastOp = "stop"
	s.lastSpec = spec
	return s.err
}

func (s *stubSupervisor) Status(_ context.Context, _ transport.Transport, spec supervisor.Spec) (supervisor.Status, error) {
	s.lastOp = "status"
	s.lastSpec = spec
	return s.statusResp, s.err
}

func TestNewWorkload(t *testing.T) {
	t.Parallel()

	svc, err := workload.New(workload.TypeService)
	if err != nil || svc.Type() != workload.TypeService {
		t.Fatalf("New(service) = (%v, %v)", svc, err)
	}

	ex, err := workload.New(workload.TypeExec)
	if err != nil || ex.Type() != workload.TypeExec {
		t.Fatalf("New(exec) = (%v, %v)", ex, err)
	}

	if _, err := workload.New("custom-unknown"); !errors.Is(err, workload.ErrUnsupportedWorkload) {
		t.Fatalf("New(unknown) error = %v, want ErrUnsupportedWorkload", err)
	}
}

func TestServiceWorkloadDelegationAndValidation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tx := transport.NewLocal()
	w := workload.NewService()
	inst := workload.Instance{
		ID:   "worker",
		Type: workload.TypeService,
		Supervisor: supervisor.Spec{
			Unit:       "worker@.service",
			Slots:      3,
			DrainLatch: "~/.local/state/anton/worker.drain",
		},
	}

	sup := &stubSupervisor{
		kind:       supervisor.TypeSystemdUser,
		statusResp: supervisor.Status{State: supervisor.StateRunning, ActiveSlots: 3},
	}

	if err := w.Up(ctx, tx, sup, inst); err != nil || sup.lastOp != "start" || sup.lastSpec.Unit != "worker@.service" || sup.lastSpec.Slots != 3 {
		t.Fatalf("Up got op=%q spec=%+v err=%v", sup.lastOp, sup.lastSpec, err)
	}
	if err := w.Drain(ctx, tx, sup, inst); err != nil || sup.lastOp != "drain" {
		t.Fatalf("Drain got op=%q err=%v", sup.lastOp, err)
	}
	st, err := w.Status(ctx, tx, sup, inst)
	if err != nil || sup.lastOp != "status" || st.State != supervisor.StateRunning || st.ActiveSlots != 3 {
		t.Fatalf("Status got (%+v, %v, op=%q)", st, err, sup.lastOp)
	}
	if err := w.Off(ctx, tx, sup, inst); err != nil || sup.lastOp != "stop" {
		t.Fatalf("Off got op=%q err=%v", sup.lastOp, err)
	}

	// Failure modes
	if err := w.Up(ctx, nil, sup, inst); !errors.Is(err, workload.ErrInvalidWorkload) {
		t.Fatalf("expected ErrInvalidWorkload for nil transport, got %v", err)
	}
	if err := w.Up(ctx, tx, nil, inst); !errors.Is(err, workload.ErrInvalidWorkload) {
		t.Fatalf("expected ErrInvalidWorkload for nil supervisor, got %v", err)
	}
	if err := w.Up(ctx, tx, sup, workload.Instance{Type: workload.TypeService}); !errors.Is(err, workload.ErrInvalidWorkload) {
		t.Fatalf("expected ErrInvalidWorkload for empty unit, got %v", err)
	}
	if err := w.Up(ctx, tx, sup, workload.Instance{Type: workload.TypeExec, Supervisor: supervisor.Spec{Unit: "a.service"}}); !errors.Is(err, workload.ErrInvalidWorkload) {
		t.Fatalf("expected ErrInvalidWorkload for type mismatch, got %v", err)
	}
}

func TestExecWorkloadDelegationAndValidation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tx := transport.NewLocal()
	w := workload.NewExec()
	inst := workload.Instance{
		ID:   "worker",
		Type: workload.TypeExec,
		Supervisor: supervisor.Spec{
			Command:    []string{"/usr/local/bin/worker", "--ephemeral"},
			DrainLatch: "~/.local/state/anton/worker.drain",
		},
	}

	sup := &stubSupervisor{
		kind:       supervisor.TypeExec,
		statusResp: supervisor.Status{State: supervisor.StateDraining, ActiveSlots: 1, Draining: true},
	}

	if err := w.Up(ctx, tx, sup, inst); err != nil || sup.lastOp != "start" || sup.lastSpec.Unit != "worker" {
		t.Fatalf("Up got op=%q spec=%+v err=%v", sup.lastOp, sup.lastSpec, err)
	}
	if err := w.Drain(ctx, tx, sup, inst); err != nil || sup.lastOp != "drain" {
		t.Fatalf("Drain got op=%q err=%v", sup.lastOp, err)
	}
	st, err := w.Status(ctx, tx, sup, inst)
	if err != nil || sup.lastOp != "status" || st.State != supervisor.StateDraining || !st.Draining {
		t.Fatalf("Status got (%+v, %v, op=%q)", st, err, sup.lastOp)
	}
	if err := w.Off(ctx, tx, sup, inst); err != nil || sup.lastOp != "stop" {
		t.Fatalf("Off got op=%q err=%v", sup.lastOp, err)
	}

	// Failure modes
	if err := w.Up(ctx, tx, sup, workload.Instance{ID: "worker", Type: workload.TypeExec}); !errors.Is(err, workload.ErrInvalidWorkload) {
		t.Fatalf("expected ErrInvalidWorkload for empty command, got %v", err)
	}
	if err := w.Up(ctx, tx, sup, workload.Instance{Type: workload.TypeService, Supervisor: supervisor.Spec{Command: []string{"sleep", "1"}}}); !errors.Is(err, workload.ErrInvalidWorkload) {
		t.Fatalf("expected ErrInvalidWorkload for type mismatch, got %v", err)
	}
	if err := w.Up(ctx, tx, sup, workload.Instance{Supervisor: supervisor.Spec{Command: []string{"sleep", "1"}, Slots: -1}}); !errors.Is(err, workload.ErrInvalidWorkload) {
		t.Fatalf("expected ErrInvalidWorkload for negative slots, got %v", err)
	}
}

// Tier 2: Real ExecWorkload -> supervisor.NewExec() -> transport.NewLocal() lifecycle.
func TestExecWorkloadTier2RealDelegation(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	ctx := context.Background()
	tx := transport.NewLocal()
	sup := supervisor.NewExec()
	w, err := workload.New(workload.TypeExec)
	if err != nil {
		t.Fatalf("workload.New(exec): %v", err)
	}

	inst := workload.Instance{
		ID:   "tier2-workload",
		Type: workload.TypeExec,
		Supervisor: supervisor.Spec{
			Command:    []string{"sleep", "60"},
			DrainLatch: "~/.local/state/anton/tier2-workload.drain",
		},
	}

	t.Cleanup(func() {
		_ = w.Off(context.Background(), tx, sup, inst)
	})

	if err := w.Up(ctx, tx, sup, inst); err != nil {
		t.Fatalf("Up failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(homeDir, ".local", "state", "anton", "tier2-workload.pid")); err != nil {
		t.Fatalf("expected workload PID file: %v", err)
	}

	st, err := w.Status(ctx, tx, sup, inst)
	if err != nil || st.State != supervisor.StateRunning || st.ActiveSlots != 1 {
		t.Fatalf("Status after Up = (%+v, %v), want running", st, err)
	}

	if err := w.Drain(ctx, tx, sup, inst); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}
	st, err = w.Status(ctx, tx, sup, inst)
	if err != nil || st.State != supervisor.StateDraining || !st.Draining {
		t.Fatalf("Status after Drain = (%+v, %v), want draining", st, err)
	}

	if err := w.Off(ctx, tx, sup, inst); err != nil {
		t.Fatalf("Off failed: %v", err)
	}
	st, err = w.Status(ctx, tx, sup, inst)
	if err != nil || st.State != supervisor.StateStopped || st.ActiveSlots != 0 {
		t.Fatalf("Status after Off = (%+v, %v), want stopped", st, err)
	}
}
