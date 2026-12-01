package supervisor

import (
	"context"
	"fmt"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

type systemdUserSupervisor struct{}

// NewSystemdUser constructs a Supervisor that manages `systemctl --user` units
// (including templated `@.service` multi-slot units) on Linux/WSL2 nodes.
func NewSystemdUser() Supervisor {
	return &systemdUserSupervisor{}
}

func (s *systemdUserSupervisor) Type() string {
	return TypeSystemdUser
}

func (s *systemdUserSupervisor) Start(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeSystemdUser, tx); err != nil {
		return err
	}
	units, err := ExpandSystemdUnits(spec.Unit, spec.Slots)
	if err != nil {
		return fmt.Errorf("%s start: %w", TypeSystemdUser, err)
	}
	if err := clearDrainLatch(ctx, tx, TypeSystemdUser, spec.DrainLatch); err != nil {
		return err
	}
	cmd := BuildSystemdCommand("start", units)
	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		return fmt.Errorf("%s start: %w", TypeSystemdUser, err)
	}
	if res.ExitCode != 0 {
		return commandError(TypeSystemdUser, "start", res)
	}
	return nil
}

func (s *systemdUserSupervisor) Drain(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeSystemdUser, tx); err != nil {
		return err
	}
	if _, err := ExpandSystemdUnits(spec.Unit, spec.Slots); err != nil {
		return fmt.Errorf("%s drain: %w", TypeSystemdUser, err)
	}
	return createDrainLatch(ctx, tx, TypeSystemdUser, spec.DrainLatch)
}

func (s *systemdUserSupervisor) Stop(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeSystemdUser, tx); err != nil {
		return err
	}
	units, err := ExpandSystemdUnits(spec.Unit, spec.Slots)
	if err != nil {
		return fmt.Errorf("%s stop: %w", TypeSystemdUser, err)
	}
	cmd := BuildSystemdCommand("stop", units)
	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		return fmt.Errorf("%s stop: %w", TypeSystemdUser, err)
	}
	if res.ExitCode != 0 {
		return commandError(TypeSystemdUser, "stop", res)
	}
	return nil
}

func (s *systemdUserSupervisor) Status(ctx context.Context, tx transport.Transport, spec Spec) (Status, error) {
	if err := validateTransport(TypeSystemdUser, tx); err != nil {
		return Status{State: StateUnknown}, err
	}
	units, err := ExpandSystemdUnits(spec.Unit, spec.Slots)
	if err != nil {
		return Status{State: StateUnknown}, fmt.Errorf("%s status: %w", TypeSystemdUser, err)
	}
	cmd := BuildSystemdCommand("is-active", units)
	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		return Status{State: StateUnknown}, fmt.Errorf("%s status: %w", TypeSystemdUser, err)
	}

	activeSlots, states, parseErr := parseSystemdIsActive(res)
	if parseErr != nil {
		return Status{
			State:  StateUnknown,
			Detail: strings.TrimSpace(res.Stderr),
		}, fmt.Errorf("%s status: %w", TypeSystemdUser, parseErr)
	}

	latchPresent, latchErr := hasDrainLatch(ctx, tx, TypeSystemdUser, spec.DrainLatch)
	if latchErr != nil {
		return Status{
			State:       StateUnknown,
			ActiveSlots: activeSlots,
			Detail:      strings.Join(states, ","),
		}, latchErr
	}

	detail := fmt.Sprintf("units=%s states=%s", strings.Join(units, ","), strings.Join(states, ","))
	if activeSlots == 0 {
		if latchPresent {
			detail += " (drain latch present)"
		}
		return Status{
			State:       StateStopped,
			ActiveSlots: 0,
			Draining:    false,
			Detail:      detail,
		}, nil
	}

	if latchPresent {
		return Status{
			State:       StateDraining,
			ActiveSlots: activeSlots,
			Draining:    true,
			Detail:      detail,
		}, nil
	}

	return Status{
		State:       StateRunning,
		ActiveSlots: activeSlots,
		Draining:    false,
		Detail:      detail,
	}, nil
}

// ExpandSystemdUnits expands a systemd unit name across 1..slots.
// Templated units containing "@." (e.g., "worker@.service") expand to
// "worker@1.service" .. "worker@N.service". Non-templated units require slots <= 1.
func ExpandSystemdUnits(unit string, slots int) ([]string, error) {
	unit = strings.TrimSpace(unit)
	if unit == "" {
		return nil, fmt.Errorf("%w: unit is required", ErrInvalidSpec)
	}
	if slots < 0 {
		return nil, fmt.Errorf("%w: slots %d must be >= 0", ErrInvalidSpec, slots)
	}
	if slots == 0 {
		slots = 1
	}

	if strings.Contains(unit, "@.") {
		out := make([]string, 0, slots)
		for i := 1; i <= slots; i++ {
			out = append(out, strings.Replace(unit, "@.", fmt.Sprintf("@%d.", i), 1))
		}
		return out, nil
	}
	if strings.HasSuffix(unit, "@") {
		out := make([]string, 0, slots)
		for i := 1; i <= slots; i++ {
			out = append(out, fmt.Sprintf("%s%d", unit, i))
		}
		return out, nil
	}
	if slots > 1 {
		return nil, fmt.Errorf("%w: non-templated unit %q cannot expand to %d slots", ErrInvalidSpec, unit, slots)
	}
	return []string{unit}, nil
}

// BuildSystemdCommand constructs the `systemctl --user` transport.Command.
func BuildSystemdCommand(action string, units []string) transport.Command {
	args := make([]string, 0, 2+len(units))
	args = append(args, "--user", action)
	args = append(args, units...)
	return transport.Command{
		Program: "systemctl",
		Args:    args,
	}
}

func parseSystemdIsActive(res transport.Result) (int, []string, error) {
	trimmed := strings.TrimSpace(res.Stdout)
	if trimmed == "" {
		if res.ExitCode != 0 {
			msg := strings.TrimSpace(res.Stderr)
			if msg == "" {
				msg = fmt.Sprintf("systemctl is-active returned empty output (exit %d)", res.ExitCode)
			}
			return 0, nil, fmt.Errorf("%w: %s", ErrCommandFailed, msg)
		}
		return 0, nil, fmt.Errorf("%w: systemctl is-active returned empty output", ErrCommandFailed)
	}

	rawLines := strings.Split(trimmed, "\n")
	states := make([]string, 0, len(rawLines))
	active := 0
	for _, line := range rawLines {
		st := strings.TrimSpace(line)
		if st == "" {
			continue
		}
		states = append(states, st)
		switch st {
		case "active", "reloading", "refreshing":
			active++
		case "inactive", "failed", "activating", "deactivating", "unknown", "dead", "maintenance":
		default:
			return 0, nil, fmt.Errorf("%w: unexpected systemctl is-active state %q", ErrCommandFailed, st)
		}
	}
	if len(states) == 0 {
		return 0, nil, fmt.Errorf("%w: systemctl is-active returned no unit states", ErrCommandFailed)
	}
	return active, states, nil
}
