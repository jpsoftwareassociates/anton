// Package guardrail defines pre-flight host headroom and safety probes
// (free disk, RAM, swap, AC power) evaluated before starting workloads.
package guardrail

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

const (
	osLinux  = "Linux"
	osDarwin = "Darwin"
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

// DefaultGuardrails returns the standard host safety guardrails in evaluation order.
func DefaultGuardrails() []Guardrail {
	return []Guardrail{
		DiskGuardrail{},
		MemoryGuardrail{},
		ACPowerGuardrail{},
	}
}

// EvaluateAll evaluates each guardrail against tx with req, preserving order
// and failing closed if any guardrail returns an error.
func EvaluateAll(ctx context.Context, tx transport.Transport, req Requirement, guardrails []Guardrail) ([]Evaluation, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	evals := make([]Evaluation, 0, len(guardrails))
	var errs []error

	for i, g := range guardrails {
		if g == nil {
			err := fmt.Errorf("guardrail at index %d is nil", i)
			evals = append(evals, Evaluation{
				Name:   fmt.Sprintf("guardrail[%d]", i),
				Passed: false,
				Detail: err.Error(),
			})
			errs = append(errs, err)
			continue
		}

		ev, err := g.Evaluate(ctx, tx, req)
		if ev.Name == "" {
			ev.Name = g.Name()
		}
		if err != nil {
			ev.Passed = false
			if ev.Detail == "" {
				ev.Detail = err.Error()
			}
			errs = append(errs, err)
		}
		evals = append(evals, ev)
	}

	return evals, errors.Join(errs...)
}

func execProbe(ctx context.Context, tx transport.Transport, name string, cmd transport.Command) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("guardrail %s: %w", name, err)
	}
	if tx == nil {
		return "", fmt.Errorf("guardrail %s: transport is nil", name)
	}

	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		return "", fmt.Errorf("guardrail %s: %s: %w", name, cmd.Program, err)
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		if msg != "" {
			return "", fmt.Errorf("guardrail %s: %s exited %d: %s", name, cmd.Program, res.ExitCode, msg)
		}
		return "", fmt.Errorf("guardrail %s: %s exited %d", name, cmd.Program, res.ExitCode)
	}
	return res.Stdout, nil
}

func detectOS(ctx context.Context, tx transport.Transport, name string) (string, error) {
	out, err := execProbe(ctx, tx, name, transport.Command{
		Program: "uname",
		Args:    []string{"-s"},
	})
	if err != nil {
		return "", err
	}

	osName := strings.TrimSpace(out)
	switch osName {
	case osLinux, osDarwin:
		return osName, nil
	case "":
		return "", fmt.Errorf("guardrail %s: uname -s returned empty output", name)
	default:
		return "", fmt.Errorf("guardrail %s: unsupported OS %q", name, osName)
	}
}
