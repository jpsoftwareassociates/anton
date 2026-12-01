// Package engine wires the core cluster orchestrator interfaces together
// into a stateless control-plane engine suitable for both CLI and future daemon modes.
package engine

import (
	"github.com/jpsoftwareassociates/anton/internal/config"
	"github.com/jpsoftwareassociates/anton/internal/guardrail"
	"github.com/jpsoftwareassociates/anton/internal/power"
	"github.com/jpsoftwareassociates/anton/internal/supervisor"
	"github.com/jpsoftwareassociates/anton/internal/transport"
	"github.com/jpsoftwareassociates/anton/internal/workload"
)

// Engine orchestrates lazy cluster operations across configured nodes using
// pluggable transport, power, guardrail, supervisor, and workload drivers.
type Engine struct {
	Config       config.ClusterConfig
	Transports   map[string]transport.Transport
	PowerDrivers map[string]power.PowerDriver
	Supervisors  map[string]supervisor.Supervisor
	Workloads    map[string]workload.Workload
	Guardrails   []guardrail.Guardrail
}
