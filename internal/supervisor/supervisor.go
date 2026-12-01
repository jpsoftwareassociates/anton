// Package supervisor defines OS-level service supervision primitives
// (e.g., systemd-user on Linux/WSL2, launchd on macOS, or generic exec hooks).
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

const (
	// TypeSystemdUser manages Linux/WSL2 user units via `systemctl --user`.
	TypeSystemdUser = "systemd-user"
	// TypeLaunchd manages macOS user agents via `launchctl`.
	TypeLaunchd = "launchd"
	// TypeExec manages generic backgrounded commands with PID and drain-latch files.
	TypeExec = "exec"
)

var (
	// ErrInvalidSpec indicates a missing or invalid supervisor Spec or Transport.
	ErrInvalidSpec = errors.New("invalid supervisor spec")
	// ErrUnsupportedDriver indicates an unknown supervisor driver type.
	ErrUnsupportedDriver = errors.New("unsupported supervisor driver")
	// ErrCommandFailed indicates an underlying OS supervisor command exited non-zero.
	ErrCommandFailed = errors.New("supervisor command failed")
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

// New constructs a Supervisor driver by canonical type name
// ("systemd-user", "launchd", or "exec").
func New(kind string) (Supervisor, error) {
	switch kind {
	case TypeSystemdUser:
		return NewSystemdUser(), nil
	case TypeLaunchd:
		return NewLaunchd(), nil
	case TypeExec:
		return NewExec(), nil
	default:
		return nil, fmt.Errorf("%w: %q (expected %s, %s, or %s)",
			ErrUnsupportedDriver, kind, TypeSystemdUser, TypeLaunchd, TypeExec)
	}
}

func validateTransport(driver string, tx transport.Transport) error {
	if tx == nil {
		return fmt.Errorf("%s: %w: transport is required", driver, ErrInvalidSpec)
	}
	return nil
}

func clearDrainLatch(ctx context.Context, tx transport.Transport, driver, latchPath string) error {
	latchPath = strings.TrimSpace(latchPath)
	if latchPath == "" {
		return nil
	}
	script := "rm -f " + shellPathExpr(latchPath)
	res, err := tx.Exec(ctx, transport.Command{
		Program: "sh",
		Args:    []string{"-c", script},
	})
	if err != nil {
		return fmt.Errorf("%s clear drain latch: %w", driver, err)
	}
	if res.ExitCode != 0 {
		return commandError(driver, "clear drain latch", res)
	}
	return nil
}

func createDrainLatch(ctx context.Context, tx transport.Transport, driver, latchPath string) error {
	latchPath = strings.TrimSpace(latchPath)
	if latchPath == "" {
		return fmt.Errorf("%s drain: %w: drain_latch is required", driver, ErrInvalidSpec)
	}
	p := shellPathExpr(latchPath)
	script := `mkdir -p "$(dirname ` + p + `)" && : > ` + p
	res, err := tx.Exec(ctx, transport.Command{
		Program: "sh",
		Args:    []string{"-c", script},
	})
	if err != nil {
		return fmt.Errorf("%s create drain latch: %w", driver, err)
	}
	if res.ExitCode != 0 {
		return commandError(driver, "create drain latch", res)
	}
	return nil
}

func hasDrainLatch(ctx context.Context, tx transport.Transport, driver, latchPath string) (bool, error) {
	latchPath = strings.TrimSpace(latchPath)
	if latchPath == "" {
		return false, nil
	}
	script := "test -e " + shellPathExpr(latchPath)
	res, err := tx.Exec(ctx, transport.Command{
		Program: "sh",
		Args:    []string{"-c", script},
	})
	if err != nil {
		return false, fmt.Errorf("%s probe drain latch: %w", driver, err)
	}
	switch res.ExitCode {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, commandError(driver, "probe drain latch", res)
	}
}

func commandError(driver, op string, res transport.Result) error {
	stderr := strings.TrimSpace(res.Stderr)
	if stderr == "" {
		stderr = strings.TrimSpace(res.Stdout)
	}
	if stderr != "" {
		return fmt.Errorf("%s %s: %w (exit %d): %s", driver, op, ErrCommandFailed, res.ExitCode, stderr)
	}
	return fmt.Errorf("%s %s: %w (exit %d)", driver, op, ErrCommandFailed, res.ExitCode)
}

// shellPathExpr formats a path for POSIX `sh -c`, expanding a leading `~/`
// via `"$HOME"` on the target host while safely quoting the remainder.
func shellPathExpr(path string) string {
	if path == "~" {
		return `"$HOME"`
	}
	if strings.HasPrefix(path, "~/") {
		rest := strings.TrimPrefix(path, "~/")
		return `"$HOME"/` + shellQuote(rest)
	}
	return shellQuote(path)
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if isShellSafeBare(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isShellSafeBare(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		switch {
		case isLower || isUpper || isDigit:
		case c == '_' || c == '-' || c == '.' || c == '/' || c == ':' || c == '@':
		default:
			return false
		}
	}
	return true
}
