package supervisor

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

type launchdSupervisor struct{}

// NewLaunchd constructs a Supervisor that manages macOS user agents via `launchctl`
// in the `gui/$(id -u)` domain.
func NewLaunchd() Supervisor {
	return &launchdSupervisor{}
}

func (l *launchdSupervisor) Type() string {
	return TypeLaunchd
}

func (l *launchdSupervisor) Start(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeLaunchd, tx); err != nil {
		return err
	}
	label, plistPath, err := ResolveLaunchdTarget(spec)
	if err != nil {
		return fmt.Errorf("%s start: %w", TypeLaunchd, err)
	}
	if err := clearDrainLatch(ctx, tx, TypeLaunchd, spec.DrainLatch); err != nil {
		return err
	}
	cmd := BuildLaunchdStartCommand(label, plistPath)
	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		return fmt.Errorf("%s start: %w", TypeLaunchd, err)
	}
	if res.ExitCode != 0 {
		return commandError(TypeLaunchd, "start", res)
	}
	return nil
}

func (l *launchdSupervisor) Drain(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeLaunchd, tx); err != nil {
		return err
	}
	if _, _, err := ResolveLaunchdTarget(spec); err != nil {
		return fmt.Errorf("%s drain: %w", TypeLaunchd, err)
	}
	return createDrainLatch(ctx, tx, TypeLaunchd, spec.DrainLatch)
}

func (l *launchdSupervisor) Stop(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeLaunchd, tx); err != nil {
		return err
	}
	label, _, err := ResolveLaunchdTarget(spec)
	if err != nil {
		return fmt.Errorf("%s stop: %w", TypeLaunchd, err)
	}
	cmd := BuildLaunchdStopCommand(label)
	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		return fmt.Errorf("%s stop: %w", TypeLaunchd, err)
	}
	if res.ExitCode == 0 || isLaunchdNotLoaded(res) {
		return nil
	}
	return commandError(TypeLaunchd, "stop", res)
}

func (l *launchdSupervisor) Status(ctx context.Context, tx transport.Transport, spec Spec) (Status, error) {
	if err := validateTransport(TypeLaunchd, tx); err != nil {
		return Status{State: StateUnknown}, err
	}
	label, _, err := ResolveLaunchdTarget(spec)
	if err != nil {
		return Status{State: StateUnknown}, fmt.Errorf("%s status: %w", TypeLaunchd, err)
	}
	cmd := BuildLaunchdStatusCommand(label)
	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		return Status{State: StateUnknown}, fmt.Errorf("%s status: %w", TypeLaunchd, err)
	}

	running, detail, parseErr := parseLaunchdPrint(label, res)
	if parseErr != nil {
		return Status{
			State:  StateUnknown,
			Detail: detail,
		}, fmt.Errorf("%s status: %w", TypeLaunchd, parseErr)
	}

	latchPresent, latchErr := hasDrainLatch(ctx, tx, TypeLaunchd, spec.DrainLatch)
	if latchErr != nil {
		activeSlots := 0
		if running {
			activeSlots = 1
		}
		return Status{
			State:       StateUnknown,
			ActiveSlots: activeSlots,
			Detail:      detail,
		}, latchErr
	}

	if !running {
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
			ActiveSlots: 1,
			Draining:    true,
			Detail:      detail,
		}, nil
	}

	return Status{
		State:       StateRunning,
		ActiveSlots: 1,
		Draining:    false,
		Detail:      detail,
	}, nil
}

// ResolveLaunchdTarget derives the launchd agent label and plist path from Spec.
// If Spec.Unit is a path or ends with ".plist", the label is the basename without
// ".plist"; otherwise Spec.Unit is treated as the label and the plist defaults to
// "~/Library/LaunchAgents/<label>.plist".
func ResolveLaunchdTarget(spec Spec) (label string, plistPath string, err error) {
	unit := strings.TrimSpace(spec.Unit)
	if unit == "" {
		return "", "", fmt.Errorf("%w: unit is required", ErrInvalidSpec)
	}
	if spec.Slots < 0 {
		return "", "", fmt.Errorf("%w: slots %d must be >= 0", ErrInvalidSpec, spec.Slots)
	}
	if spec.Slots > 1 {
		return "", "", fmt.Errorf("%w: launchd does not support multi-slot units (slots=%d)", ErrInvalidSpec, spec.Slots)
	}

	if strings.HasSuffix(unit, ".plist") || strings.Contains(unit, "/") {
		base := path.Base(unit)
		label = strings.TrimSuffix(base, ".plist")
		if label == "" || label == "." || label == "/" {
			return "", "", fmt.Errorf("%w: invalid launchd plist path %q", ErrInvalidSpec, spec.Unit)
		}
		return label, unit, nil
	}

	return unit, "~/Library/LaunchAgents/" + unit + ".plist", nil
}

// BuildLaunchdStartCommand builds the `launchctl bootstrap` / `kickstart` shell command.
func BuildLaunchdStartCommand(label, plistPath string) transport.Command {
	svcTarget := `"gui/$uid/"` + shellQuote(label)
	plistExpr := shellPathExpr(plistPath)
	script := `uid=$(id -u) && (launchctl print ` + svcTarget + ` >/dev/null 2>&1 || launchctl bootstrap "gui/$uid" ` + plistExpr + `) && launchctl kickstart ` + svcTarget
	return transport.Command{
		Program: "sh",
		Args:    []string{"-c", script},
	}
}

// BuildLaunchdStopCommand builds the `launchctl bootout` shell command.
func BuildLaunchdStopCommand(label string) transport.Command {
	svcTarget := `"gui/$(id -u)/"` + shellQuote(label)
	script := `launchctl bootout ` + svcTarget
	return transport.Command{
		Program: "sh",
		Args:    []string{"-c", script},
	}
}

// BuildLaunchdStatusCommand builds the `launchctl print` shell command.
func BuildLaunchdStatusCommand(label string) transport.Command {
	svcTarget := `"gui/$(id -u)/"` + shellQuote(label)
	script := `launchctl print ` + svcTarget
	return transport.Command{
		Program: "sh",
		Args:    []string{"-c", script},
	}
}

func isLaunchdNotLoaded(res transport.Result) bool {
	if res.ExitCode == 3 || res.ExitCode == 113 {
		return true
	}
	combined := strings.ToLower(res.Stderr + "\n" + res.Stdout)
	return strings.Contains(combined, "could not find service") ||
		strings.Contains(combined, "no such process")
}

func parseLaunchdPrint(label string, res transport.Result) (running bool, detail string, err error) {
	if res.ExitCode != 0 {
		if isLaunchdNotLoaded(res) {
			return false, fmt.Sprintf("label=%s state=not-loaded", label), nil
		}
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		return false, msg, fmt.Errorf("%w: launchctl print exited %d: %s", ErrCommandFailed, res.ExitCode, msg)
	}

	var observedState string
	var observedPID string
	for _, line := range strings.Split(res.Stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "state":
			observedState = strings.ToLower(val)
		case "pid":
			observedPID = val
		}
	}

	if observedState == "" {
		return false, strings.TrimSpace(res.Stdout), fmt.Errorf("%w: launchctl print output missing state field", ErrCommandFailed)
	}

	detail = fmt.Sprintf("label=%s state=%s", label, observedState)
	if observedPID != "" {
		detail += " pid=" + observedPID
	}
	return observedState == "running", detail, nil
}
