// Package power defines power-state lifecycle primitives (waking sleeping
// nodes via Wake-on-LAN or relay peers, and polling for readiness).
package power

import (
	"context"
	"time"
)

// Target identifies a machine's wake-on-demand parameters.
type Target struct {
	NodeID      string
	MAC         string
	Broadcast   string
	Port        int
	RelayNode   string
	WakeTimeout time.Duration
}

// ProbeFunc checks whether a woken node has become reachable.
type ProbeFunc func(ctx context.Context) error

// PowerDriver abstracts hardware/hypervisor power transitions.
//
// Note for future Sleep/Hibernate support: implementations must treat
// cached state as untrusted across S3/S4 sleep/resume cycles and rely on
// live readiness probes.
type PowerDriver interface {
	// Type returns the canonical driver identifier (e.g., "wol").
	Type() string

	// Wake dispatches a wake signal (e.g., WoL magic packet directly or via RelayNode).
	Wake(ctx context.Context, target Target) error

	// WaitReady polls probe until the node responds or WakeTimeout / ctx expires.
	WaitReady(ctx context.Context, target Target, probe ProbeFunc) error
}
