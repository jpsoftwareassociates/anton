// Package guardrail defines pre-flight host headroom and safety probes
// (free disk, RAM, swap, AC power) evaluated before starting workloads.
package guardrail

import (
	"context"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

// Requirement specifies minimum host thresholds for a node.
type Requirement struct {
	MinFreeDiskGiB  int
	MinFreeRAMMiB   int
	MinFreeSwapMiB  int
	RequiresACPower bool
}

// Evaluation reports the result of a single guardrail check.
type Evaluation struct {
	Name    string
	Passed  bool
	Detail  string
	Skipped bool
}

// Guardrail inspects a target node over its Transport to verify safety thresholds.
type Guardrail interface {
	Name() string
	Evaluate(ctx context.Context, tx transport.Transport, req Requirement) (Evaluation, error)
}
