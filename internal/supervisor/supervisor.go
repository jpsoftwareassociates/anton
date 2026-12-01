// Package supervisor defines OS-level service supervision primitives
// (e.g., systemd-user on Linux/WSL2, launchd on macOS, or generic exec hooks).
package supervisor

import (
	"context"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

// Spec describes a supervised unit or command managed on a node.
type Spec struct {
	Unit       string
	Slots      int
	DrainLatch string
	Command    []string
}

// State represents the live observed state of a supervised workload.
type State string

const (
	StateUnknown  State = "unknown"
	StateRunning  State = "running"
	StateDraining State = "draining"
	StateStopped  State = "stopped"
)

// Status captures the live supervisor state for a workload spec.
//
// Implementations must re-probe live process/unit and lock state on every call
// so stale locks or units left behind after OS hibernation (S4) or suspend (S3)
// are detected and never masked by cached state.
type Status struct {
	State       State
	ActiveSlots int
	Draining    bool
	Detail      string
}

// Supervisor manages workload lifecycle on a host OS over a Transport.
type Supervisor interface {
	Type() string
	Start(ctx context.Context, tx transport.Transport, spec Spec) error
	Drain(ctx context.Context, tx transport.Transport, spec Spec) error
	Stop(ctx context.Context, tx transport.Transport, spec Spec) error
	Status(ctx context.Context, tx transport.Transport, spec Spec) (Status, error)
}
