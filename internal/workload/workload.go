// Package workload defines the workload-agnostic plugin seam.
//
// Core framework code never hardcodes specific workloads (such as GitHub
// Actions runners). Instead, generic service/exec workloads and downstream
// plugins implement Workload and attach to nodes via configuration.
package workload

import (
	"context"
	"errors"
	"fmt"

	"github.com/jpsoftwareassociates/anton/internal/supervisor"
	"github.com/jpsoftwareassociates/anton/internal/transport"
)

const (
	// TypeService delegates OS-managed service units (e.g. systemd-user, launchd).
	TypeService = "service"
	// TypeExec delegates generic command-based workloads (e.g. exec supervisor).
	TypeExec = "exec"
)

var (
	// ErrInvalidWorkload indicates missing or invalid Instance, Transport, or Supervisor arguments.
	ErrInvalidWorkload = errors.New("invalid workload")
	// ErrUnsupportedWorkload indicates an unknown workload type name.
	ErrUnsupportedWorkload = errors.New("unsupported workload type")
)

// Instance describes a configured workload attached to a cluster node.
type Instance struct {
	ID         string
	Type       string
	Supervisor supervisor.Spec
	Options    map[string]string
}

// Workload abstracts domain-specific preparation, activation, draining, and
// teardown hooks around an OS supervisor.
type Workload interface {
	Type() string
	Up(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error
	Drain(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error
	Off(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error
	Status(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) (supervisor.Status, error)
}

// New constructs a built-in generic Workload by canonical type name
// ("service" or "exec").
func New(kind string) (Workload, error) {
	switch kind {
	case TypeService:
		return NewService(), nil
	case TypeExec:
		return NewExec(), nil
	default:
		return nil, fmt.Errorf("%w: %q (expected %s or %s)",
			ErrUnsupportedWorkload, kind, TypeService, TypeExec)
	}
}
