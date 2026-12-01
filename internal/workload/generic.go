package workload

import (
	"context"
	"fmt"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/supervisor"
	"github.com/jpsoftwareassociates/anton/internal/transport"
)

// ServiceWorkload implements Workload for generic OS-managed service units
// (`type: "service"`), delegating lifecycle operations directly to a Supervisor.
type ServiceWorkload struct{}

// NewService constructs a ServiceWorkload (`type: "service"`).
func NewService() Workload {
	return &ServiceWorkload{}
}

func (s *ServiceWorkload) Type() string {
	return TypeService
}

func (s *ServiceWorkload) Up(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error {
	spec, err := prepareServiceSpec(s.Type(), tx, sup, inst)
	if err != nil {
		return err
	}
	return sup.Start(ctx, tx, spec)
}

func (s *ServiceWorkload) Drain(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error {
	spec, err := prepareServiceSpec(s.Type(), tx, sup, inst)
	if err != nil {
		return err
	}
	return sup.Drain(ctx, tx, spec)
}

func (s *ServiceWorkload) Off(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error {
	spec, err := prepareServiceSpec(s.Type(), tx, sup, inst)
	if err != nil {
		return err
	}
	return sup.Stop(ctx, tx, spec)
}

func (s *ServiceWorkload) Status(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) (supervisor.Status, error) {
	spec, err := prepareServiceSpec(s.Type(), tx, sup, inst)
	if err != nil {
		return supervisor.Status{State: supervisor.StateUnknown}, err
	}
	return sup.Status(ctx, tx, spec)
}

// ExecWorkload implements Workload for generic command-based workloads
// (`type: "exec"`), delegating lifecycle operations directly to a Supervisor.
type ExecWorkload struct{}

// NewExec constructs an ExecWorkload (`type: "exec"`).
func NewExec() Workload {
	return &ExecWorkload{}
}

func (e *ExecWorkload) Type() string {
	return TypeExec
}

func (e *ExecWorkload) Up(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error {
	spec, err := prepareExecSpec(e.Type(), tx, sup, inst)
	if err != nil {
		return err
	}
	return sup.Start(ctx, tx, spec)
}

func (e *ExecWorkload) Drain(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error {
	spec, err := prepareExecSpec(e.Type(), tx, sup, inst)
	if err != nil {
		return err
	}
	return sup.Drain(ctx, tx, spec)
}

func (e *ExecWorkload) Off(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error {
	spec, err := prepareExecSpec(e.Type(), tx, sup, inst)
	if err != nil {
		return err
	}
	return sup.Stop(ctx, tx, spec)
}

func (e *ExecWorkload) Status(ctx context.Context, tx transport.Transport, sup supervisor.Supervisor, inst Instance) (supervisor.Status, error) {
	spec, err := prepareExecSpec(e.Type(), tx, sup, inst)
	if err != nil {
		return supervisor.Status{State: supervisor.StateUnknown}, err
	}
	return sup.Status(ctx, tx, spec)
}

func validateCommon(expectedType string, tx transport.Transport, sup supervisor.Supervisor, inst Instance) error {
	if tx == nil {
		return fmt.Errorf("%s workload: %w: transport is required", expectedType, ErrInvalidWorkload)
	}
	if sup == nil {
		return fmt.Errorf("%s workload: %w: supervisor is required", expectedType, ErrInvalidWorkload)
	}
	if inst.Type != "" && inst.Type != expectedType {
		return fmt.Errorf("%s workload: %w: instance type %q does not match %q",
			expectedType, ErrInvalidWorkload, inst.Type, expectedType)
	}
	if inst.Supervisor.Slots < 0 {
		return fmt.Errorf("%s workload: %w: slots %d must be >= 0",
			expectedType, ErrInvalidWorkload, inst.Supervisor.Slots)
	}
	return nil
}

func prepareServiceSpec(expectedType string, tx transport.Transport, sup supervisor.Supervisor, inst Instance) (supervisor.Spec, error) {
	if err := validateCommon(expectedType, tx, sup, inst); err != nil {
		return supervisor.Spec{}, err
	}
	if strings.TrimSpace(inst.Supervisor.Unit) == "" {
		return supervisor.Spec{}, fmt.Errorf("%s workload: %w: supervisor unit is required", expectedType, ErrInvalidWorkload)
	}
	return inst.Supervisor, nil
}

func prepareExecSpec(expectedType string, tx transport.Transport, sup supervisor.Supervisor, inst Instance) (supervisor.Spec, error) {
	if err := validateCommon(expectedType, tx, sup, inst); err != nil {
		return supervisor.Spec{}, err
	}
	if len(inst.Supervisor.Command) == 0 || strings.TrimSpace(inst.Supervisor.Command[0]) == "" {
		return supervisor.Spec{}, fmt.Errorf("%s workload: %w: supervisor command is required", expectedType, ErrInvalidWorkload)
	}
	spec := inst.Supervisor
	if strings.TrimSpace(spec.Unit) == "" && strings.TrimSpace(inst.ID) != "" {
		spec.Unit = strings.TrimSpace(inst.ID)
	}
	return spec, nil
}
