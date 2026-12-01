// Package workload defines the workload-agnostic plugin seam.
//
// Core framework code never hardcodes specific workloads (such as GitHub
// Actions runners). Instead, generic service/exec workloads and downstream
// plugins implement Workload and attach to nodes via configuration.
package workload

import (
	"context"

	"github.com/jpsoftwareassociates/anton/internal/supervisor"
	"github.com/jpsoftwareassociates/anton/internal/transport"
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
